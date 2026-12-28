package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func (d *Daemon) handleRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var req RPCRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	if err := dec.Decode(&req); err != nil {
		writeRPC(w, newErr(fmt.Errorf("invalid request: %v", err)))
		return
	}
	resp := d.dispatch(req.Action, req.Payload)
	writeRPC(w, resp)
}

func writeRPC(w http.ResponseWriter, resp RPCResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func decodePayload(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return fmt.Errorf("missing payload")
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("invalid payload: %v", err)
	}
	return nil
}

func (d *Daemon) dispatch(action string, payload json.RawMessage) RPCResponse {
	switch action {
	case "ping":
		return newOK(map[string]any{"version": appVersion})
	case "status":
		return newOK(d.statusSnapshot())
	case "service.add":
		return d.rpcServiceAdd(payload)
	case "service.update":
		return d.rpcServiceUpdate(payload)
	case "service.delete":
		return d.rpcServiceDelete(payload)
	case "service.setEnabled":
		return d.rpcServiceSetEnabled(payload)
	case "service.restart":
		return d.rpcServiceRestart(payload)
	case "distro.setEnabled":
		return d.rpcDistroSetEnabled(payload)
	case "cron.setEnabled":
		return d.rpcCronSetEnabled(payload)
	case "cron.get":
		return d.rpcCronGet()
	case "cron.save":
		return d.rpcCronSave(payload)
	case "deps.install":
		return d.rpcDepsInstall(payload)
	case "settings.update":
		return d.rpcSettingsUpdate(payload)
	case "logs.get":
		return d.rpcLogsGet(payload)
	case "daemon.shutdown":
		go func() {
			time.Sleep(150 * time.Millisecond)
			d.requestShutdown()
		}()
		return newOK(map[string]any{"shuttingDown": true})
	default:
		return newErr(fmt.Errorf("unknown action %q", action))
	}
}

func (d *Daemon) replaceConfigService(sc ServiceConfig) {
	for i := range d.cfg.Services {
		if d.cfg.Services[i].ID == sc.ID {
			d.cfg.Services[i] = sc
			return
		}
	}
	d.cfg.Services = append(d.cfg.Services, sc)
}

func (d *Daemon) removeConfigService(id string) {
	out := make([]ServiceConfig, 0, len(d.cfg.Services))
	for _, sc := range d.cfg.Services {
		if sc.ID != id {
			out = append(out, sc)
		}
	}
	d.cfg.Services = out
}

func (d *Daemon) rpcServiceAdd(payload json.RawMessage) RPCResponse {
	var sc ServiceConfig
	if err := decodePayload(payload, &sc); err != nil {
		return newErr(err)
	}
	normalizeService(&sc)

	d.mu.Lock()
	defer d.mu.Unlock()
	if sc.ID != "" {
		if !serviceIDRe.MatchString(sc.ID) {
			return newErr(fmt.Errorf("invalid service id %q", sc.ID))
		}
		if _, exists := d.services[sc.ID]; exists {
			return newErr(fmt.Errorf("a service with id %q already exists", sc.ID))
		}
	} else {
		sc.ID = newServiceID(d.services)
	}
	if err := validateService(&sc); err != nil {
		return newErr(err)
	}
	st := &managedService{cfg: sc, status: "stopped"}
	d.services[sc.ID] = st
	d.cfg.Services = append(d.cfg.Services, sc)
	if err := d.saveConfigLocked(); err != nil {
		delete(d.services, sc.ID)
		d.removeConfigService(sc.ID)
		return newErr(fmt.Errorf("could not save config: %v", err))
	}
	if sc.Enabled {
		d.startServiceLocked(st)
	}
	return newOK(d.statusLocked(discoverTermux()))
}

