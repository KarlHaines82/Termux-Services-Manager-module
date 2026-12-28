package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

func (d *Daemon) startInstallLocked(target string, t *TermuxEnv) error {
	if d.install.running {
		return fmt.Errorf("an installation is already running (%s)", d.install.target)
	}
	if t == nil || !t.Installed {
		return fmt.Errorf("Termux is not installed or its data directory is unavailable")
	}
	if t.UID <= 0 {
		return fmt.Errorf("could not determine Termux's user id")
	}
	pkg := filepath.Join(t.Prefix, "bin", "pkg")
	if !isExecutableFile(pkg) {
		return fmt.Errorf("Termux package manager was not found at %s", pkg)
	}
	logFile, err := openLogForAppend(d.installLogPath(), fmt.Sprintf("installing %s via pkg", target))
	if err != nil {
		return fmt.Errorf("could not open install log: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	done := make(chan struct{})
	d.install.running = true
	d.install.target = target
	d.install.err = ""
	d.install.cancel = cancel
	d.install.done = done
	go d.runInstall(ctx, cancel, done, target, t, logFile)
	return nil
}

func (d *Daemon) runInstall(ctx context.Context, cancel context.CancelFunc, done chan struct{}, target string, t *TermuxEnv, logFile *os.File) {
	defer cancel()
	defer close(done)

	pkg := filepath.Join(t.Prefix, "bin", "pkg")
	env := t.baseEnvMap()
	env["DEBIAN_FRONTEND"] = "noninteractive"
	env["APT_LISTCHANGES_FRONTEND"] = "none"
	env["TSM_INSTALL"] = "1"

	cmd := exec.CommandContext(ctx, pkg, "install", "-y", target)
	cmd.Env = sortedEnv(env)
	cmd.Dir = t.Home
	sys := &syscall.SysProcAttr{Setsid: true}
	if t.needsCredential() {
		sys.Credential = t.credential()
	}
	cmd.SysProcAttr = sys
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		runErr = fmt.Errorf("installation timed out")
	}
	_, _ = fmt.Fprintf(logFile, "\n[%s] [tsm] install finished target=%s exit=%d err=%v\n", timestamp(), target, exitCode, runErr)
	_ = logFile.Close()

	errMsg := ""
	if runErr != nil {
		errMsg = runErr.Error()
	} else if exitCode != 0 {
		errMsg = fmt.Sprintf("pkg exited with code %d", exitCode)
	}

	d.mu.Lock()
	d.install.running = false
	d.install.target = ""
	d.install.err = errMsg
	d.install.cancel = nil
	d.install.done = nil
	if errMsg == "" && target == "cronie" && d.cfg.Cron.Enabled {
		d.syncCronLocked()
	}
	d.mu.Unlock()
	d.logf("install %s finished: err=%q", target, errMsg)
}
