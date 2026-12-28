package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	serviceIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	distroRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	envKeyRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func defaultConfig() Config {
	return Config{
		Version:  1,
		Services: []ServiceConfig{},
	}
}

func normalizeService(s *ServiceConfig) {
	s.ID = strings.TrimSpace(s.ID)
	s.Name = strings.TrimSpace(s.Name)
	s.Distro = strings.TrimSpace(s.Distro)
	s.WorkDir = strings.TrimSpace(s.WorkDir)
	if s.RunAs == "" {
		s.RunAs = "termux"
	}
	s.RunAs = strings.ToLower(strings.TrimSpace(s.RunAs))
	if s.RestartPolicy == "" {
		s.RestartPolicy = "always"
	}
	s.RestartPolicy = strings.ToLower(strings.TrimSpace(s.RestartPolicy))
	if s.Env == nil {
		s.Env = map[string]string{}
	}
}

func validateService(s *ServiceConfig) error {
	if s.ID == "" {
		return fmt.Errorf("service id is required")
	}
	if !serviceIDRe.MatchString(s.ID) {
		return fmt.Errorf("invalid service id %q", s.ID)
	}
	if s.Name == "" {
		return fmt.Errorf("name is required")
	}
	if len(s.Name) > 128 {
		return fmt.Errorf("name is too long")
	}
	if strings.TrimSpace(s.Command) == "" {
		return fmt.Errorf("command is required")
	}
	if len(s.Command) > 16384 {
		return fmt.Errorf("command is too long")
	}
	if strings.ContainsRune(s.Command, 0) {
		return fmt.Errorf("command contains a NUL byte")
	}
	if s.RunAs != "termux" && s.RunAs != "root" {
		return fmt.Errorf("runAs must be 'termux' or 'root'")
	}
	switch s.RestartPolicy {
	case "always", "on-failure", "never":
	default:
		return fmt.Errorf("restartPolicy must be 'always', 'on-failure', or 'never'")
	}
	if s.Distro != "" {
		if !distroRe.MatchString(s.Distro) {
			return fmt.Errorf("invalid distro name %q", s.Distro)
		}
		if s.RunAs != "termux" {
			return fmt.Errorf("proot-distro services must run as the Termux user")
		}
	}
	if s.WorkDir != "" {
		if strings.ContainsRune(s.WorkDir, 0) {
			return fmt.Errorf("working directory contains a NUL byte")
		}
		if !filepath.IsAbs(s.WorkDir) && s.WorkDir != "~" && !strings.HasPrefix(s.WorkDir, "~/") {
			return fmt.Errorf("working directory must be an absolute path or start with ~/")
		}
	}
	for k, v := range s.Env {
		if !envKeyRe.MatchString(k) {
			return fmt.Errorf("invalid environment variable name %q", k)
		}
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("environment variable %s contains a NUL byte", k)
		}
		if len(v) > 8192 {
			return fmt.Errorf("environment variable %s is too long", k)
		}
	}
	return nil
}

func newServiceID(existing map[string]*managedService) string {
	for {
		buf := make([]byte, 4)
		if _, err := rand.Read(buf); err != nil {
			// crypto/rand should not fail on Android; fall back to time.
			return fmt.Sprintf("svc_%x", time.Now().UnixNano())
		}
		id := "svc_" + hex.EncodeToString(buf)
		if _, ok := existing[id]; !ok {
			return id
		}
	}
}

func loadConfigFile(path string) (Config, error) {
	cfg := defaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return cfg, nil
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		// Preserve the broken file and continue with an empty configuration.
		backup := fmt.Sprintf("%s.bak-%d", path, time.Now().Unix())
		_ = os.Rename(path, backup)
		return defaultConfig(), fmt.Errorf("config was invalid (%v); moved to %s", err, backup)
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	if cfg.Services == nil {
		cfg.Services = []ServiceConfig{}
	}

	// Normalize and drop invalid entries on load, while keeping the rest usable.
	seen := map[string]bool{}
	clean := make([]ServiceConfig, 0, len(cfg.Services))
	for _, s := range cfg.Services {
		normalizeService(&s)
		if s.ID == "" {
			s.ID = newServiceIDMap(seen)
		}
		if seen[s.ID] {
			continue
		}
		if err := validateService(&s); err != nil {
			continue
		}
		seen[s.ID] = true
		clean = append(clean, s)
	}
	cfg.Services = clean
	return cfg, nil
}

func newServiceIDMap(existing map[string]bool) string {
	for {
		buf := make([]byte, 4)
		_, _ = rand.Read(buf)
		id := "svc_" + hex.EncodeToString(buf)
		if !existing[id] {
			return id
		}
	}
}

func saveConfigFile(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
