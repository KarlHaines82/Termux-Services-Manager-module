package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func (d *Daemon) cancelCronTimerLocked() {
	if d.cron.timer != nil {
		d.cron.timer.Stop()
		d.cron.timer = nil
	}
	d.cron.nextAt = time.Time{}
	d.cron.runID++
}

func (d *Daemon) startCrondLocked(t *TermuxEnv) {
	if !t.Installed || t.UID <= 0 {
		d.cron.status = "failed"
		d.cron.lastError = "Termux is not available"
		return
	}
	if !(isExecutableFile(filepath.Join(t.Prefix, "bin", "crond")) && isExecutableFile(filepath.Join(t.Prefix, "bin", "crontab"))) {
		d.cron.status = "missing"
		d.cron.lastError = "cronie is not installed"
		return
	}
	if len(findCrondPIDs(d.cron.pid)) > 0 {
		d.cron.status = "external"
		d.cron.lastError = ""
		return
	}

	d.cron.runID++
	runID := d.cron.runID
	if d.cron.timer != nil {
		d.cron.timer.Stop()
		d.cron.timer = nil
	}
	d.cron.nextAt = time.Time{}
	d.cron.lastError = ""

	logFile, err := openLogForAppend(d.crondLogPath(), "starting crond")
	if err != nil {
		d.cron.status = "failed"
		d.cron.lastError = fmt.Sprintf("could not open crond log: %v", err)
		d.cron.quickFail++
		d.cron.restarts++
		d.scheduleCronRetryLocked(runID, backoffDelay(d.cron.quickFail))
		return
	}
	crondPath := filepath.Join(t.Prefix, "bin", "crond")
	cmd := exec.Command(crondPath, "-n", "-s")
	cmd.Dir = t.Home
	cmd.Env = t.execEnv(map[string]string{"TSM_CRON": "1"})
	sys := &syscall.SysProcAttr{Setsid: true}
	if t.needsCredential() {
		sys.Credential = t.credential()
	}
	cmd.SysProcAttr = sys
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		d.cron.status = "failed"
		d.cron.lastError = fmt.Sprintf("could not start crond: %v", startErr)
		appendLogLine(d.crondLogPath(), d.cron.lastError)
		d.cron.quickFail++
		d.cron.restarts++
		d.scheduleCronRetryLocked(runID, backoffDelay(d.cron.quickFail))
		d.logf("cron: %v", startErr)
		return
	}

	pid := cmd.Process.Pid
	d.cron.cmd = cmd
	d.cron.pid = pid
	d.cron.pgid = pid
	d.cron.startedAt = time.Now()
	d.cron.status = "running"
	d.cron.lastError = ""
	startTime, _ := procStartTime(pid)
	if err := writePidRecord(d.crondPidPath(), pidRecord{
		PID:       pid,
		PGID:      pid,
		StartTime: startTime,
		ID:        "crond",
	}); err != nil {
		d.logf("cron: could not write pid record: %v", err)
	}
	go d.waitCrond(runID, cmd, pid)
}

func (d *Daemon) scheduleCronRetryLocked(runID uint64, delay time.Duration) {
	now := time.Now()
	d.cron.nextAt = now.Add(delay)
	d.cron.timer = time.AfterFunc(delay, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.shuttingDown || d.cron.runID != runID || !d.cfg.Cron.Enabled {
			return
		}
		d.cron.timer = nil
		d.syncCronLocked()
	})
}

func (d *Daemon) stopCrondLocked(reason string) {
	d.cancelCronTimerLocked()
	pid, pgid := d.cron.pid, d.cron.pgid
	d.cron.cmd = nil
	d.cron.pid = 0
	d.cron.pgid = 0
	d.cron.startedAt = time.Time{}
	removeFile(d.crondPidPath())
	if pid > 0 {
		appendLogLine(d.crondLogPath(), fmt.Sprintf("stopping crond (%s)", reason))
		if pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
		}
		if pid != pgid {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
		go terminateGroup(pid, pgid, 5*time.Second)
	}
	if d.cfg.Cron.Enabled {
		d.cron.status = "stopped"
	} else {
		d.cron.status = "disabled"
	}
}

