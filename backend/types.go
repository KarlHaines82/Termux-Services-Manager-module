package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"
)

const (
	appVersion          = "1.0.0"
	moduleID            = "termux-services-manager"
	defaultDataDir      = "/data/adb/termux-services"
	defaultTermuxPrefix = "/data/data/com.termux/files/usr"
	defaultTermuxHome   = "/data/data/com.termux/files/home"
)

// ---- persisted configuration ----

type ServiceConfig struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Command       string            `json:"command"`
	Distro        string            `json:"distro,omitempty"`
	RunAs         string            `json:"runAs,omitempty"`
	Enabled       bool              `json:"enabled"`
	RestartPolicy string            `json:"restartPolicy,omitempty"`
	WorkDir       string            `json:"workDir,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
}

type CronConfig struct {
	Enabled bool `json:"enabled"`
}

type Settings struct {
	AutoInstallCronie bool `json:"autoInstallCronie"`
}

type Config struct {
	Version  int             `json:"version"`
	Services []ServiceConfig `json:"services"`
	Cron     CronConfig      `json:"cron"`
	Settings Settings        `json:"settings"`
}

// ---- RPC protocol ----

type RPCRequest struct {
	Action  string          `json:"action"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type RPCResponse struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

func newOK(data any) RPCResponse {
	if data == nil {
		return RPCResponse{OK: true}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return newErr(err)
	}
	return RPCResponse{OK: true, Data: raw}
}

func newErr(err error) RPCResponse {
	return RPCResponse{OK: false, Error: err.Error()}
}

func newErrString(msg string) RPCResponse {
	return RPCResponse{OK: false, Error: msg}
}

// ---- RPC request payloads ----

type IDRequest struct {
	ID string `json:"id"`
}

type SetEnabledRequest struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

type DistroSetEnabledRequest struct {
	Alias   string `json:"alias"`
	Enabled bool   `json:"enabled"`
}

type CronSetEnabledRequest struct {
	Enabled bool `json:"enabled"`
}

type CronSaveRequest struct {
	Content string `json:"content"`
}

type InstallRequest struct {
	Target string `json:"target"`
}

type SettingsUpdateRequest struct {
	AutoInstallCronie bool `json:"autoInstallCronie"`
}

type LogsGetRequest struct {
	Target string `json:"target"`
	Lines  int    `json:"lines"`
}

// ---- API views ----

type DaemonInfo struct {
	Version   string `json:"version"`
	PID       int    `json:"pid"`
	StartedAt int64  `json:"startedAt"`
	DataDir   string `json:"dataDir"`
}

type TermuxInfo struct {
	Installed bool   `json:"installed"`
	Prefix    string `json:"prefix"`
	Home      string `json:"home"`
	UID       int    `json:"uid"`
	GID       int    `json:"gid"`
	Shell     string `json:"shell,omitempty"`
	Preload   string `json:"preload,omitempty"`
	Error     string `json:"error,omitempty"`
}

type DependenciesInfo struct {
	CronieInstalled      bool   `json:"cronieInstalled"`
	ProotDistroInstalled bool   `json:"prootDistroInstalled"`
	CrondPath            string `json:"crondPath"`
	CrontabPath          string `json:"crontabPath"`
	ProotDistroPath      string `json:"prootDistroPath"`
}

type DistroInfo struct {
	Alias string `json:"alias"`
}

type ServiceView struct {
	ServiceConfig
	Status        string `json:"status"`
	PID           int    `json:"pid,omitempty"`
	StartedAt     int64  `json:"startedAt,omitempty"`
	Restarts      int    `json:"restarts"`
	LastExitCode  int    `json:"lastExitCode"`
	HasExit       bool   `json:"hasExit"`
	LastExitAt    int64  `json:"lastExitAt,omitempty"`
	LastError     string `json:"lastError,omitempty"`
	NextRestartAt int64  `json:"nextRestartAt,omitempty"`
	LogPath       string `json:"logPath"`
}

type CronView struct {
	Enabled       bool   `json:"enabled"`
	Installed     bool   `json:"installed"`
	Status        string `json:"status"`
	Managed       bool   `json:"managed"`
	PID           int    `json:"pid,omitempty"`
	ExternalPIDs  []int  `json:"externalPids,omitempty"`
	Restarts      int    `json:"restarts"`
	LastError     string `json:"lastError,omitempty"`
	NextRestartAt int64  `json:"nextRestartAt,omitempty"`
	LogPath       string `json:"logPath"`
}

type InstallInfo struct {
	Running bool   `json:"running"`
	Target  string `json:"target,omitempty"`
	Error   string `json:"error,omitempty"`
	LogPath string `json:"logPath"`
}

type StatusResponse struct {
	Daemon       DaemonInfo       `json:"daemon"`
	Termux       TermuxInfo       `json:"termux"`
	Dependencies DependenciesInfo `json:"dependencies"`
	Cron         CronView         `json:"cron"`
	Install      InstallInfo      `json:"install"`
	Services     []ServiceView    `json:"services"`
	Distros      []DistroInfo     `json:"distros"`
	Settings     Settings         `json:"settings"`
}

type CronContentResponse struct {
	Content string `json:"content"`
	Exists  bool   `json:"exists"`
}

type LogsResponse struct {
	Target  string `json:"target"`
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Content string `json:"content"`
}

// ---- syscall / helper types ----

type pidRecord struct {
	PID       int    `json:"pid"`
	PGID      int    `json:"pgid"`
	StartTime uint64 `json:"startTime"`
	ID        string `json:"id,omitempty"`
}

type managedService struct {
	cfg       ServiceConfig
	status    string
	runID     uint64
	cmd       *exec.Cmd
	pid       int
	pgid      int
	startedAt time.Time
	restarts  int
	quickFail int
	lastCode  int
	hasExit   bool
	lastExit  time.Time
	lastError string
	nextAt    time.Time
	timer     *time.Timer
}

type cronRuntime struct {
	status    string
	runID     uint64
	cmd       *exec.Cmd
	pid       int
	pgid      int
	startedAt time.Time
	restarts  int
	quickFail int
	lastError string
	nextAt    time.Time
	timer     *time.Timer
}

type installRuntime struct {
	running bool
	target  string
	err     string
	cancel  context.CancelFunc
	done    chan struct{}
}

func unixMs(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
