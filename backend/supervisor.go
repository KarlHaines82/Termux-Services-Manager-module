package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func summarizeCommand(cmd string) string {
	s := strings.ReplaceAll(cmd, "\n", " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

func prepareServiceCmd(sc ServiceConfig) (*exec.Cmd, error) {
	t := discoverTermux()
	if !t.Installed {
		return nil, fmt.Errorf("Termux is not installed or its data directory is unavailable")
	}
	if sc.RunAs != "root" && t.UID <= 0 {
		return nil, fmt.Errorf("could not determine Termux's user id")
	}
	envMap := t.baseEnvMap()
	for k, v := range sc.Env {
		envMap[k] = v
	}
	envMap["TSM_SERVICE_ID"] = sc.ID

	var exe string
	var args []string
	if sc.Distro != "" {
		pd := filepath.Join(t.Prefix, "bin", "proot-distro")
		if !isExecutableFile(pd) {
			return nil, fmt.Errorf("proot-distro is not installed in Termux")
		}
		exe = pd
		// `login` works with both legacy rootfs installs and the newer
		// container layout, and wraps the command in the distro shell.
		args = []string{"login", sc.Distro, "--", "/bin/sh", "-c", sc.Command}
	} else {
		sh := filepath.Join(t.Prefix, "bin", "sh")
		if !isExecutableFile(sh) {
			return nil, fmt.Errorf("Termux shell was not found at %s", sh)
		}
		exe = sh
		args = []string{"-c", sc.Command}
	}

	dir := t.Home
	if sc.WorkDir != "" {
		dir = expandHome(sc.WorkDir, t.Home)
	}
	if !dirExists(dir) {
		return nil, fmt.Errorf("working directory %q does not exist", dir)
	}

	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	cmd.Env = sortedEnv(envMap)
	sys := &syscall.SysProcAttr{Setsid: true}
	if sc.RunAs != "root" && t.needsCredential() {
		sys.Credential = t.credential()
	}
	cmd.SysProcAttr = sys
	return cmd, nil
}

func (d *Daemon) startServiceLocked(st *managedService) {
	if !st.cfg.Enabled || d.shuttingDown {
		st.status = "stopped"
		return
	}
	st.runID++
	runID := st.runID
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	st.nextAt = time.Time{}
	prevErr := st.lastError
	st.lastError = ""

	logPath := d.serviceLogPath(st.cfg.ID)
	cmd, err := prepareServiceCmd(st.cfg)
	if err != nil {
		st.status = "failed"
		st.lastError = err.Error()
		st.cmd = nil
		st.pid = 0
		st.pgid = 0
		if prevErr != st.lastError {
			appendLogLine(logPath, fmt.Sprintf("start failed: %v", err))
		}
		if st.cfg.RestartPolicy == "never" {
			return
		}
		st.quickFail++
		st.restarts++
		delay := backoffDelay(st.quickFail)
		d.scheduleServiceRetryLocked(st, runID, delay)
		d.logf("service %s (%s): start failed: %v", st.cfg.ID, st.cfg.Name, err)
		return
	}

	logFile, err := openLogForAppend(logPath, fmt.Sprintf("starting service %q: %s", st.cfg.Name, summarizeCommand(st.cfg.Command)))
	if err != nil {
		st.status = "failed"
		st.lastError = fmt.Sprintf("could not open log file: %v", err)
		if st.cfg.RestartPolicy == "never" {
			return
		}
		st.quickFail++
		st.restarts++
		delay := backoffDelay(st.quickFail)
		d.scheduleServiceRetryLocked(st, runID, delay)
		return
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	startErr := cmd.Start()
	_ = logFile.Close()
	if startErr != nil {
		st.status = "failed"
		st.lastError = fmt.Sprintf("could not start process: %v", startErr)
		appendLogLine(logPath, st.lastError)
		if st.cfg.RestartPolicy == "never" {
			return
		}
		st.quickFail++
		st.restarts++
		delay := backoffDelay(st.quickFail)
		d.scheduleServiceRetryLocked(st, runID, delay)
		d.logf("service %s (%s): %v", st.cfg.ID, st.cfg.Name, startErr)
		return
	}

	pid := cmd.Process.Pid
	now := time.Now()
	st.cmd = cmd
	st.pid = pid
	st.pgid = pid
	st.startedAt = now
	st.status = "running"
	st.hasExit = false
	st.lastCode = 0
	st.lastExit = time.Time{}
	startTime, _ := procStartTime(pid)
	if err := writePidRecord(d.servicePidPath(st.cfg.ID), pidRecord{
		PID:       pid,
		PGID:      pid,
		StartTime: startTime,
		ID:        st.cfg.ID,
	}); err != nil {
		d.logf("service %s: could not write pid record: %v", st.cfg.ID, err)
	}
	go d.waitService(st, runID, cmd, pid)
}

func (d *Daemon) scheduleServiceRetryLocked(st *managedService, runID uint64, delay time.Duration) {
	now := time.Now()
	st.nextAt = now.Add(delay)
	st.timer = time.AfterFunc(delay, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.shuttingDown || st.runID != runID || !st.cfg.Enabled {
			return
		}
		if d.services[st.cfg.ID] != st {
			return
		}
		st.timer = nil
		d.startServiceLocked(st)
	})
}

func (d *Daemon) stopServiceLocked(st *managedService, reason string) {
	st.runID++
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	st.nextAt = time.Time{}
	pid, pgid := st.pid, st.pgid
	st.cmd = nil
	st.pid = 0
	st.pgid = 0
	st.startedAt = time.Time{}
	removeFile(d.servicePidPath(st.cfg.ID))
	if pid > 0 {
		appendLogLine(d.serviceLogPath(st.cfg.ID), fmt.Sprintf("stopping (%s)", reason))
		if pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
		}
		if pid != pgid {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
		go terminateGroup(pid, pgid, 5*time.Second)
	}
	st.status = "stopped"
	st.lastError = ""
}

func (d *Daemon) waitService(st *managedService, runID uint64, cmd *exec.Cmd, pgid int) {
	waitErr := cmd.Wait()
	now := time.Now()

	d.mu.Lock()
	defer d.mu.Unlock()
	if st.runID != runID || d.services[st.cfg.ID] != st {
		return
	}

	code, desc := waitStatusInfo(cmd, waitErr)
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	go killGroupAfterGrace(pgid, 500*time.Millisecond)

	st.cmd = nil
	st.pid = 0
	st.pgid = 0
	uptime := now.Sub(st.startedAt)
	st.startedAt = time.Time{}
	st.lastCode = code
	st.hasExit = true
	st.lastExit = now
	removeFile(d.servicePidPath(st.cfg.ID))
	appendLogLine(d.serviceLogPath(st.cfg.ID), fmt.Sprintf("%s (uptime %s)", desc, uptime.Truncate(time.Second)))

	if !st.cfg.Enabled || d.shuttingDown {
		st.status = "stopped"
		return
	}
	if uptime >= 30*time.Second {
		st.quickFail = 0
	}
	policy := st.cfg.RestartPolicy
	shouldRestart := policy == "always" || (policy == "on-failure" && code != 0)
	if !shouldRestart {
		if code == 0 {
			st.status = "stopped"
			st.lastError = ""
		} else {
			st.status = "failed"
			st.lastError = desc
		}
		return
	}

	st.quickFail++
	st.restarts++
	delay := backoffDelay(st.quickFail)
	st.status = "restarting"
	st.lastError = desc
	st.nextAt = now.Add(delay)
	d.logf("service %s (%s): %s; restarting in %s", st.cfg.ID, st.cfg.Name, desc, delay)
	st.timer = time.AfterFunc(delay, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.shuttingDown || st.runID != runID || !st.cfg.Enabled {
			return
		}
		if d.services[st.cfg.ID] != st {
			return
		}
		st.timer = nil
		d.startServiceLocked(st)
	})
}

func waitStatusInfo(cmd *exec.Cmd, waitErr error) (int, string) {
	if cmd.ProcessState == nil {
		if waitErr != nil {
			return -1, waitErr.Error()
		}
		return 0, "exited normally"
	}
	code := cmd.ProcessState.ExitCode()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok {
		if ws.Signaled() {
			sigCode := 128 + int(ws.Signal())
			return sigCode, fmt.Sprintf("killed by signal %s", ws.Signal().String())
		}
		c := ws.ExitStatus()
		if c == 0 {
			return 0, "exited normally"
		}
		return c, fmt.Sprintf("exited with code %d", c)
	}
	if waitErr != nil {
		return code, waitErr.Error()
	}
	return code, fmt.Sprintf("exited with code %d", code)
}