func (d *Daemon) waitCrond(runID uint64, cmd *exec.Cmd, pgid int) {
	waitErr := cmd.Wait()
	now := time.Now()

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cron.runID != runID {
		return
	}
	code, desc := waitStatusInfo(cmd, waitErr)
	uptime := now.Sub(d.cron.startedAt)
	d.cron.cmd = nil
	d.cron.pid = 0
	d.cron.pgid = 0
	d.cron.startedAt = time.Time{}
	removeFile(d.crondPidPath())
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	go killGroupAfterGrace(pgid, 500*time.Millisecond)
	appendLogLine(d.crondLogPath(), fmt.Sprintf("%s (exit code %d, uptime %s)", desc, code, uptime.Truncate(time.Second)))

	if d.shuttingDown {
		return
	}
	if !d.cfg.Cron.Enabled {
		d.cron.status = "disabled"
		return
	}
	if uptime >= 30*time.Second {
		d.cron.quickFail = 0
	}
	d.cron.quickFail++
	d.cron.restarts++
	delay := backoffDelay(d.cron.quickFail)
	d.cron.status = "restarting"
	if code != 0 {
		d.cron.lastError = desc
	}
	d.scheduleCronRetryLocked(runID, delay)
	d.logf("cron: crond %s; restarting in %s", desc, delay)
}

func cronGetContent(t *TermuxEnv) (CronContentResponse, error) {
	if t == nil || !t.Installed {
		return CronContentResponse{}, fmt.Errorf("Termux is not installed or its data directory is unavailable")
	}
	crontab := filepath.Join(t.Prefix, "bin", "crontab")
	if !isExecutableFile(crontab) {
		return CronContentResponse{}, fmt.Errorf("cronie is not installed in Termux")
	}
	stdout, stderr, code, err := runAsTermuxCommand(t, crontab, []string{"-l"}, "", nil, 15*time.Second)
	if err != nil {
		return CronContentResponse{}, err
	}
	if code != 0 {
		combined := strings.ToLower(stderr + "\n" + stdout)
		if strings.Contains(combined, "no crontab") {
			return CronContentResponse{Content: "", Exists: false}, nil
		}
		return CronContentResponse{}, fmt.Errorf("crontab -l failed: %s", strings.TrimSpace(firstNonEmpty(stderr, stdout)))
	}
	return CronContentResponse{Content: stdout, Exists: true}, nil
}

func cronSaveContent(t *TermuxEnv, content string) (CronContentResponse, error) {
	if t == nil || !t.Installed {
		return CronContentResponse{}, fmt.Errorf("Termux is not installed or its data directory is unavailable")
	}
	if len(content) > 256*1024 {
		return CronContentResponse{}, fmt.Errorf("crontab is too large")
	}
	if strings.ContainsRune(content, 0) {
		return CronContentResponse{}, fmt.Errorf("crontab contains a NUL byte")
	}
	crontab := filepath.Join(t.Prefix, "bin", "crontab")
	if !isExecutableFile(crontab) {
		return CronContentResponse{}, fmt.Errorf("cronie is not installed in Termux")
	}
	if strings.TrimSpace(content) == "" {
		stdout, stderr, code, err := runAsTermuxCommand(t, crontab, []string{"-r"}, "", nil, 15*time.Second)
		if err != nil {
			return CronContentResponse{}, err
		}
		if code != 0 {
			combined := strings.ToLower(stderr + "\n" + stdout)
			if !strings.Contains(combined, "no crontab") {
				return CronContentResponse{}, fmt.Errorf("crontab -r failed: %s", strings.TrimSpace(firstNonEmpty(stderr, stdout)))
			}
		}
		return CronContentResponse{Content: "", Exists: false}, nil
	}
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	stdout, stderr, code, err := runAsTermuxCommand(t, crontab, []string{"-"}, content, nil, 15*time.Second)
	if err != nil {
		return CronContentResponse{}, err
	}
	if code != 0 {
		return CronContentResponse{}, fmt.Errorf("crontab failed: %s", strings.TrimSpace(firstNonEmpty(stderr, stdout, "exit code")))
	}
	return CronContentResponse{Content: content, Exists: true}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
