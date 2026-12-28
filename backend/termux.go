package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type TermuxEnv struct {
	Installed bool
	Prefix    string
	Home      string
	UID       int
	GID       int
	Groups    []uint32
}

func discoverTermux() *TermuxEnv {
	t := &TermuxEnv{
		Prefix: defaultTermuxPrefix,
		Home:   defaultTermuxHome,
	}
	st, err := os.Stat(t.Prefix)
	if err != nil || !st.IsDir() {
		return t
	}
	t.Installed = true
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		t.UID = int(sys.Uid)
		t.GID = int(sys.Gid)
	}

	pkgUID, pkgGroups, pkgOK := lookupTermuxPackage()
	if t.UID <= 0 && pkgOK {
		t.UID = pkgUID
		t.GID = pkgUID
	}
	if t.GID <= 0 {
		t.GID = t.UID
	}
	if pkgOK && pkgUID == t.UID && len(pkgGroups) > 0 {
		t.Groups = pkgGroups
	} else {
		t.Groups = groupsFromProc(t.UID)
	}
	if len(t.Groups) == 0 && t.GID > 0 {
		t.Groups = []uint32{uint32(t.GID)}
	}
	if t.UID > 0 && !containsUint32(t.Groups, uint32(t.GID)) {
		t.Groups = append(t.Groups, uint32(t.GID))
	}
	return t
}

func containsUint32(list []uint32, v uint32) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func lookupTermuxPackage() (uid int, groups []uint32, ok bool) {
	data, err := os.ReadFile("/data/system/packages.list")
	if err != nil {
		return 0, nil, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "com.termux" {
			continue
		}
		u, err := strconv.Atoi(fields[1])
		if err != nil || u <= 0 {
			continue
		}
		uid = u
		groups = append(groups, uint32(u))
		// Modern packages.list: package uid debuggable dataDir seinfo gid,gid,...
		// Older layouts may place gids slightly differently; scan all remaining
		// comma-separated numeric fields leniently.
		for i := 2; i < len(fields); i++ {
			for _, part := range strings.FieldsFunc(fields[i], func(r rune) bool {
				return r == ',' || r == ':' || r == ' '
			}) {
				g, err := strconv.Atoi(part)
				if err != nil || g <= 0 {
					continue
				}
				// Only accept plausible Android gids to avoid parsing metadata.
				if g > 1000 && g < 20000 {
					if !containsUint32(groups, uint32(g)) {
						groups = append(groups, uint32(g))
					}
				}
			}
		}
		sort.Slice(groups, func(i, j int) bool { return groups[i] < groups[j] })
		return uid, groups, true
	}
	return 0, nil, false
}

func groupsFromProc(uid int) []uint32 {
	if uid <= 0 {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for _, e := range entries {
		pid, ok := parseInt(e.Name())
		if !ok {
			continue
		}
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			continue
		}
		var procUID = -1
		var groups []uint32
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "Uid:") {
				fields := strings.Fields(strings.TrimPrefix(line, "Uid:"))
				if len(fields) > 0 {
					procUID, _ = strconv.Atoi(fields[0])
				}
			} else if strings.HasPrefix(line, "Groups:") {
				fields := strings.Fields(strings.TrimPrefix(line, "Groups:"))
				for _, f := range fields {
					g, err := strconv.Atoi(f)
					if err == nil && g > 0 && !containsUint32(groups, uint32(g)) {
						groups = append(groups, uint32(g))
					}
				}
			}
		}
		if procUID == uid && len(groups) > 0 {
			sort.Slice(groups, func(i, j int) bool { return groups[i] < groups[j] })
			return groups
		}
	}
	return nil
}

func (t *TermuxEnv) needsCredential() bool {
	return os.Geteuid() != t.UID || os.Getegid() != t.GID
}

func (t *TermuxEnv) credential() *syscall.Credential {
	groups := t.Groups
	if len(groups) == 0 && t.GID > 0 {
		groups = []uint32{uint32(t.GID)}
	}
	return &syscall.Credential{
		Uid:    uint32(t.UID),
		Gid:    uint32(t.GID),
		Groups: groups,
	}
}

