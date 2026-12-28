package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Daemon struct {
	dataDir     string
	mu          sync.Mutex
	cfg         Config
	services    map[string]*managedService
	cron        *cronRuntime
	externalPID []int
	install     installRuntime
	startedAt   time.Time

	shutdownOnce sync.Once
	shutdownCh   chan struct{}
	shuttingDown bool
}

func newDaemon(dataDir string) (*Daemon, error) {
	for _, dir := range []string{
		dataDir,
		filepath.Join(dataDir, "logs"),
		filepath.Join(dataDir, "logs", "services"),
		filepath.Join(dataDir, "run"),
		filepath.Join(dataDir, "run", "services"),
	} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	d := &Daemon{
		dataDir:    dataDir,
		services:   map[string]*managedService{},
		cron:       &cronRuntime{status: "disabled"},
		startedAt:  time.Now(),
		shutdownCh: make(chan struct{}),
	}
	cfg, err := loadConfigFile(filepath.Join(dataDir, "config.json"))
	if err != nil {
		log.Printf("config: %v", err)
	}
	d.cfg = cfg
	for _, sc := range cfg.Services {
		s := sc
		d.services[s.ID] = &managedService{cfg: s, status: "stopped"}
	}
	return d, nil
}

func (d *Daemon) saveConfigValueLocked(cfg Config) error {
	return saveConfigFile(filepath.Join(d.dataDir, "config.json"), cfg)
}

func (d *Daemon) saveConfigLocked() error {
	return d.saveConfigValueLocked(d.cfg)
}

func (d *Daemon) servicePidPath(id string) string {
	return filepath.Join(d.dataDir, "run", "services", id+".json")
}

func (d *Daemon) crondPidPath() string {
	return filepath.Join(d.dataDir, "run", "crond.json")
}

func (d *Daemon) requestShutdown() {
	d.shutdownOnce.Do(func() {
		close(d.shutdownCh)
	})
}

func (d *Daemon) initialize() {
	d.cleanupStaleRecords()

	d.mu.Lock()
	for _, st := range d.services {
		if st.cfg.Enabled {
			d.startServiceLocked(st)
		}
	}
	d.syncCronLocked()
	d.mu.Unlock()

	go d.reconcileLoop()
}

func (d *Daemon) reconcileLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-d.shutdownCh:
			return
		case <-ticker.C:
			d.mu.Lock()
			if !d.shuttingDown {
				d.syncCronLocked()
			}
			d.mu.Unlock()
		}
	}
}

func (d *Daemon) cleanupStaleRecords() {
	cleanupRunRecords(d.dataDir)
}

// cleanupRunRecords stops process groups recorded by a previous supervisor
// instance. Entries are only acted on when the PID still has the same kernel
// start time, so PID reuse cannot cause an unrelated process to be killed.
func cleanupRunRecords(dataDir string) {
	dir := filepath.Join(dataDir, "run", "services")
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			cleanupPidRecord(path)
		}
	}
	cleanupPidRecord(filepath.Join(dataDir, "run", "crond.json"))
}

func cleanupPidRecord(path string) {
	rec, err := readPidRecord(path)
	if err == nil && rec.PID > 0 {
		if start, err := procStartTime(rec.PID); err == nil && start == rec.StartTime {
			pgid := rec.PGID
			if pgid <= 0 {
				pgid = rec.PID
			}
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			if rec.PID != pgid {
				_ = syscall.Kill(rec.PID, syscall.SIGKILL)
			}
			log.Printf("cleaned up stale process group %d (%s)", pgid, rec.ID)
		}
	}
	_ = os.Remove(path)
}

func readPidRecord(path string) (pidRecord, error) {
	var rec pidRecord
	data, err := os.ReadFile(path)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, err
	}
	return rec, nil
}

func (d *Daemon) syncCronLocked() {
	t := discoverTermux()
	var external []int
	if t.Installed {
		external = findCrondPIDs(d.cron.pid)
	}
	d.externalPID = external

	if !d.cfg.Cron.Enabled {
		if d.cron.pid > 0 {
			d.stopCrondLocked("cron disabled")
		}
		d.cancelCronTimerLocked()
		d.cron.status = "disabled"
		d.cron.lastError = ""
		return
	}
	if !t.Installed {
		if d.cron.pid > 0 {
			d.stopCrondLocked("Termux unavailable")
		}
		d.cancelCronTimerLocked()
		d.cron.status = "missing"
		d.cron.lastError = "Termux is not installed"
		return
	}
	if !(isExecutableFile(filepath.Join(t.Prefix, "bin", "crond")) && isExecutableFile(filepath.Join(t.Prefix, "bin", "crontab"))) {
		if d.cron.pid > 0 {
			d.stopCrondLocked("cronie missing")
		}
		d.cancelCronTimerLocked()
		d.cron.status = "missing"
		d.cron.lastError = "cronie is not installed"
		d.maybeAutoInstallCronieLocked(t)
		return
	}
	if len(external) > 0 {
		if d.cron.pid > 0 {
			d.stopCrondLocked("external crond detected")
		}
		d.cancelCronTimerLocked()
		d.cron.status = "external"
		d.cron.lastError = ""
		return
	}
	if d.cron.pid > 0 {
		if d.cron.status != "running" {
			d.cron.status = "running"
		}
		return
	}
	if d.cron.timer != nil {
		return
	}
	d.startCrondLocked(t)
}

