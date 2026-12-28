package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxLogBytes = 2 * 1024 * 1024

func (d *Daemon) logsDir() string {
	return filepath.Join(d.dataDir, "logs")
}

func (d *Daemon) servicesLogsDir() string {
	return filepath.Join(d.logsDir(), "services")
}

func (d *Daemon) serviceLogPath(id string) string {
	return filepath.Join(d.servicesLogsDir(), id+".log")
}

func (d *Daemon) crondLogPath() string {
	return filepath.Join(d.logsDir(), "crond.log")
}

func (d *Daemon) daemonLogPath() string {
	return filepath.Join(d.logsDir(), "daemon.log")
}

func (d *Daemon) installLogPath() string {
	return filepath.Join(d.logsDir(), "install.log")
}

func timestamp() string {
	return time.Now().Format("2006-01-02 15:04:05")
}

func rotateLog(path string, maxBytes int64) {
	st, err := os.Stat(path)
	if err != nil || st.Size() <= maxBytes {
		return
	}
	old := path + ".old"
	_ = os.Remove(old)
	_ = os.Rename(path, old)
}

func openLogForAppend(path string, marker string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	rotateLog(path, maxLogBytes)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	if marker != "" {
		_, _ = fmt.Fprintf(f, "\n[%s] [tsm] %s\n", timestamp(), marker)
	}
	return f, nil
}

func appendLogLine(path string, line string) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(f, "[%s] [tsm] %s\n", timestamp(), line)
	_ = f.Close()
}

func readLogTail(path string, lines int) (string, bool) {
	if lines <= 0 {
		lines = 200
	}
	if lines > 2000 {
		lines = 2000
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", true
	}
	const window = 128 * 1024
	size := st.Size()
	start := int64(0)
	truncated := false
	if size > window {
		start = size - window
		truncated = true
	}
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && n == 0 {
		return "", true
	}
	content := string(buf[:n])
	if truncated {
		if idx := strings.IndexByte(content, '\n'); idx >= 0 {
			content = content[idx+1:]
		}
	}
	content = strings.TrimRight(content, "\n")
	var all []string
	if content != "" {
		all = strings.Split(content, "\n")
	}
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	out := strings.Join(all, "\n")
	if truncated {
		out = "... (older log content truncated) ...\n" + out
	}
	return out, true
}