func (t *TermuxEnv) baseEnvMap() map[string]string {
	prefix := t.Prefix
	env := map[string]string{
		"HOME":             t.Home,
		"PREFIX":           prefix,
		"PATH":             filepath.Join(prefix, "bin") + ":" + filepath.Join(prefix, "bin", "applets") + ":/system/bin:/system/xbin",
		"LD_LIBRARY_PATH":  filepath.Join(prefix, "lib"),
		"TMPDIR":           filepath.Join(prefix, "tmp"),
		"TERMINFO":         filepath.Join(prefix, "share", "terminfo"),
		"TERM":             "xterm-256color",
		"COLORTERM":        "truecolor",
		"LANG":             "en_US.UTF-8",
		"ANDROID_ROOT":     "/system",
		"ANDROID_DATA":     "/data",
		"EXTERNAL_STORAGE": "/sdcard",
	}
	shell := filepath.Join(prefix, "bin", "bash")
	if !fileExists(shell) {
		shell = filepath.Join(prefix, "bin", "sh")
	}
	env["SHELL"] = shell
	for _, name := range []string{"libtermux-exec-ld-preload.so", "libtermux-exec.so"} {
		p := filepath.Join(prefix, "lib", name)
		if fileExists(p) {
			env["LD_PRELOAD"] = p
			break
		}
	}
	return env
}

func (t *TermuxEnv) execEnv(extra map[string]string) []string {
	m := t.baseEnvMap()
	for k, v := range extra {
		m[k] = v
	}
	return sortedEnv(m)
}

func (t *TermuxEnv) info() TermuxInfo {
	info := TermuxInfo{
		Installed: t.Installed,
		Prefix:    t.Prefix,
		Home:      t.Home,
		UID:       t.UID,
		GID:       t.GID,
	}
	if t.Installed {
		env := t.baseEnvMap()
		info.Shell = env["SHELL"]
		info.Preload = env["LD_PRELOAD"]
	} else {
		info.Error = "Termux data directory was not found at " + t.Prefix
	}
	return info
}

func (t *TermuxEnv) dependencyInfo() DependenciesInfo {
	crond := filepath.Join(t.Prefix, "bin", "crond")
	crontab := filepath.Join(t.Prefix, "bin", "crontab")
	pd := filepath.Join(t.Prefix, "bin", "proot-distro")
	return DependenciesInfo{
		CronieInstalled:      t.Installed && isExecutableFile(crond) && isExecutableFile(crontab),
		ProotDistroInstalled: t.Installed && fileExists(pd),
		CrondPath:            crond,
		CrontabPath:          crontab,
		ProotDistroPath:      pd,
	}
}

func newTermuxCommand(t *TermuxEnv, ctx context.Context, exe string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = t.execEnv(nil)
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
	return cmd
}

func runAsTermuxCommand(t *TermuxEnv, exe string, args []string, stdin string, extraEnv map[string]string, timeout time.Duration) (stdout, stderr string, exitCode int, err error) {
	if t == nil || !t.Installed {
		return "", "", -1, fmt.Errorf("Termux is not installed or its data directory is unavailable")
	}
	if t.UID <= 0 {
		return "", "", -1, fmt.Errorf("could not determine Termux's user id")
	}
	ctx := context.Background()
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), timeout)
		defer cancel()
	}
	cmd := newTermuxCommand(t, ctx, exe, args)
	envMap := t.baseEnvMap()
	for k, v := range extraEnv {
		envMap[k] = v
	}
	cmd.Env = sortedEnv(envMap)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, er bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &er
	runErr := cmd.Run()
	stdout = out.String()
	stderr = er.String()
	if ctx.Err() == context.DeadlineExceeded {
		return stdout, stderr, -1, fmt.Errorf("command timed out")
	}
	if runErr == nil {
		return stdout, stderr, 0, nil
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		return stdout, stderr, ee.ExitCode(), nil
	}
	return stdout, stderr, -1, runErr
}

func termuxPaths(t *TermuxEnv) (crond, crontab, prootDistro string) {
	return filepath.Join(t.Prefix, "bin", "crond"),
		filepath.Join(t.Prefix, "bin", "crontab"),
		filepath.Join(t.Prefix, "bin", "proot-distro")
}