func (d *Daemon) rpcServiceUpdate(payload json.RawMessage) RPCResponse {
	var sc ServiceConfig
	if err := decodePayload(payload, &sc); err != nil {
		return newErr(err)
	}
	normalizeService(&sc)

	d.mu.Lock()
	defer d.mu.Unlock()
	if sc.ID == "" {
		return newErr(fmt.Errorf("service id is required"))
	}
	st := d.services[sc.ID]
	if st == nil {
		return newErr(fmt.Errorf("service %q was not found", sc.ID))
	}
	if err := validateService(&sc); err != nil {
		return newErr(err)
	}
	newCfg := d.cfg
	newCfg.Services = append([]ServiceConfig(nil), d.cfg.Services...)
	found := false
	for i := range newCfg.Services {
		if newCfg.Services[i].ID == sc.ID {
			newCfg.Services[i] = sc
			found = true
			break
		}
	}
	if !found {
		return newErr(fmt.Errorf("service %q was not found", sc.ID))
	}
	if err := d.saveConfigValueLocked(newCfg); err != nil {
		return newErr(fmt.Errorf("could not save config: %v", err))
	}
	d.stopServiceLocked(st, "service updated")
	d.cfg = newCfg
	st.cfg = sc
	if sc.Enabled {
		d.startServiceLocked(st)
	}
	return newOK(d.statusLocked(discoverTermux()))
}

func (d *Daemon) rpcServiceDelete(payload json.RawMessage) RPCResponse {
	var req IDRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.services[req.ID]
	if st == nil {
		return newErr(fmt.Errorf("service %q was not found", req.ID))
	}
	oldServices := d.cfg.Services
	d.removeConfigService(req.ID)
	if err := d.saveConfigLocked(); err != nil {
		d.cfg.Services = oldServices
		return newErr(fmt.Errorf("could not save config: %v", err))
	}
	d.stopServiceLocked(st, "service deleted")
	delete(d.services, req.ID)
	removeFile(d.servicePidPath(req.ID))
	logPath := d.serviceLogPath(req.ID)
	removeFile(logPath)
	removeFile(logPath + ".old")
	return newOK(d.statusLocked(discoverTermux()))
}

func (d *Daemon) rpcServiceSetEnabled(payload json.RawMessage) RPCResponse {
	var req SetEnabledRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.services[req.ID]
	if st == nil {
		return newErr(fmt.Errorf("service %q was not found", req.ID))
	}
	oldEnabled := st.cfg.Enabled
	st.cfg.Enabled = req.Enabled
	d.replaceConfigService(st.cfg)
	if err := d.saveConfigLocked(); err != nil {
		st.cfg.Enabled = oldEnabled
		d.replaceConfigService(st.cfg)
		return newErr(fmt.Errorf("could not save config: %v", err))
	}
	if req.Enabled {
		if st.pid == 0 {
			d.startServiceLocked(st)
		}
	} else {
		d.stopServiceLocked(st, "disabled")
	}
	return newOK(d.statusLocked(discoverTermux()))
}

func (d *Daemon) rpcServiceRestart(payload json.RawMessage) RPCResponse {
	var req IDRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.services[req.ID]
	if st == nil {
		return newErr(fmt.Errorf("service %q was not found", req.ID))
	}
	if !st.cfg.Enabled {
		return newErr(fmt.Errorf("enable the service before restarting it"))
	}
	d.stopServiceLocked(st, "restart requested")
	d.startServiceLocked(st)
	return newOK(d.statusLocked(discoverTermux()))
}

