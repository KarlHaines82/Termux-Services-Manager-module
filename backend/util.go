package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func resolveDataDir() string {
	return envOrDefault("TSM_DATA_DIR", defaultDataDir)
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	return st.Mode().Perm()&0111 != 0
}

func expandHome(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	return path
}

func sortedEnv(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

func backoffDelay(fails int) time.Duration {
	if fails < 1 {
		fails = 1
	}
	if fails > 6 {
		fails = 6
	}
	return time.Duration(1<<uint(fails-1)) * time.Second // 1,2,4,8,16,32s
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func procStartTime(pid int) (uint64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	s := string(data)
	idx := strings.LastIndex(s, ")")
	if idx < 0 || idx+2 >= len(s) {
		return 0, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	fields := strings.Fields(s[idx+2:])
	// fields[0] is field 3 (state); starttime is field 22 => index 19.
	if len(fields) <= 19 {
		return 0, fmt.Errorf("short /proc/%d/stat", pid)
	}
	var start uint64
	if _, err := fmt.Sscanf(fields[19], "%d", &start); err != nil {
		return 0, err
	}
	return start, nil
}

func writePidRecord(path string, rec pidRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}

func removeFile(path string) {
	_ = os.Remove(path)
}

// killGroupAfterGrace sends SIGKILL to a process group after a short grace period.
// It is used after the main process has already exited to clean up leftovers.
func killGroupAfterGrace(pgid int, grace time.Duration) {
	if pgid <= 0 {
		return
	}
	if grace > 0 {
		time.Sleep(grace)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}

func terminateGroup(pid, pgid int, grace time.Duration) {
	if pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
	}
	if pid > 0 && pid != pgid {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	if pid > 0 && pid != pgid {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

func findCrondPIDs(excludePID int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, e := range entries {
		pid, ok := parseInt(e.Name())
		if !ok || pid == excludePID || pid == os.Getpid() {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(data) == 0 {
			continue
		}
		raw := strings.TrimRight(string(data), "\x00")
		parts := strings.Split(raw, "\x00")
		if len(parts) == 0 || parts[0] == "" {
			continue
		}
		if filepath.Base(parts[0]) == "crond" {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids
}

func parseInt(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
		if n > 1<<30 {
			return 0, false
		}
	}
	return n, true
}

func cleanupRunRecordsWithLock(dataDir string) error {
	runDir := filepath.Join(dataDir, "run")
	if err := os.MkdirAll(runDir, 0700); err != nil {
		return err
	}
	lockPath := filepath.Join(runDir, "daemon.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return fmt.Errorf("supervisor is still running; stop it before cleaning up")
		}
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	cleanupRunRecords(dataDir)
	return nil
}
