(() => {
  'use strict';

  const MODULE_ID = 'termux-services-manager';
  const POLL_MS = 2000;
  const LOG_LINES = 500;

  const state = {
    status: null,
    activeTab: 'services',
    connectionError: '',
    connectionFatal: false,
    helperMissing: false,
    fetching: false,
    starting: false,
    dismissedInstallError: '',
    lastInstallTarget: '',
    logs: {
      target: 'daemon',
      loadedTarget: '',
      text: null,
      path: '',
      exists: false,
      optionsHtml: '',
    },
    cron: {
      loaded: false,
      attempted: false,
      dirty: false,
      content: '',
      exists: false,
      error: '',
    },
    dialog: {
      open: false,
      lastFocus: null,
    },
  };

  let tsmBinary = '';
  let snackbarTimer = 0;
  const els = {};

  // ---------- generic helpers ----------

  function esc(value) {
    return String(value == null ? '' : value).replace(/[&<>"']/g, (ch) => {
      switch (ch) {
        case '&':
          return '&amp;';
        case '<':
          return '&lt;';
        case '>':
          return '&gt;';
        case '"':
          return '&quot;';
        default:
          return '&#39;';
      }
    });
  }

  function errorMessage(err) {
    if (!err) return 'Unknown error';
    return String(err.message || err);
  }

  function formatTime(ms) {
    if (!ms) return '';
    try {
      return new Date(ms).toLocaleTimeString([], {
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
      });
    } catch (_) {
      return new Date(ms).toLocaleTimeString();
    }
  }

  function shQuote(value) {
    return "'" + String(value).replace(/'/g, "'\\''") + "'";
  }

  function isConnectionError(message) {
    return /supervisor is not running|could not reach supervisor|No response from the supervisor|No response while starting|WebUI bridge|helper was not found|supervisor did not start/i.test(
      message || ''
    );
  }

  function encodeBase64(text) {
    if (typeof TextEncoder !== 'undefined') {
      const bytes = new TextEncoder().encode(text);
      let binary = '';
      const chunk = 0x8000;
      for (let i = 0; i < bytes.length; i += chunk) {
        binary += String.fromCharCode.apply(null, bytes.subarray(i, i + chunk));
      }
      return btoa(binary);
    }
    return btoa(unescape(encodeURIComponent(text)));
  }

  function parseEnvelope(raw) {
    const text = String(raw == null ? '' : raw).trim();
    if (!text) return null;
    const candidates = [text];
    const lines = text
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
    if (lines.length && lines[lines.length - 1] !== text) {
      candidates.push(lines[lines.length - 1]);
    }
    for (const item of candidates) {
      try {
        const parsed = JSON.parse(item);
        if (parsed && typeof parsed === 'object') return parsed;
      } catch (_) {
        // try the next candidate
      }
    }
    return null;
  }

  // ---------- KernelSU WebUI bridge / RPC ----------

  function getBridge() {
    try {
      if (typeof ksu !== 'undefined' && ksu) return ksu;
    } catch (_) {
      // ignore and check window below
    }
    return window.ksu || null;
  }

  function bridgeAvailable() {
    const bridge = getBridge();
    return !!(bridge && typeof bridge.exec === 'function');
  }

  function execShell(command) {
    const bridge = getBridge();
    if (!bridge || typeof bridge.exec !== 'function') {
      throw new Error('The KernelSU WebUI bridge is not available. Open this page from your module manager.');
    }
    const out = bridge.exec(command);
    return out == null ? '' : String(out);
  }

  function findTsmBinary() {
    if (tsmBinary) return tsmBinary;
    if (!bridgeAvailable()) return '';

    const candidates = [];
    try {
      const bridge = getBridge();
      if (typeof bridge.moduleInfo === 'function') {
        let info = bridge.moduleInfo();
        if (typeof info === 'string') {
          try {
            info = JSON.parse(info);
          } catch (_) {
            info = null;
          }
        }
        if (info && typeof info === 'object') {
          for (const key of ['moduleDir', 'modulePath', 'path']) {
            if (typeof info[key] === 'string' && info[key].trim()) {
              candidates.push(info[key].trim());
            }
          }
        }
      }
    } catch (_) {
      // fall back to the standard module path
    }
    candidates.push('/data/adb/modules/' + MODULE_ID);

    for (const dir of candidates) {
      const clean = dir.replace(/\/+$/, '');
      if (!clean) continue;
      const candidate = clean.endsWith('/bin/tsm') ? clean : clean + '/bin/tsm';
      try {
        const exists = execShell(`[ -x ${shQuote(candidate)} ] && printf 1 || printf 0`).trim();
        if (exists === '1') {
          tsmBinary = candidate;
          return candidate;
        }
      } catch (_) {
        // bridge unavailable; caller will report it
      }
    }
    return '';
  }

  function rpcCall(action, payload) {
    if (!bridgeAvailable()) {
      state.connectionFatal = true;
      return {
        ok: false,
        error: 'The KernelSU WebUI bridge is not available. Open this page from KernelSU, APatch, or Magisk.',
      };
    }
    const bin = findTsmBinary();
    if (!bin) {
      state.helperMissing = true;
      return { ok: false, error: 'Termux Services helper was not found in the module directory.' };
    }

    let command = `${shQuote(bin)} call ${shQuote(action)}`;
    if (payload !== undefined && payload !== null) {
      command += ' ' + encodeBase64(JSON.stringify(payload));
    }
    command += ' 2>/dev/null';

    let raw = '';
    try {
      raw = execShell(command);
    } catch (err) {
      return { ok: false, error: errorMessage(err) };
    }
    const envelope = parseEnvelope(raw);
    if (!envelope) {
      return { ok: false, error: 'No response from the supervisor helper.' };
    }
    return {
      ok: !!envelope.ok,
      data: envelope.data,
      error: envelope.error || (envelope.ok ? '' : 'Request failed.'),
    };
  }

  // ---------- snackbar / banners / connection state ----------

  function showSnackbar(message, isError) {
    if (!els.snackbar) return;
    els.snackbar.textContent = message || 'Done.';
    els.snackbar.classList.toggle('error', !!isError);
    els.snackbar.classList.add('show');
    window.clearTimeout(snackbarTimer);
    snackbarTimer = window.setTimeout(() => {
      els.snackbar.classList.remove('show');
    }, 3800);
  }

  function updateFabAvailability() {
    if (!els.fab) return;
    els.fab.disabled = !state.status || !!state.connectionError;
  }

  function setConnectionError(message, fatal) {
    const nextMessage = message || '';
    const nextFatal = fatal === undefined ? state.connectionFatal : !!fatal;
    const changed = state.connectionError !== nextMessage || state.connectionFatal !== nextFatal;
    state.connectionError = nextMessage;
    state.connectionFatal = nextFatal;
    if (changed) {
      renderBanners();
      renderSubtitle();
      updateFabAvailability();
    }
  }

  function handleRpcFailure(message, formErrorEl) {
    const msg = message || 'Request failed.';
    if (formErrorEl) {
      showFormError(formErrorEl, msg);
    } else {
      showSnackbar(msg, true);
    }
    if (isConnectionError(msg)) {
      const fatal = state.helperMissing || !bridgeAvailable();
      setConnectionError(msg, fatal);
    }
  }

  function renderBanners() {
    if (!els.banners) return;
    const html = [];

    if (state.connectionError) {
      const action = state.connectionFatal
        ? ''
        : '<div class="banner-actions"><button type="button" class="btn tonal small" data-action="start-supervisor">Start supervisor</button></div>';
      html.push(
        `<div class="banner error"><div><strong>Supervisor unavailable.</strong><br>${esc(
          state.connectionError
        )}</div>${action}</div>`
      );
    }

    const st = state.status;
    if (st && !state.connectionError) {
      if (st.termux && !st.termux.installed) {
        html.push(
          `<div class="banner"><div><strong>Termux was not detected.</strong><br>${esc(
            st.termux.error || 'Termux data was not found.'
          )} Services stay paused and retry automatically once Termux is available.</div></div>`
        );
      }
      if (st.install && st.install.running) {
        html.push(
          `<div class="banner info"><div class="row gap-sm"><span class="spinner"></span><div><strong>Installing ${esc(
            st.install.target || 'package'
          )}…</strong><br>Installing with pkg as the Termux user. This can take a few minutes.</div></div><div class="banner-actions"><button type="button" class="btn tonal small" data-action="view-install-log">View install log</button></div></div>`
        );
      } else if (
        st.install &&
        st.install.error &&
        state.dismissedInstallError !== st.install.error
      ) {
        html.push(
          `<div class="banner error"><div><strong>Installation failed.</strong><br>${esc(
            st.install.error
          )}</div><div class="banner-actions"><button type="button" class="btn tonal small" data-action="view-install-log">View install log</button><button type="button" class="btn text small" data-action="dismiss-install-error">Dismiss</button></div></div>`
        );
      }
    }

    els.banners.innerHTML = html.join('');
  }

  function renderSubtitle() {
    if (!els.subtitle) return;
    if (state.connectionError) {
      els.subtitle.textContent = 'Supervisor unavailable';
      return;
    }
    if (!state.status) {
      els.subtitle.textContent = state.starting ? 'Starting supervisor…' : 'Connecting…';
      return;
    }
    const st = state.status;
    const services = st.services || [];
    const enabled = services.filter((s) => s.enabled).length;
    const running = services.filter((s) => s.status === 'running').length;
    let text = `v${st.daemon.version} · PID ${st.daemon.pid} · ${running}/${enabled} services running`;
    if (st.cron && st.cron.enabled) {
      text += ` · cron ${st.cron.status}`;
    }
    els.subtitle.textContent = text;
  }

  function loadingHtml(label) {
    return `<div class="empty-state"><span class="spinner"></span><div>${esc(label || 'Loading…')}</div></div>`;
  }

  // ---------- status application / supervisor lifecycle ----------

  function resetCronState() {
    state.cron.loaded = false;
    state.cron.attempted = false;
    state.cron.dirty = false;
    state.cron.content = '';
    state.cron.exists = false;
    state.cron.error = '';
    if (els.cronText) els.cronText.value = '';
    updateCronPreview();
  }

  function applyStatus(next) {
    if (!next || typeof next !== 'object' || !next.daemon) return false;
    const prev = state.status;
    const prevJson = prev ? JSON.stringify(prev) : '';
    const nextJson = JSON.stringify(next);
    const prevRunning = !!(prev && prev.install && prev.install.running);
    const nowRunning = !!(next.install && next.install.running);
    const prevCronie = !!(prev && prev.dependencies && prev.dependencies.cronieInstalled);
    const nowCronie = !!(next.dependencies && next.dependencies.cronieInstalled);

    if (nowRunning && !prevRunning) {
      state.dismissedInstallError = '';
      state.lastInstallTarget = next.install.target || state.lastInstallTarget;
    }
    if (prevRunning && !nowRunning) {
      if (next.install.error) {
        showSnackbar(`Installation failed: ${next.install.error}`, true);
      } else {
        showSnackbar(`Installed ${state.lastInstallTarget || 'package'}.`, false);
      }
    }
    if (!prevCronie && nowCronie) {
      resetCronState();
    } else if (prevCronie && !nowCronie) {
      resetCronState();
    }

    const hadError = !!state.connectionError;
    state.status = next;
    state.connectionError = '';
    state.connectionFatal = false;

    if (prevJson !== nextJson || hadError) {
      renderAll();
      if (state.activeTab === 'cron') {
        ensureCronLoaded(false);
      }
    }
    return true;
  }

  function refreshStatus(opts = {}) {
    if (state.fetching) return;
    state.fetching = true;
    try {
      const res = rpcCall('status');
      if (!res.ok || !res.data) {
        const msg = res.error || 'Supervisor did not return status.';
        const fatal = state.helperMissing || !bridgeAvailable();
        setConnectionError(msg, fatal);
        if (!opts.silent) showSnackbar(msg, true);
        return;
      }
      applyStatus(res.data);
      if (state.activeTab === 'logs') {
        loadLogs({ silent: true });
      }
    } catch (err) {
      const msg = errorMessage(err);
      setConnectionError(msg, false);
      if (!opts.silent) showSnackbar(msg, true);
    } finally {
      state.fetching = false;
    }
  }

  function startSupervisor(opts = {}) {
    if (state.starting) return;
    state.starting = true;

    if (!bridgeAvailable()) {
      state.starting = false;
      const msg =
        'The KernelSU WebUI bridge is not available. Open this page from KernelSU, APatch, or Magisk.';
      setConnectionError(msg, true);
      if (!opts.silent) showSnackbar(msg, true);
      renderSubtitle();
      return;
    }

    const bin = findTsmBinary();
    if (!bin) {
      state.starting = false;
      state.helperMissing = true;
      const msg = `Termux Services helper was not found at /data/adb/modules/${MODULE_ID}/bin/tsm. Reinstall the module.`;
      setConnectionError(msg, true);
      if (!opts.silent) showSnackbar(msg, true);
      renderSubtitle();
      return;
    }

    if (els.subtitle) els.subtitle.textContent = 'Starting supervisor…';

    let res;
    try {
      const raw = execShell(`${shQuote(bin)} start 2>/dev/null`);
      const envelope = parseEnvelope(raw);
      res = envelope
        ? {
            ok: !!envelope.ok,
            data: envelope.data,
            error: envelope.error || (envelope.ok ? '' : 'Failed to start supervisor.'),
          }
        : { ok: false, error: 'No response while starting the supervisor.' };
    } catch (err) {
      res = { ok: false, error: errorMessage(err) };
    }

    state.starting = false;
    if (!res.ok) {
      const msg = res.error || 'Failed to start supervisor.';
      setConnectionError(msg, false);
      if (!opts.silent) showSnackbar(msg, true);
      renderSubtitle();
      return;
    }

    state.connectionError = '';
    state.connectionFatal = false;
    refreshStatus({ silent: true });
    if (!state.connectionError && opts.notifySuccess) {
      showSnackbar('Supervisor started.', false);
    }
  }

  function performAction(action, payload, opts = {}) {
    const res = rpcCall(action, payload);
    if (!res.ok) {
      const msg = res.error || 'Request failed.';
      handleRpcFailure(msg, opts.formErrorEl);
      return { ok: false, error: msg };
    }
    if (res.data && typeof res.data === 'object' && res.data.daemon) {
      applyStatus(res.data);
    } else if (opts.refreshStatus !== false) {
      refreshStatus({ silent: true });
    }
    if (opts.successMessage) {
      showSnackbar(opts.successMessage, false);
    }
    return { ok: true, data: res.data };
  }

  // ---------- services tab ----------

  function serviceLabel(service) {
    if (service.status === 'running') return 'Running';
    if (service.status === 'restarting') return 'Restarting';
    if (service.status === 'failed') return 'Failed';
    if (service.status === 'stopped') return service.enabled ? 'Stopped' : 'Disabled';
    return service.status ? service.status[0].toUpperCase() + service.status.slice(1) : 'Unknown';
  }

  function serviceChipClass(status) {
    switch (status) {
      case 'running':
        return 'running';
      case 'failed':
        return 'failed';
      case 'restarting':
        return 'restarting';
      default:
        return 'stopped';
    }
  }

  function restartPolicyLabel(policy) {
    if (policy === 'on-failure') return 'Restart: on failure';
    if (policy === 'never') return 'Restart: never';
    return 'Restart: always';
  }

  function findService(id) {
    if (!state.status) return null;
    return (state.status.services || []).find((s) => s.id === id) || null;
  }

  function serviceCardHtml(service) {
    const label = serviceLabel(service);
    const statusClass = service.enabled ? serviceChipClass(service.status) : 'stopped';
    const chips = [
      `<span class="chip ${statusClass}"><span class="dot"></span>${esc(label)}</span>`,
    ];
    if (service.distro) {
      chips.push(`<span class="chip primary">Distro: ${esc(service.distro)}</span>`);
    }
    if (service.runAs === 'root') {
      chips.push('<span class="chip">Root</span>');
    }
    chips.push(`<span class="chip">${esc(restartPolicyLabel(service.restartPolicy))}</span>`);
    if (service.status === 'running' && service.pid) {
      chips.push(`<span class="chip">PID ${service.pid}</span>`);
    }

    const details = [];
    if (service.status === 'running' && service.startedAt) {
      details.push(`Started ${formatTime(service.startedAt)}`);
    }
    if (service.status === 'restarting' && service.nextRestartAt) {
      details.push(`Next restart at ${formatTime(service.nextRestartAt)}`);
    }
    if (service.hasExit && service.lastExitAt && !service.lastError) {
      details.push(`Last exit code ${service.lastExitCode} at ${formatTime(service.lastExitAt)}`);
    } else if (service.hasExit && service.lastExitAt) {
      details.push(`Last exit at ${formatTime(service.lastExitAt)}`);
    }
    if (service.restarts > 0) {
      details.push(`Restarts: ${service.restarts}`);
    }
    if (!details.length && !service.lastError) {
      details.push(
        service.enabled
          ? 'Waiting for the supervisor to start this service.'
          : 'Enable this service to run it on boot and keep it supervised.'
      );
    }

    const detailsHtml = details.map((line) => `<div class="meta">${esc(line)}</div>`).join('');
    const errorHtml = service.lastError
      ? `<div class="meta error-text">${esc(service.lastError)}</div>`
      : '';
    const restartDisabled = !service.enabled ? 'disabled' : '';

    return `<div class="card service-card">
      <div class="row between service-card-head">
        <div class="service-title-wrap">
          <div class="service-name">${esc(service.name)}</div>
          <div class="chips">${chips.join('')}</div>
        </div>
        <input type="checkbox" class="switch service-switch" data-id="${esc(service.id)}" ${
          service.enabled ? 'checked' : ''
        } aria-label="Enable ${esc(service.name)}">
      </div>
      <code class="service-command" title="${esc(service.command)}">${esc(service.command)}</code>
      ${detailsHtml}${errorHtml}
      <div class="card-actions">
        <button type="button" class="btn text small" data-action="edit-service" data-id="${esc(
          service.id
        )}">Edit</button>
        <button type="button" class="btn text small" data-action="view-service-logs" data-id="${esc(
          service.id
        )}">Logs</button>
        <button type="button" class="btn text small" data-action="restart-service" data-id="${esc(
          service.id
        )}" ${restartDisabled}>Restart</button>
        <button type="button" class="btn text small danger" data-action="delete-service" data-id="${esc(
          service.id
        )}">Delete</button>
      </div>
    </div>`;
  }

  function renderServices() {
    if (!els.servicesContent) return;
    if (!state.status) {
      els.servicesContent.innerHTML = loadingHtml('Connecting to supervisor…');
      return;
    }
    const services = state.status.services || [];
    if (!services.length) {
      els.servicesContent.innerHTML = `<div class="card"><div class="empty-state">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 6h16v2H4V6Zm0 5h16v2H4v-2Zm0 5h10v2H4v-2Zm14.5-2.5L21 16l-2.5 2.5V17H16v-2h2.5v-1.5Z"/></svg>
        <div class="empty-title">No services yet</div>
        <div>Add a Termux command or a proot-distro command to run at boot and keep supervised.</div>
        <button type="button" class="btn filled" data-action="add-service">Add service</button>
      </div></div>`;
      return;
    }
    els.servicesContent.innerHTML = services.map(serviceCardHtml).join('');
  }

  // ---------- distros tab ----------

  function installButtonHtml(target, label, cls) {
    const st = state.status;
    const inst = (st && st.install) || {};
    const termuxOk = !!(st && st.termux && st.termux.installed);
    const running = !!inst.running;
    const same = running && inst.target === target;
    const disabled = !termuxOk || running;
    const buttonClass = cls || 'tonal';
    const text = same
      ? `<span class="spinner"></span> Installing ${esc(target)}…`
      : esc(label);
    return `<button type="button" class="btn ${buttonClass} small" data-action="install-dep" data-target="${esc(
      target
    )}" ${disabled ? 'disabled' : ''}>${text}</button>`;
  }

  function jobMiniHtml(job) {
    const cls = job.enabled ? serviceChipClass(job.status) : 'stopped';
    const label = serviceLabel(job);
    return `<div class="mini-service">
      <span class="status-dot ${cls}"></span>
      <div class="mini-service-name">
        <div>${esc(job.name)}</div>
        <div class="mini-service-meta">${esc(label)}${job.status === 'running' && job.pid ? ` · PID ${job.pid}` : ''}</div>
      </div>
      <button type="button" class="btn text small" data-action="view-service-logs" data-id="${esc(job.id)}">Logs</button>
    </div>`;
  }

  function renderDistros() {
    if (!els.distrosContent) return;
    const st = state.status;
    if (!st) {
      els.distrosContent.innerHTML = loadingHtml('Connecting to supervisor…');
      return;
    }

    const deps = st.dependencies || {};
    const termux = st.termux || {};
    const services = st.services || [];
    const byDistro = new Map();
    for (const service of services) {
      if (!service.distro) continue;
      if (!byDistro.has(service.distro)) byDistro.set(service.distro, []);
      byDistro.get(service.distro).push(service);
    }
    const detected = (st.distros || []).map((d) => d.alias).filter(Boolean);
    const detectedSet = new Set(detected);
    const aliases = Array.from(new Set([...detected, ...byDistro.keys()])).sort((a, b) =>
      a.localeCompare(b)
    );
    const parts = [];

    if (!termux.installed) {
      parts.push(`<div class="card"><div class="empty-state">
        <div class="empty-title">Termux was not detected</div>
        <div>proot-distro and installed distros can be shown once Termux's data directory is available.</div>
      </div></div>`);
    } else if (!deps.prootDistroInstalled) {
      parts.push(`<div class="card">
        <div class="card-header">
          <div>
            <h2 class="card-title">proot-distro is not installed</h2>
            <div class="card-subtitle">Install the proot-distro package in Termux to launch commands inside installed rootfs environments.</div>
          </div>
          <span class="chip failed">Missing</span>
        </div>
        <div class="meta">The package is installed with pkg as the Termux user. Output is kept in the install log.</div>
        <div class="card-actions">
          ${installButtonHtml('proot-distro', 'Install proot-distro', 'tonal')}
          <button type="button" class="btn text small" data-action="view-install-log">Install log</button>
        </div>
      </div>`);
    } else {
      const count = detected.length;
      parts.push(`<div class="card">
        <div class="card-header">
          <div>
            <h2 class="card-title">proot-distro</h2>
            <div class="card-subtitle">Detected ${count} installed distro${count === 1 ? '' : 's'}. Commands run through <code class="inline-code">proot-distro login</code> as the Termux user so rootfs file ownership stays correct.</div>
          </div>
          <span class="chip running">Installed</span>
        </div>
      </div>`);
    }

    if (termux.installed && deps.prootDistroInstalled && aliases.length === 0) {
      parts.push(`<div class="card"><div class="empty-state">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 2 3 7v10l9 5 9-5V7l-9-5Zm0 2.3L18.6 8 12 11.7 5.4 8 12 4.3ZM5 9.8l6 3.4v6.5l-6-3.3V9.8Zm8 9.9v-6.5l6-3.4v6.6l-6 3.3Z"/></svg>
        <div class="empty-title">No installed distros found</div>
        <div>Install one from Termux, for example <code class="inline-code">proot-distro install ubuntu</code>. It will appear here automatically.</div>
      </div></div>`);
    }

    for (const alias of aliases) {
      const jobs = byDistro.get(alias) || [];
      const isDetected = detectedSet.has(alias);
      const enabledCount = jobs.filter((j) => j.enabled).length;
      const allEnabled = jobs.length > 0 && enabledCount === jobs.length;
      const mixed = jobs.length > 0 && enabledCount > 0 && !allEnabled;
      const chips = [
        `<span class="chip ${isDetected ? 'primary' : 'failed'}">${
          isDetected ? 'Rootfs installed' : 'Rootfs not found'
        }</span>`,
      ];
      if (jobs.length) {
        chips.push(`<span class="chip">${enabledCount}/${jobs.length} enabled</span>`);
      }

      let body = '';
      if (jobs.length) {
        body += `<div class="switch-row distro-switch-row">
          <div class="switch-text">
            <div class="switch-title">Run configured jobs on boot</div>
            <div class="switch-desc">${enabledCount} of ${jobs.length} service${
          jobs.length === 1 ? '' : 's'
        } enabled for ${esc(alias)}</div>
          </div>
          <input type="checkbox" class="switch distro-switch" data-alias="${esc(
            alias
          )}" data-indeterminate="${mixed ? '1' : '0'}" ${
          allEnabled ? 'checked' : ''
        } aria-label="Enable all services for ${esc(alias)}">
        </div>`;
        body += `<div class="mini-service-list">${jobs.map(jobMiniHtml).join('')}</div>`;
      } else {
        body +=
          '<div class="meta">No commands are configured for this distro yet.</div>';
      }

      parts.push(`<div class="card">
        <div class="card-header">
          <div>
            <h2 class="card-title">${esc(alias)}</h2>
            <div class="card-subtitle">${
              jobs.length
                ? `${jobs.length} configured command${jobs.length === 1 ? '' : 's'}`
                : 'proot-distro environment'
            }</div>
          </div>
          <div class="chips card-header-chips">${chips.join('')}</div>
        </div>
        ${body}
        <div class="card-actions">
          <button type="button" class="btn text small" data-action="add-distro-service" data-alias="${esc(
            alias
          )}">Add service</button>
        </div>
      </div>`);
    }

    els.distrosContent.innerHTML = parts.join('');
    els.distrosContent.querySelectorAll('.distro-switch').forEach((el) => {
      el.indeterminate = el.dataset.indeterminate === '1';
    });
  }

  // ---------- cron tab ----------

  function cronStatusDisplay(cron, installed) {
    if (!cron.enabled) {
      return { label: 'Disabled', cls: 'stopped' };
    }
    if (!installed) {
      return { label: 'cronie missing', cls: 'failed' };
    }
    switch (cron.status) {
      case 'running':
        return { label: 'Running', cls: 'running' };
      case 'external':
        return { label: 'External crond', cls: 'external' };
      case 'restarting':
        return { label: 'Restarting', cls: 'restarting' };
      case 'failed':
        return { label: 'Failed', cls: 'failed' };
      case 'missing':
        return { label: 'cronie missing', cls: 'failed' };
      case 'stopped':
        return { label: 'Stopped', cls: 'stopped' };
      case 'disabled':
        return { label: 'Waiting', cls: 'restarting' };
      default:
        return {
          label: cron.status ? cron.status[0].toUpperCase() + cron.status.slice(1) : 'Unknown',
          cls: 'stopped',
        };
    }
  }

  function renderCron() {
    if (!els.cronStatusArea) return;
    const st = state.status;
    if (!st) {
      els.cronStatusArea.innerHTML = loadingHtml('Connecting to supervisor…');
      updateCronEditorUi();
      return;
    }

    const cron = st.cron || {};
    const deps = st.dependencies || {};
    const installed = !!deps.cronieInstalled;
    const settings = st.settings || {};
    const externalPids = Array.isArray(cron.externalPids) ? cron.externalPids : [];
    const display = cronStatusDisplay(cron, installed);
    const chips = [
      `<span class="chip ${display.cls}"><span class="dot"></span>${esc(display.label)}</span>`,
    ];
    if (cron.enabled && cron.managed && cron.pid) {
      chips.push(`<span class="chip">PID ${cron.pid}</span>`);
    }
    if (cron.enabled && cron.status === 'external') {
      chips.push('<span class="chip external">Detected</span>');
    }

    let meta = '';
    if (!cron.enabled) {
      meta +=
        '<div class="meta">Enable the scheduler to start crond as the Termux user. Crontab entries can be edited below once cronie is installed.</div>';
    } else if (!installed) {
      meta +=
        '<div class="meta">cronie is required before crond can run. Install it below or enable automatic installation in Settings.</div>';
    } else if (cron.status === 'external') {
      meta += `<div class="meta">Detected an existing crond process (PID ${esc(
        externalPids.join(', ')
      )}). The module will not start a duplicate; your existing cron service keeps handling jobs.</div>`;
    } else if (cron.managed && cron.pid) {
      meta += `<div class="meta">Managed crond PID ${cron.pid}.</div>`;
    }
    if (cron.restarts > 0) {
      meta += `<div class="meta">Restarts: ${cron.restarts}</div>`;
    }
    if (cron.status === 'restarting' && cron.nextRestartAt) {
      meta += `<div class="meta">Next restart at ${esc(formatTime(cron.nextRestartAt))}</div>`;
    }
    if (cron.lastError && !(!installed && cron.enabled)) {
      meta += `<div class="meta error-text">${esc(cron.lastError)}</div>`;
    }

    const actions = [
      '<button type="button" class="btn text small" data-action="cron-logs">Crond log</button>',
    ];
    if (!installed) {
      actions.unshift(installButtonHtml('cronie', 'Install cronie', 'tonal'));
    }

    let html = `<div class="card">
      <div class="card-header">
        <div>
          <h2 class="card-title">Cron scheduler</h2>
          <div class="card-subtitle">Runs crond as the Termux user and keeps the scheduler alive while enabled.</div>
        </div>
        <div class="chips card-header-chips">${chips.join('')}</div>
      </div>
      <div class="switch-row">
        <div class="switch-text">
          <div class="switch-title">Enable cron scheduler</div>
          <div class="switch-desc">Existing external crond processes are detected and left untouched. Crontab edits reload automatically.</div>
        </div>
        <input type="checkbox" class="switch" id="cronEnabledSwitch" ${
          cron.enabled ? 'checked' : ''
        } aria-label="Enable cron scheduler">
      </div>
      ${meta}
      <div class="card-actions">${actions.join('')}</div>
    </div>`;

    if (!installed) {
      html += `<div class="card">
        <div class="card-header">
          <div>
            <h2 class="card-title">cronie is not installed</h2>
            <div class="card-subtitle">cronie provides crond and crontab in Termux. It is installed with pkg as the Termux user.</div>
          </div>
          <span class="chip failed">Missing</span>
        </div>
        <div class="meta">Auto-install cronie is ${
          settings.autoInstallCronie ? 'on' : 'off'
        }. ${
        settings.autoInstallCronie && cron.enabled
          ? 'It will be installed automatically while cron is enabled.'
          : 'You can install it now or enable automatic installation in Settings.'
      }</div>
        <div class="card-actions">
          ${installButtonHtml('cronie', 'Install cronie', 'tonal')}
          <button type="button" class="btn text small" data-action="view-install-log">Install log</button>
        </div>
      </div>`;
    }

    els.cronStatusArea.innerHTML = html;
    updateCronEditorUi();
  }

  function updateCronEditorUi() {
    if (!els.cronEditorCard) return;
    const st = state.status;
    const installed = !!(st && st.dependencies && st.dependencies.cronieInstalled);
    els.cronEditorCard.hidden = !installed;
    if (!installed) {
      els.cronText.disabled = true;
      els.cronSaveBtn.disabled = true;
      els.cronReloadBtn.disabled = true;
      els.cronDefaultEnvBtn.disabled = true;
      els.cronEditorHint.textContent = 'Install cronie to edit the crontab.';
      return;
    }

    const loaded = state.cron.loaded;
    els.cronText.disabled = !loaded;
    els.cronSaveBtn.disabled = !loaded;
    els.cronReloadBtn.disabled = false;
    els.cronDefaultEnvBtn.disabled = !loaded;

    let hint;
    if (state.cron.error) {
      hint = loaded
        ? `Reload failed: ${state.cron.error} Showing the last loaded crontab.`
        : `Could not load crontab: ${state.cron.error}`;
    } else if (!loaded) {
      hint = 'Loading crontab…';
    } else if (state.cron.dirty) {
      hint = 'Unsaved changes — save to update the Termux crontab.';
    } else if (!state.cron.exists) {
      hint = 'No crontab entries yet. Add a schedule below and save. Runs as the Termux user.';
    } else {
      hint = 'Runs as the Termux user. Saved changes reload automatically.';
    }
    els.cronEditorHint.textContent = hint;
  }

  // ---------- cron data / actions ----------

  function ensureCronLoaded(force, notify) {
    const st = state.status;
    if (!st || !st.dependencies || !st.dependencies.cronieInstalled) return false;
    if (!force && (state.cron.loaded || state.cron.attempted)) {
      return state.cron.loaded;
    }
    state.cron.attempted = true;
    const res = rpcCall('cron.get');
    if (res.ok && res.data && typeof res.data.content === 'string') {
      state.cron.loaded = true;
      state.cron.dirty = false;
      state.cron.error = '';
      state.cron.content = res.data.content;
      state.cron.exists = !!res.data.exists;
      if (els.cronText) els.cronText.value = res.data.content;
      updateCronPreview();
      renderCron();
      if (notify) {
        showSnackbar(
          res.data.exists ? 'Crontab loaded.' : 'No crontab entries yet.',
          false
        );
      }
      return true;
    }
    const msg = res.error || 'Could not load crontab.';
    state.cron.error = msg;
    if (notify || !state.cron.loaded) showSnackbar(msg, true);
    if (isConnectionError(msg)) {
      setConnectionError(msg, state.helperMissing || !bridgeAvailable());
    }
    renderCron();
    return false;
  }

  function onCronTabOpened() {
    const st = state.status;
    if (!st || !st.dependencies || !st.dependencies.cronieInstalled) {
      updateCronEditorUi();
      return;
    }
    if (!state.cron.dirty) {
      state.cron.attempted = false;
      ensureCronLoaded(true, false);
    } else {
      ensureCronLoaded(false, false);
    }
    updateCronEditorUi();
  }

  function cronDefaultEnvLines() {
    const termux = (state.status && state.status.termux) || {};
    const prefix = termux.prefix || '/data/data/com.termux/files/usr';
    const home = termux.home || '/data/data/com.termux/files/home';
    const shell = termux.shell || `${prefix}/bin/bash`;
    const lines = [
      `SHELL=${shell}`,
      `PATH=${prefix}/bin:${prefix}/bin/applets`,
      `HOME=${home}`,
      `PREFIX=${prefix}`,
      `TMPDIR=${prefix}/tmp`,
      `LD_LIBRARY_PATH=${prefix}/lib`,
    ];
    if (termux.preload) lines.push(`LD_PRELOAD=${termux.preload}`);
    return lines;
  }

  function updateCronPreview() {
    if (!els.cronPreview || !els.cronText) return;
    const text = els.cronText.value || '';
    const entries = [];
    let scheduled = 0;
    for (const rawLine of text.split(/\r?\n/)) {
      const line = rawLine.trim();
      if (!line || line.startsWith('#') || /^[A-Za-z_][A-Za-z0-9_]*\s*=/.test(line)) {
        continue;
      }
      let schedule = '';
      let command = '';
      let match = line.match(/^(@[A-Za-z]+)\s+(.+)$/);
      if (match) {
        schedule = match[1];
        command = match[2];
      } else {
        match = line.match(/^(\S+\s+\S+\s+\S+\s+\S+\s+\S+)\s+(.+)$/);
        if (match) {
          schedule = match[1].replace(/\s+/g, ' ');
          command = match[2];
        }
      }
      if (schedule) {
        scheduled += 1;
        if (entries.length < 60) entries.push({ schedule, command });
      }
    }

    const fragment = document.createDocumentFragment();
    if (!entries.length) {
      const note = document.createElement('div');
      note.className = 'preview-note';
      note.textContent = text.trim()
        ? 'No schedule lines detected yet.'
        : 'No cron entries yet.';
      fragment.appendChild(note);
    } else {
      for (const entry of entries) {
        const row = document.createElement('div');
        row.className = 'cron-line';
        const scheduleEl = document.createElement('span');
        scheduleEl.className = 'schedule';
        scheduleEl.textContent = entry.schedule;
        const commandEl = document.createElement('span');
        commandEl.className = 'cron-command';
        commandEl.textContent = entry.command;
        row.appendChild(scheduleEl);
        row.appendChild(commandEl);
        fragment.appendChild(row);
      }
      if (scheduled > entries.length) {
        const note = document.createElement('div');
        note.className = 'preview-note';
        note.textContent = `+${scheduled - entries.length} more schedule lines`;
        fragment.appendChild(note);
      }
    }
    els.cronPreview.textContent = '';
    els.cronPreview.appendChild(fragment);
  }

  function onCronInput() {
    state.cron.content = els.cronText.value;
    state.cron.dirty = true;
    updateCronEditorUi();
    updateCronPreview();
  }

  function saveCron() {
    if (!state.cron.loaded) return;
    const content = els.cronText.value;
    const res = rpcCall('cron.save', { content });
    if (!res.ok || !res.data) {
      const msg = res.error || 'Could not save crontab.';
      showSnackbar(msg, true);
      if (isConnectionError(msg)) {
        setConnectionError(msg, state.helperMissing || !bridgeAvailable());
      }
      return;
    }
    const data = res.data;
    state.cron.content =
      typeof data.content === 'string' ? data.content : content;
    state.cron.exists = !!data.exists;
    state.cron.dirty = false;
    state.cron.error = '';
    state.cron.loaded = true;
    state.cron.attempted = true;
    els.cronText.value = state.cron.content;
    updateCronEditorUi();
    updateCronPreview();
    showSnackbar(
      data.exists ? 'Crontab saved.' : 'Crontab saved (empty crontab removed).',
      false
    );
  }

  function reloadCron() {
    const st = state.status;
    if (!st || !st.dependencies || !st.dependencies.cronieInstalled) return;
    if (
      state.cron.dirty &&
      typeof window.confirm === 'function' &&
      !window.confirm('Discard unsaved crontab changes and reload from Termux?')
    ) {
      return;
    }
    state.cron.attempted = false;
    ensureCronLoaded(true, true);
  }

  function insertCronEnv() {
    if (!state.cron.loaded) return;
    const current = els.cronText.value;
    const existingKeys = new Set();
    for (const rawLine of current.split(/\r?\n/)) {
      const match = rawLine.match(/^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=/);
      if (match) existingKeys.add(match[1]);
    }
    const missing = cronDefaultEnvLines().filter((line) => {
      const key = line.slice(0, line.indexOf('='));
      return !existingKeys.has(key);
    });
    if (!missing.length) {
      showSnackbar('The default cron environment is already present.', false);
      return;
    }
    const block = missing.join('\n');
    const next =
      current.trim() === ''
        ? block + '\n'
        : block + '\n' + current.replace(/^\n+/, '');
    els.cronText.value = next;
    state.cron.content = next;
    state.cron.dirty = true;
    updateCronEditorUi();
    updateCronPreview();
    showSnackbar('Inserted default Termux environment.', false);
  }

  // ---------- settings tab ----------

  function depRowHtml(title, description, target, installed, path) {
    const chip = installed
      ? '<span class="chip running">Installed</span>'
      : '<span class="chip failed">Missing</span>';
    const button = installed
      ? ''
      : installButtonHtml(target, `Install ${target}`, 'tonal');
    return `<div class="dep-row">
      <div class="dep-info">
        <div class="switch-title">${esc(title)}</div>
        <div class="meta">${esc(description)}</div>
        ${path ? `<div class="meta mono">${esc(path)}</div>` : ''}
      </div>
      <div class="dep-actions">${chip}${button}</div>
    </div>`;
  }

  function renderSettings() {
    if (!els.settingsContent) return;
    const st = state.status;
    if (!st) {
      els.settingsContent.innerHTML = loadingHtml('Connecting to supervisor…');
      return;
    }
    const deps = st.dependencies || {};
    const settings = st.settings || {};
    const daemon = st.daemon || {};
    const termux = st.termux || {};

    const autoCard = `<div class="card">
      <div class="switch-row">
        <div class="switch-text">
          <div class="switch-title">Auto-install cronie</div>
          <div class="switch-desc">When Cron is enabled and cronie is missing, install it automatically with Termux pkg. Off by default.</div>
        </div>
        <input type="checkbox" class="switch setting-auto-cronie" ${
          settings.autoInstallCronie ? 'checked' : ''
        } aria-label="Auto-install cronie">
      </div>
    </div>`;

    const dependenciesCard = `<div class="card">
      <div class="card-header">
        <div>
          <h2 class="card-title">Termux dependencies</h2>
          <div class="card-subtitle">Installed on demand through pkg as the Termux user. Output is captured in the install log.</div>
        </div>
      </div>
      <div class="dep-list">
        ${depRowHtml(
          'cronie',
          'Provides crond and crontab for scheduled jobs.',
          'cronie',
          !!deps.cronieInstalled,
          deps.crondPath
        )}
        ${depRowHtml(
          'proot-distro',
          'Runs commands inside installed proot-distro environments.',
          'proot-distro',
          !!deps.prootDistroInstalled,
          deps.prootDistroPath
        )}
      </div>
    </div>`;

    const infoRows = [
      ['Helper version', `v${daemon.version || ''}`],
      ['Supervisor PID', daemon.pid ? String(daemon.pid) : '—'],
      ['Data directory', daemon.dataDir || '—'],
      ['Termux prefix', termux.prefix || '—'],
      [
        'Termux UID / GID',
        termux.installed ? `${termux.uid} / ${termux.gid}` : 'Not detected',
      ],
    ]
      .map(
        ([label, value]) =>
          `<dt>${esc(label)}</dt><dd>${esc(value)}</dd>`
      )
      .join('');

    const infoCard = `<div class="card">
      <div class="card-header">
        <div>
          <h2 class="card-title">Supervisor</h2>
          <div class="card-subtitle">Configuration, logs, service state, and PID records live outside the module folder in the data directory. They survive module updates and uninstalling preserves them.</div>
        </div>
      </div>
      <dl class="info-grid">${infoRows}</dl>
      <div class="card-actions">
        <button type="button" class="btn text small" data-action="view-daemon-log">View daemon log</button>
        <button type="button" class="btn text small" data-action="view-install-log">Install log</button>
      </div>
      <div class="meta">The module ships a self-contained static ARM64 helper binary. No Go runtime, compiler, or source files are needed on the device.</div>
    </div>`;

    els.settingsContent.innerHTML = autoCard + dependenciesCard + infoCard;
  }

  // ---------- logs tab ----------

  function renderLogTargets() {
    if (!els.logsTarget) return;
    const options = [
      { value: 'daemon', label: 'Supervisor (daemon)' },
      { value: 'crond', label: 'crond' },
      { value: 'install', label: 'Dependency install' },
    ];
    if (state.status) {
      for (const service of state.status.services || []) {
        options.push({ value: 'service:' + service.id, label: `Service: ${service.name}` });
      }
    }
    let target = state.logs.target || 'daemon';
    if (!options.some((option) => option.value === target)) {
      target = 'daemon';
      state.logs.target = target;
    }
    const html = options
      .map(
        (option) =>
          `<option value="${esc(option.value)}">${esc(option.label)}</option>`
      )
      .join('');
    if (html !== state.logs.optionsHtml) {
      state.logs.optionsHtml = html;
      els.logsTarget.innerHTML = html;
    }
    if (els.logsTarget.value !== target) {
      els.logsTarget.value = target;
    }
  }

  function loadLogs(opts = {}) {
    if (!state.status) return;
    const target = state.logs.target || 'daemon';
    const res = rpcCall('logs.get', { target, lines: LOG_LINES });
    if (!res.ok || !res.data) {
      const msg = res.error || 'Could not load log.';
      if (!opts.silent) showSnackbar(msg, true);
      if (isConnectionError(msg)) {
        setConnectionError(msg, state.helperMissing || !bridgeAvailable());
      }
      return;
    }

    const data = res.data;
    const content = typeof data.content === 'string' ? data.content : '';
    const exists = !!data.exists;
    const display = content || (exists ? '' : 'No log file yet.');
    const pre = els.logsContent;
    const sameTarget = state.logs.loadedTarget === target;
    const wasNearBottom =
      sameTarget && pre.scrollHeight - pre.scrollTop - pre.clientHeight < 48;

    if (state.logs.text !== display) {
      pre.textContent = display;
      state.logs.text = display;
    }
    state.logs.loadedTarget = target;
    state.logs.path = data.path || '';
    state.logs.exists = exists;
    els.logsMeta.textContent = `${state.logs.path || 'Log'}${
      exists ? '' : ' (not created yet)'
    } · updated ${formatTime(Date.now())}`;

    if (!sameTarget || wasNearBottom || pre.scrollTop === 0) {
      pre.scrollTop = pre.scrollHeight;
    }
  }

  function openLogs(target) {
    state.logs.target = target;
    state.logs.loadedTarget = '';
    setActiveTab('logs');
  }

  // ---------- dialogs ----------

  function showDialog(html) {
    state.dialog.lastFocus = document.activeElement;
    els.dialogRoot.innerHTML = html;
    document.body.classList.add('modal-open');
    state.dialog.open = true;
  }

  function closeDialog() {
    if (!state.dialog.open) return;
    state.dialog.open = false;
    els.dialogRoot.innerHTML = '';
    document.body.classList.remove('modal-open');
    const last = state.dialog.lastFocus;
    state.dialog.lastFocus = null;
    if (last && document.contains(last) && typeof last.focus === 'function') {
      try {
        last.focus();
      } catch (_) {
        // ignore focus restore failures
      }
    }
  }

  function showFormError(errEl, message) {
    if (!errEl) return;
    errEl.textContent = message;
    errEl.hidden = false;
    try {
      errEl.scrollIntoView({ block: 'nearest' });
    } catch (_) {
      // ignore
    }
  }

  function parseEnvText(text) {
    const env = {};
    const lines = String(text || '').split(/\r?\n/);
    for (let i = 0; i < lines.length; i += 1) {
      let line = lines[i].trim();
      if (!line || line.startsWith('#')) continue;
      if (line.startsWith('export ')) line = line.slice(7).trim();
      const eq = line.indexOf('=');
      if (eq <= 0) {
        return { error: `Environment line ${i + 1} must use KEY=value format.` };
      }
      const key = line.slice(0, eq).trim();
      const value = line.slice(eq + 1);
      if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) {
        return {
          error: `Invalid environment variable name "${key}" on line ${i + 1}.`,
        };
      }
      env[key] = value;
    }
    return { env };
  }

  function openServiceDialog(serviceId, presetDistro) {
    const st = state.status;
    if (!st) {
      showSnackbar('Supervisor is not connected yet.', true);
      return;
    }
    const sc = serviceId ? findService(serviceId) : null;
    if (serviceId && !sc) {
      showSnackbar('Service was not found.', true);
      return;
    }

    const deps = st.dependencies || {};
    const prootAvailable = !!deps.prootDistroInstalled;
    const currentDistro = sc && sc.distro ? sc.distro : presetDistro || '';
    const distroOptions = [];
    for (const d of st.distros || []) {
      if (d && d.alias && !distroOptions.includes(d.alias)) distroOptions.push(d.alias);
    }
    if (currentDistro && !distroOptions.includes(currentDistro)) {
      distroOptions.unshift(currentDistro);
    }

    const distroSelectOptions = [
      '<option value="">None — run directly in Termux</option>',
      ...distroOptions.map(
        (alias) =>
          `<option value="${esc(alias)}" ${
            alias === currentDistro ? 'selected' : ''
          }>${esc(alias)}</option>`
      ),
    ].join('');

    let distroHint;
    if (!prootAvailable) {
      distroHint = currentDistro
        ? 'proot-distro is not currently installed; this service cannot start until it is installed.'
        : 'proot-distro is not installed in Termux. Install it from the Distros tab to use installed distros.';
    } else if (!distroOptions.length) {
      distroHint =
        'No installed distros were detected. Install one from Termux, then reopen this dialog.';
    } else {
      distroHint = 'Optional. Runs through proot-distro login as the Termux user.';
    }

    const runAsValue = currentDistro
      ? 'termux'
      : sc && sc.runAs === 'root'
      ? 'root'
      : 'termux';
    const restartValue = sc && sc.restartPolicy ? sc.restartPolicy : 'always';
    const enabledValue = sc ? sc.enabled : true;
    const nameValue = sc ? sc.name : '';
    const commandValue = sc ? sc.command : '';
    const workDirValue = sc && sc.workDir ? sc.workDir : '';
    let envText = '';
    if (sc && sc.env && typeof sc.env === 'object') {
      envText = Object.keys(sc.env)
        .sort()
        .map((key) => `${key}=${sc.env[key]}`)
        .join('\n');
    }

    const title = sc ? 'Edit service' : 'Add service';
    const distroWarn = !prootAvailable && currentDistro ? ' error-text' : '';
    const html = `<div class="dialog-backdrop">
      <div class="dialog" role="dialog" aria-modal="true" aria-labelledby="serviceDialogTitle">
        <div class="dialog-header">
          <h2 class="dialog-title" id="serviceDialogTitle">${title}</h2>
          <button type="button" class="icon-button" data-close-dialog aria-label="Close">
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M18.3 5.71 12 12l6.3 6.29-1.41 1.42L10.59 13.41 4.3 19.7 2.89 18.29 9.17 12 2.89 5.71 4.3 4.3l6.29 6.29 6.3-6.29 1.41 1.41Z"/></svg>
          </button>
        </div>
        <form id="serviceForm" novalidate>
          <div class="dialog-body">
            <div class="form-error" id="serviceFormError" hidden></div>
            <div class="field">
              <label for="serviceName">Name</label>
              <input id="serviceName" type="text" maxlength="128" autocomplete="off" placeholder="e.g. My web server" value="${esc(
                nameValue
              )}">
            </div>
            <div class="field">
              <label for="serviceCommand" id="serviceCommandLabel">Command</label>
              <textarea id="serviceCommand" class="mono" spellcheck="false" autocapitalize="off" autocomplete="off" placeholder="python3 -m http.server 8080">${esc(
                commandValue
              )}</textarea>
              <div class="helper" id="serviceCommandHint">Executed with Termux's sh -c.</div>
            </div>
            <div class="two-col">
              <div class="field">
                <label for="serviceDistro">Run in proot-distro</label>
                <select id="serviceDistro">${distroSelectOptions}</select>
                <div class="helper${distroWarn}" id="serviceDistroHint">${esc(
      distroHint
    )}</div>
              </div>
              <div class="field">
                <label for="serviceRunAs">Run as</label>
                <select id="serviceRunAs">
                  <option value="termux" ${
                    runAsValue === 'termux' ? 'selected' : ''
                  }>Termux user (recommended)</option>
                  <option value="root" ${
                    runAsValue === 'root' ? 'selected' : ''
                  }>Root</option>
                </select>
                <div class="helper" id="serviceRunAsHint">Termux user keeps file ownership consistent.</div>
              </div>
            </div>
            <div class="two-col">
              <div class="field">
                <label for="serviceRestart">Restart policy</label>
                <select id="serviceRestart">
                  <option value="always" ${
                    restartValue === 'always' ? 'selected' : ''
                  }>Always restart</option>
                  <option value="on-failure" ${
                    restartValue === 'on-failure' ? 'selected' : ''
                  }>Restart on failure</option>
                  <option value="never" ${
                    restartValue === 'never' ? 'selected' : ''
                  }>Never restart</option>
                </select>
              </div>
              <div class="field">
                <label for="serviceWorkDir">Working directory</label>
                <input id="serviceWorkDir" type="text" autocomplete="off" placeholder="/data/data/com.termux/files/home" value="${esc(
                  workDirValue
                )}">
                <div class="helper">Optional. Absolute path, ~, or ~/subdir. Defaults to Termux home.</div>
              </div>
            </div>
            <div class="field">
              <label for="serviceEnv">Environment variables</label>
              <textarea id="serviceEnv" class="mono" spellcheck="false" autocapitalize="off" autocomplete="off" placeholder="KEY=value">${esc(
                envText
              )}</textarea>
              <div class="helper">One KEY=value per line. Lines starting with # are ignored. Added to the Termux environment.</div>
            </div>
            <div class="switch-row">
              <div class="switch-text">
                <div class="switch-title">Enabled</div>
                <div class="switch-desc">Start automatically on boot and keep supervised by the watchdog.</div>
              </div>
              <input type="checkbox" class="switch" id="serviceEnabled" ${
                enabledValue ? 'checked' : ''
              } aria-label="Enabled">
            </div>
          </div>
          <div class="dialog-actions">
            <button type="button" class="btn text" data-close-dialog>Cancel</button>
            <button type="submit" class="btn filled" id="serviceSubmitBtn">${
              sc ? 'Save changes' : 'Add service'
            }</button>
          </div>
        </form>
      </div>
    </div>`;

    showDialog(html);
    const form = document.getElementById('serviceForm');
    const distroSel = document.getElementById('serviceDistro');
    const runAsSel = document.getElementById('serviceRunAs');
    form.addEventListener('submit', (event) => {
      event.preventDefault();
      submitServiceForm(serviceId, form);
    });
    distroSel.addEventListener('change', syncServiceDialogMode);
    runAsSel.addEventListener('change', syncServiceDialogMode);
    syncServiceDialogMode();
    const nameInput = document.getElementById('serviceName');
    if (nameInput) nameInput.focus();
  }

  function syncServiceDialogMode() {
    const distroSel = document.getElementById('serviceDistro');
    const runAsSel = document.getElementById('serviceRunAs');
    const commandLabel = document.getElementById('serviceCommandLabel');
    const commandHint = document.getElementById('serviceCommandHint');
    const runAsHint = document.getElementById('serviceRunAsHint');
    if (!distroSel || !runAsSel) return;
    const alias = distroSel.value;
    const hasDistro = !!alias;
    const rootOption = runAsSel.querySelector('option[value="root"]');
    if (rootOption) rootOption.disabled = hasDistro;
    if (hasDistro) runAsSel.value = 'termux';
    runAsSel.disabled = hasDistro;
    if (commandLabel) {
      commandLabel.textContent = hasDistro ? `Command inside ${alias}` : 'Command';
    }
    if (commandHint) {
      commandHint.textContent = hasDistro
        ? `Runs via proot-distro login ${alias} -- /bin/sh -c, as the Termux user.`
        : "Executed with Termux's sh -c.";
    }
    if (runAsHint) {
      if (hasDistro) {
        runAsHint.textContent =
          'proot-distro commands must run as the Termux user to keep rootfs ownership correct.';
      } else if (runAsSel.value === 'root') {
        runAsHint.textContent =
          'Runs as root. Files created by this command will be owned by root.';
      } else {
        runAsHint.textContent = 'Termux user keeps file ownership consistent.';
      }
    }
  }

  function submitServiceForm(serviceId, form) {
    const errorEl = document.getElementById('serviceFormError');
    const nameEl = document.getElementById('serviceName');
    const commandEl = document.getElementById('serviceCommand');
    const distroEl = document.getElementById('serviceDistro');
    const runAsEl = document.getElementById('serviceRunAs');
    const restartEl = document.getElementById('serviceRestart');
    const workDirEl = document.getElementById('serviceWorkDir');
    const envEl = document.getElementById('serviceEnv');
    const enabledEl = document.getElementById('serviceEnabled');
    const submitBtn = document.getElementById('serviceSubmitBtn');

    const name = nameEl.value.trim();
    const command = commandEl.value.trim();
    if (!name) {
      showFormError(errorEl, 'Name is required.');
      nameEl.focus();
      return;
    }
    if (!command) {
      showFormError(errorEl, 'Command is required.');
      commandEl.focus();
      return;
    }
    const envResult = parseEnvText(envEl.value);
    if (envResult.error) {
      showFormError(errorEl, envResult.error);
      envEl.focus();
      return;
    }
    const distro = distroEl.value;
    const runAs = distro ? 'termux' : runAsEl.value;
    const payload = {
      id: serviceId || '',
      name,
      command,
      distro,
      runAs,
      enabled: enabledEl.checked,
      restartPolicy: restartEl.value,
      workDir: workDirEl.value.trim(),
      env: envResult.env,
    };

    if (submitBtn) submitBtn.disabled = true;
    const action = serviceId ? 'service.update' : 'service.add';
    const res = performAction(action, payload, { formErrorEl: errorEl });
    if (res.ok) {
      closeDialog();
      showSnackbar(serviceId ? 'Service updated.' : 'Service added.', false);
    } else if (submitBtn) {
      submitBtn.disabled = false;
    }
  }

  function openDeleteDialog(serviceId) {
    const sc = findService(serviceId);
    if (!sc) {
      showSnackbar('Service was not found.', true);
      return;
    }
    const html = `<div class="dialog-backdrop">
      <div class="dialog" role="dialog" aria-modal="true" aria-labelledby="deleteDialogTitle">
        <div class="dialog-header">
          <h2 class="dialog-title" id="deleteDialogTitle">Delete service?</h2>
          <button type="button" class="icon-button" data-close-dialog aria-label="Close">
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M18.3 5.71 12 12l6.3 6.29-1.41 1.42L10.59 13.41 4.3 19.7 2.89 18.29 9.17 12 2.89 5.71 4.3 4.3l6.29 6.29 6.3-6.29 1.41 1.41Z"/></svg>
          </button>
        </div>
        <div class="dialog-body">
          <div class="form-error" id="deleteFormError" hidden></div>
          <p class="dialog-text">Delete <strong>${esc(
            sc.name
          )}</strong>? Its process will be stopped and its log will be removed from the data directory.</p>
        </div>
        <div class="dialog-actions">
          <button type="button" class="btn text" data-close-dialog>Cancel</button>
          <button type="button" class="btn danger" id="deleteConfirmBtn">Delete</button>
        </div>
      </div>
    </div>`;
    showDialog(html);
    const confirmBtn = document.getElementById('deleteConfirmBtn');
    confirmBtn.addEventListener('click', () => {
      const errorEl = document.getElementById('deleteFormError');
      confirmBtn.disabled = true;
      const res = performAction(
        'service.delete',
        { id: serviceId },
        { formErrorEl: errorEl }
      );
      if (!res.ok) {
        confirmBtn.disabled = false;
        return;
      }
      if (state.logs.target === 'service:' + serviceId) {
        state.logs.target = 'daemon';
      }
      closeDialog();
      if (state.activeTab === 'logs') {
        loadLogs({ silent: true });
      }
      showSnackbar('Service deleted.', false);
    });
  }

  // ---------- action handlers ----------

  function installDependency(target) {
    if (target !== 'cronie' && target !== 'proot-distro') return;
    state.dismissedInstallError = '';
    state.lastInstallTarget = target;
    const res = performAction('deps.install', { target });
    if (res.ok) {
      const running = !!(
        state.status &&
        state.status.install &&
        state.status.install.running
      );
      showSnackbar(
        running ? `Installing ${target}…` : `${target} is already installed.`,
        false
      );
    }
  }

  function handleActionClick(el) {
    const action = el.dataset.action;
    switch (action) {
      case 'add-service':
        openServiceDialog(null, '');
        break;
      case 'edit-service':
        openServiceDialog(el.dataset.id, '');
        break;
      case 'delete-service':
        openDeleteDialog(el.dataset.id);
        break;
      case 'restart-service':
        performAction(
          'service.restart',
          { id: el.dataset.id },
          { successMessage: 'Service restarting.' }
        );
        break;
      case 'view-service-logs':
        openLogs('service:' + el.dataset.id);
        break;
      case 'add-distro-service':
        openServiceDialog(null, el.dataset.alias || '');
        break;
      case 'install-dep':
        installDependency(el.dataset.target);
        break;
      case 'view-install-log':
        openLogs('install');
        break;
      case 'dismiss-install-error':
        state.dismissedInstallError =
          (state.status && state.status.install && state.status.install.error) || '';
        renderBanners();
        break;
      case 'start-supervisor':
        startSupervisor({ silent: false, notifySuccess: true });
        break;
      case 'cron-logs':
        openLogs('crond');
        break;
      case 'view-daemon-log':
        openLogs('daemon');
        break;
      default:
        break;
    }
  }

  function handleServiceToggle(el) {
    const id = el.dataset.id;
    const enabled = !!el.checked;
    const res = performAction('service.setEnabled', { id, enabled });
    if (!res.ok) renderAll();
  }

  function handleDistroToggle(el) {
    const alias = el.dataset.alias;
    const enabled = !!el.checked;
    const res = performAction('distro.setEnabled', { alias, enabled });
    if (!res.ok) renderAll();
  }

  function handleCronToggle(el) {
    const res = performAction('cron.setEnabled', { enabled: !!el.checked });
    if (!res.ok) renderAll();
  }

  function handleAutoCronieToggle(el) {
    const res = performAction(
      'settings.update',
      { autoInstallCronie: !!el.checked },
      {
        successMessage: el.checked
          ? 'Automatic cronie installation enabled.'
          : 'Automatic cronie installation disabled.',
      }
    );
    if (!res.ok) renderAll();
  }

  function handleLogsTargetChange(el) {
    state.logs.target = el.value;
    state.logs.loadedTarget = '';
    loadLogs({ silent: false });
  }

  // ---------- tabs / render / events ----------

  function setActiveTab(tab) {
    const valid = ['services', 'distros', 'cron', 'logs', 'settings'];
    if (!valid.includes(tab)) tab = 'services';
    state.activeTab = tab;

    document.querySelectorAll('.tab').forEach((btn) => {
      const active = btn.dataset.tab === tab;
      btn.classList.toggle('active', active);
      btn.setAttribute('aria-selected', active ? 'true' : 'false');
    });
    document.querySelectorAll('.tab-panel').forEach((panel) => {
      panel.classList.toggle('active', panel.id === 'tab-' + tab);
    });
    if (els.fab) els.fab.hidden = tab !== 'services';
    updateFabAvailability();

    if (tab === 'logs') {
      renderLogTargets();
      if (state.status) loadLogs({ silent: false });
    } else if (tab === 'cron') {
      if (!state.connectionError) onCronTabOpened();
      else updateCronEditorUi();
    }
  }

  function manualRefresh() {
    if (state.starting) return;
    refreshStatus({ silent: false });
    if (!state.connectionError && state.activeTab === 'cron') {
      onCronTabOpened();
    }
  }

  function renderAll() {
    renderBanners();
    renderSubtitle();
    updateFabAvailability();
    renderServices();
    renderDistros();
    renderCron();
    renderSettings();
    renderLogTargets();
  }

  function handleDocumentClick(event) {
    const target = event.target;
    if (!target || typeof target.closest !== 'function') return;

    if (target.classList && target.classList.contains('dialog-backdrop')) {
      closeDialog();
      return;
    }
    const closeBtn = target.closest('[data-close-dialog]');
    if (closeBtn) {
      event.preventDefault();
      closeDialog();
      return;
    }
    const actionEl = target.closest('[data-action]');
    if (!actionEl || actionEl.disabled) return;
    event.preventDefault();
    handleActionClick(actionEl);
  }

  function handleDocumentChange(event) {
    const target = event.target;
    if (!target) return;
    if (target.classList && target.classList.contains('service-switch')) {
      handleServiceToggle(target);
      return;
    }
    if (target.classList && target.classList.contains('distro-switch')) {
      handleDistroToggle(target);
      return;
    }
    if (target.id === 'cronEnabledSwitch') {
      handleCronToggle(target);
      return;
    }
    if (target.classList && target.classList.contains('setting-auto-cronie')) {
      handleAutoCronieToggle(target);
      return;
    }
    if (target.id === 'logsTarget') {
      handleLogsTargetChange(target);
    }
  }

  function handleDocumentKeydown(event) {
    if (event.key === 'Escape' && state.dialog.open) {
      event.preventDefault();
      closeDialog();
    }
  }

  function cacheElements() {
    els.banners = document.getElementById('banners');
    els.subtitle = document.getElementById('subtitle');
    els.fab = document.getElementById('fab');
    els.servicesContent = document.getElementById('servicesContent');
    els.distrosContent = document.getElementById('distrosContent');
    els.cronStatusArea = document.getElementById('cronStatusArea');
    els.cronEditorCard = document.getElementById('cronEditorCard');
    els.cronText = document.getElementById('cronText');
    els.cronEditorHint = document.getElementById('cronEditorHint');
    els.cronSaveBtn = document.getElementById('cronSaveBtn');
    els.cronReloadBtn = document.getElementById('cronReloadBtn');
    els.cronDefaultEnvBtn = document.getElementById('cronDefaultEnvBtn');
    els.cronPreview = document.getElementById('cronPreview');
    els.logsMeta = document.getElementById('logsMeta');
    els.logsTarget = document.getElementById('logsTarget');
    els.logsContent = document.getElementById('logsContent');
    els.logsRefreshBtn = document.getElementById('logsRefreshBtn');
    els.settingsContent = document.getElementById('settingsContent');
    els.dialogRoot = document.getElementById('dialogRoot');
    els.snackbar = document.getElementById('snackbar');
    els.refreshButton = document.getElementById('refreshButton');
  }

  function bindEvents() {
    document.querySelectorAll('.tab').forEach((btn) => {
      btn.addEventListener('click', () => {
        const tab = btn.dataset.tab;
        if (!tab) return;
        if (tab === state.activeTab) {
          if (tab === 'cron' && !state.connectionError) onCronTabOpened();
          if (tab === 'logs' && state.status) loadLogs({ silent: false });
        } else {
          setActiveTab(tab);
        }
      });
    });

    if (els.refreshButton) els.refreshButton.addEventListener('click', manualRefresh);
    if (els.fab) els.fab.addEventListener('click', () => openServiceDialog(null, ''));
    if (els.logsRefreshBtn) {
      els.logsRefreshBtn.addEventListener('click', () => loadLogs({ silent: false }));
    }
    if (els.cronText) els.cronText.addEventListener('input', onCronInput);
    if (els.cronSaveBtn) els.cronSaveBtn.addEventListener('click', saveCron);
    if (els.cronReloadBtn) els.cronReloadBtn.addEventListener('click', reloadCron);
    if (els.cronDefaultEnvBtn) {
      els.cronDefaultEnvBtn.addEventListener('click', insertCronEnv);
    }

    document.addEventListener('click', handleDocumentClick);
    document.addEventListener('change', handleDocumentChange);
    document.addEventListener('keydown', handleDocumentKeydown);

    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && !state.connectionFatal) {
        refreshStatus({ silent: true });
      }
    });

    window.addEventListener('beforeunload', (event) => {
      if (state.cron.dirty) {
        event.preventDefault();
        event.returnValue = '';
      }
    });
  }

  function init() {
    cacheElements();
    bindEvents();
    renderAll();
    setActiveTab('services');

    startSupervisor({ silent: true, notifySuccess: false });

    window.setInterval(() => {
      if (document.hidden || state.connectionFatal) return;
      refreshStatus({ silent: true });
    }, POLL_MS);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