func (d *Daemon) maybeAutoInstallCronieLocked(t *TermuxEnv) {
	if !d.cfg.Cron.Enabled || !d.cfg.Settings.AutoInstallCronie {
		return
	}
	if d.install.running || d.install.err != "" || !t.Installed {
		return
	}
	if isExecutableFile(filepath.Join(t.Prefix, "bin", "crond")) && isExecutableFile(filepath.Join(t.Prefix, "bin", "crontab")) {
		return
	}
	if !isExecutableFile(filepath.Join(t.Prefix, "bin", "pkg")) {
		return
	}
	d.startInstallLocked("cronie", t)
}

func (d *Daemon) statusSnapshot() StatusResponse {
	t := discoverTermux()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.statusLocked(t)
}

func (d *Daemon) statusLocked(t *TermuxEnv) StatusResponse {
	deps := t.dependencyInfo()
	services := make([]ServiceView, 0, len(d.cfg.Services))
	for _, sc := range d.cfg.Services {
		st := d.services[sc.ID]
		if st == nil {
			continue
		}
		v := ServiceView{
			ServiceConfig: st.cfg,
			Status:        st.status,
			PID:           st.pid,
			StartedAt:     unixMs(st.startedAt),
			Restarts:      st.restarts,
			LastExitCode:  st.lastCode,
			HasExit:       st.hasExit,
			LastExitAt:    unixMs(st.lastExit),
			LastError:     st.lastError,
			NextRestartAt: unixMs(st.nextAt),
			LogPath:       d.serviceLogPath(st.cfg.ID),
		}
		services = append(services, v)
	}
	cronStatus := d.cron.status
	if cronStatus == "" {
		cronStatus = "disabled"
	}
	cronView := CronView{
		Enabled:       d.cfg.Cron.Enabled,
		Installed:     deps.CronieInstalled,
		Status:        cronStatus,
		Managed:       d.cron.pid > 0,
		PID:           d.cron.pid,
		Restarts:      d.cron.restarts,
		LastError:     d.cron.lastError,
		NextRestartAt: unixMs(d.cron.nextAt),
		LogPath:       d.crondLogPath(),
	}
	if len(d.externalPID) > 0 {
		cronView.ExternalPIDs = append([]int{}, d.externalPID...)
	}
	var distros []DistroInfo
	if t.Installed {
		distros = detectDistros(t.Prefix)
	}
	if distros == nil {
		distros = []DistroInfo{}
	}
	return StatusResponse{
		Daemon: DaemonInfo{
			Version:   appVersion,
			PID:       os.Getpid(),
			StartedAt: unixMs(d.startedAt),
			DataDir:   d.dataDir,
		},
		Termux:       t.info(),
		Dependencies: deps,
		Cron:         cronView,
		Install: InstallInfo{
			Running: d.install.running,
			Target:  d.install.target,
			Error:   d.install.err,
			LogPath: d.installLogPath(),
		},
		Services: services,
		Distros:  distros,
		Settings: d.cfg.Settings,
	}
}

func detectDistros(prefix string) []DistroInfo {
	seen := map[string]bool{}
	base := filepath.Join(prefix, "var", "lib", "proot-distro")

	if entries, err := os.ReadDir(filepath.Join(base, "installed-rootfs")); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			seen[e.Name()] = true
		}
	}
	if entries, err := os.ReadDir(filepath.Join(base, "containers")); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if dirExists(filepath.Join(base, "containers", e.Name(), "rootfs")) {
				seen[e.Name()] = true
			}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]DistroInfo, 0, len(names))
	for _, name := range names {
		out = append(out, DistroInfo{Alias: name})
	}
	return out
}

func (d *Daemon) shutdownAll() {
	type target struct {
		pid  int
		pgid int
	}
	var targets []target

	d.mu.Lock()
	d.shuttingDown = true
	installCancel := d.install.cancel
	installDone := d.install.done
	for _, st := range d.services {
		st.runID++
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		st.nextAt = time.Time{}
		if st.pid > 0 {
			targets = append(targets, target{pid: st.pid, pgid: st.pgid})
			appendLogLine(d.serviceLogPath(st.cfg.ID), "stopping (daemon shutdown)")
		}
		st.cmd = nil
		st.pid = 0
		st.pgid = 0
		st.status = "stopped"
		removeFile(d.servicePidPath(st.cfg.ID))
	}
	d.cancelCronTimerLocked()
	if d.cron.pid > 0 {
		targets = append(targets, target{pid: d.cron.pid, pgid: d.cron.pgid})
		appendLogLine(d.crondLogPath(), "stopping (daemon shutdown)")
	}
	d.cron.cmd = nil
	d.cron.pid = 0
	d.cron.pgid = 0
	if !d.cfg.Cron.Enabled {
		d.cron.status = "disabled"
	}
	removeFile(d.crondPidPath())
	d.mu.Unlock()

	for _, t := range targets {
		if t.pgid > 0 {
			_ = syscall.Kill(-t.pgid, syscall.SIGTERM)
		}
		if t.pid > 0 && t.pid != t.pgid {
			_ = syscall.Kill(t.pid, syscall.SIGTERM)
		}
	}
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		alive := false
		for _, t := range targets {
			if processAlive(t.pid) {
				alive = true
				break
			}
		}
		if !alive {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, t := range targets {
		if t.pgid > 0 {
			_ = syscall.Kill(-t.pgid, syscall.SIGKILL)
		}
		if t.pid > 0 && t.pid != t.pgid {
			_ = syscall.Kill(t.pid, syscall.SIGKILL)
		}
	}
	if installCancel != nil {
		installCancel()
	}
	if installDone != nil {
		select {
		case <-installDone:
		case <-time.After(3 * time.Second):
		}
	}
}

func (d *Daemon) logf(format string, args ...any) {
	log.Printf(format, args...)
}