func (d *Daemon) rpcDistroSetEnabled(payload json.RawMessage) RPCResponse {
	var req DistroSetEnabledRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	alias := strings.TrimSpace(req.Alias)
	if alias == "" {
		return newErr(fmt.Errorf("distro alias is required"))
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var matched []*managedService
	for _, sc := range d.cfg.Services {
		if sc.Distro == alias {
			if st := d.services[sc.ID]; st != nil {
				matched = append(matched, st)
			}
		}
	}
	if len(matched) == 0 {
		return newErr(fmt.Errorf("no services are assigned to distro %q", alias))
	}
	prevEnabled := make([]bool, len(matched))
	for i, st := range matched {
		prevEnabled[i] = st.cfg.Enabled
		st.cfg.Enabled = req.Enabled
		d.replaceConfigService(st.cfg)
	}
	if err := d.saveConfigLocked(); err != nil {
		for i, st := range matched {
			st.cfg.Enabled = prevEnabled[i]
			d.replaceConfigService(st.cfg)
		}
		return newErr(fmt.Errorf("could not save config: %v", err))
	}
	if req.Enabled {
		for _, st := range matched {
			if st.pid == 0 {
				d.startServiceLocked(st)
			}
		}
	} else {
		for _, st := range matched {
			d.stopServiceLocked(st, "distro disabled")
		}
	}
	return newOK(d.statusLocked(discoverTermux()))
}

func (d *Daemon) rpcCronSetEnabled(payload json.RawMessage) RPCResponse {
	var req CronSetEnabledRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	oldEnabled := d.cfg.Cron.Enabled
	d.cfg.Cron.Enabled = req.Enabled
	if req.Enabled {
		d.install.err = ""
	}
	if err := d.saveConfigLocked(); err != nil {
		d.cfg.Cron.Enabled = oldEnabled
		return newErr(fmt.Errorf("could not save config: %v", err))
	}
	d.syncCronLocked()
	return newOK(d.statusLocked(discoverTermux()))
}

func (d *Daemon) rpcCronGet() RPCResponse {
	t := discoverTermux()
	res, err := cronGetContent(t)
	if err != nil {
		return newErr(err)
	}
	return newOK(res)
}

func (d *Daemon) rpcCronSave(payload json.RawMessage) RPCResponse {
	var req CronSaveRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	t := discoverTermux()
	res, err := cronSaveContent(t, req.Content)
	if err != nil {
		return newErr(err)
	}
	return newOK(res)
}

func (d *Daemon) rpcDepsInstall(payload json.RawMessage) RPCResponse {
	var req InstallRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	target := strings.TrimSpace(req.Target)
	if target != "cronie" && target != "proot-distro" {
		return newErr(fmt.Errorf("unknown dependency %q", target))
	}
	t := discoverTermux()
	if !t.Installed {
		return newErr(fmt.Errorf("Termux is not installed or its data directory is unavailable"))
	}
	// Reject a second install before checking installed state, so the UI can
	// tell the difference between "already running" and "already installed".
	d.mu.Lock()
	if d.install.running {
		err := fmt.Errorf("an installation is already running (%s)", d.install.target)
		d.mu.Unlock()
		return newErr(err)
	}
	d.mu.Unlock()

	deps := t.dependencyInfo()
	if target == "cronie" && deps.CronieInstalled {
		return newOK(d.statusSnapshot())
	}
	if target == "proot-distro" && deps.ProotDistroInstalled {
		return newOK(d.statusSnapshot())
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.startInstallLocked(target, t); err != nil {
		return newErr(err)
	}
	return newOK(d.statusLocked(t))
}

func (d *Daemon) rpcSettingsUpdate(payload json.RawMessage) RPCResponse {
	var req SettingsUpdateRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	oldAutoInstall := d.cfg.Settings.AutoInstallCronie
	d.cfg.Settings.AutoInstallCronie = req.AutoInstallCronie
	if req.AutoInstallCronie {
		d.install.err = ""
	}
	if err := d.saveConfigLocked(); err != nil {
		d.cfg.Settings.AutoInstallCronie = oldAutoInstall
		return newErr(fmt.Errorf("could not save config: %v", err))
	}
	d.syncCronLocked()
	return newOK(d.statusLocked(discoverTermux()))
}

func (d *Daemon) rpcLogsGet(payload json.RawMessage) RPCResponse {
	var req LogsGetRequest
	if err := decodePayload(payload, &req); err != nil {
		return newErr(err)
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		return newErr(fmt.Errorf("log target is required"))
	}
	path, err := d.logPathForTarget(target)
	if err != nil {
		return newErr(err)
	}
	content, exists := readLogTail(path, req.Lines)
	return newOK(LogsResponse{
		Target:  target,
		Path:    path,
		Exists:  exists,
		Content: content,
	})
}

func (d *Daemon) logPathForTarget(target string) (string, error) {
	switch target {
	case "daemon":
		return d.daemonLogPath(), nil
	case "crond":
		return d.crondLogPath(), nil
	case "install":
		return d.installLogPath(), nil
	}
	if strings.HasPrefix(target, "service:") {
		id := strings.TrimPrefix(target, "service:")
		d.mu.Lock()
		_, ok := d.services[id]
		d.mu.Unlock()
		if !ok {
			return "", fmt.Errorf("service %q was not found", id)
		}
		return d.serviceLogPath(id), nil
	}
	return "", fmt.Errorf("unknown log target %q", target)
}
