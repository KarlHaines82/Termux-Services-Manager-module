package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func doRPC(dataDir, action string, payload json.RawMessage) RPCResponse {
	socketPath := filepath.Join(dataDir, "run", "control.sock")
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	client := &http.Client{Transport: transport, Timeout: 25 * time.Second}
	defer transport.CloseIdleConnections()

	reqBody, err := json.Marshal(RPCRequest{Action: action, Payload: payload})
	if err != nil {
		return newErr(err)
	}
	req, err := http.NewRequest(http.MethodPost, "http://unix/rpc", bytes.NewReader(reqBody))
	if err != nil {
		return newErr(err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return newErrString(friendlyConnError(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return newErr(fmt.Errorf("could not read supervisor response: %v", err))
	}
	if resp.StatusCode != http.StatusOK {
		return newErr(fmt.Errorf("supervisor returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
	}
	var out RPCResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return newErr(fmt.Errorf("invalid supervisor response: %v", err))
	}
	return out
}

func friendlyConnError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) || os.IsNotExist(err) {
		return "supervisor is not running"
	}
	return "could not reach supervisor: " + err.Error()
}

func ensureDaemon(dataDir string) RPCResponse {
	if r := doRPC(dataDir, "ping", nil); r.OK {
		return newOK(map[string]any{"alreadyRunning": true})
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "logs"), 0700); err != nil {
		return newErr(err)
	}
	logPath := filepath.Join(dataDir, "logs", "daemon.log")
	rotateLog(logPath, maxLogBytes)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return newErr(fmt.Errorf("could not open daemon log: %v", err))
	}
	exe, err := os.Executable()
	if err != nil {
		_ = logFile.Close()
		return newErr(err)
	}
	cmd := exec.Command(exe, "serve")
	cmd.Env = append(os.Environ(), "TSM_DATA_DIR="+dataDir)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return newErr(fmt.Errorf("could not start supervisor: %v", err))
	}
	_ = logFile.Close()
	_ = cmd.Process.Release()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if r := doRPC(dataDir, "ping", nil); r.OK {
			return newOK(map[string]any{"started": true})
		}
	}
	return newErr(fmt.Errorf("supervisor did not start; check %s", logPath))
}
