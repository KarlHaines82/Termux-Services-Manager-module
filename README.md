# Termux Services Manager

[![Build KernelSU/Apatch/Magisk Module](https://github.com/KarlHaines82/Termux-Services-Manager-module/actions/workflows/build.yml/badge.svg)](https://github.com/KarlHaines82/Termux-Services-Manager-module/actions/workflows/build.yml)

A KernelSU, APatch, and Magisk module with a Material 3 WebUI for running and
supervising Termux services on boot.

The module ships a small static ARM64 Go helper binary (`bin/tsm`). No Go
runtime, source tree, or compiler is needed on the device.

## Features

- **Services** — run any Termux command or executable as a supervised service.
  Services can run as the Termux user (default) or as root, with optional
  working directory and environment variables. The supervisor restarts failed
  or exited services with backoff (1s, 2s, 4s, 8s, 16s, then 32s) according to
  the chosen restart policy.
- **Proot-distro** — detects installed `proot-distro` rootfs environments (both
  `installed-rootfs` and `containers` layouts) and lets you attach services to
  them. Proot commands run through
  `proot-distro login <distro> -- /bin/sh -c <command>` as the Termux user so
  rootfs ownership stays correct.
- **Cron** — optional `crond` supervision with a crontab editor, preview, and
  default Termux environment insertion. An existing external `crond` is
  detected and left untouched. `cronie` is installed on demand with `pkg` as
  the Termux user; automatic installation is off by default and only runs when
  enabled in Settings **and** Cron is enabled.
- **Logs** — tail per-service logs, crond logs, dependency install logs, and
  the supervisor log from the WebUI. Logs rotate at 2 MiB.
- **Watchdog** — `service.sh` waits for boot completion and keeps the
  supervisor daemon alive. The daemon rechecks Termux availability and starts
  configured services on boot.
- **Persistent state** — configuration, logs, and runtime records live outside
  the module in `/data/adb/termux-services/`. Module updates and uninstalling
  preserve configuration and logs. Uninstalling stops only processes started
  and recorded by the module.
- **Material WebUI** — uses the module manager's internal theme colors and
  window insets (with local fallbacks), with no third-party frontend libraries
  or remote fonts.

## Requirements

- Android with KernelSU, APatch, or Magisk and a working WebUI module manager.
- Termux installed at the standard `/data/data/com.termux/files/usr` location.
- ARM64 device (`linux/arm64` helper binary).
- For Cron: `cronie` in Termux (installable from the Cron/Settings tab).
- For Proot-distro services: `proot-distro` and at least one installed distro.

## Installation

1. Download the latest module zip from the
   [releases page](https://github.com/KarlHaines82/Termux-Services-Manager-module/releases/latest).
2. Install the zip in KernelSU, APatch, or Magisk.
3. Reboot, or open the module's WebUI and start the supervisor when prompted.
4. Open the **Services** tab to add your first service.

## WebUI overview

- **Services** — add, edit, enable/disable, restart, delete, and view logs for
  services. A service needs a name and command. Optional fields:
  - **Run in proot-distro** — execute the command inside an installed distro.
  - **Run as** — `Termux user` (recommended) or `Root` (not allowed for
    proot-distro services).
  - **Restart policy** — `always`, `on-failure`, or `never`.
  - **Working directory** — absolute path, `~`, or `~/subdir`.
  - **Environment variables** — one `KEY=value` per line.
- **Distros** — shows installed proot-distro environments, lets you enable or
  disable all configured services for a distro at once, inspect their status,
  and add new distro services. Also installs `proot-distro` on demand.
- **Cron** — enable/disable scheduler supervision, install `cronie`, edit and
  save the Termux crontab, reload it, and insert default Termux environment
  variables (`SHELL`, `PATH`, `HOME`, `PREFIX`, `TMPDIR`, `LD_LIBRARY_PATH`, and
  `LD_PRELOAD` when present).
- **Logs** — select daemon, crond, install, or per-service logs. The view
  refreshes automatically while open.
- **Settings** — toggle automatic `cronie` installation, check dependency
  status, install dependencies manually, and inspect supervisor information.

## Data and runtime layout

```text
/data/adb/termux-services/
├── config.json            # services, cron toggle, settings (0600)
├── logs/
│   ├── daemon.log         # supervisor log (+ .old after rotation)
│   ├── crond.log
│   ├── install.log
│   └── services/<id>.log  # per-service stdout/stderr (+ .old)
└── run/
    ├── control.sock       # root-only RPC socket (0600)
    ├── daemon.pid
    ├── daemon.lock
    ├── boot-watch.pid
    ├── crond.json
    └── services/<id>.json # PID/PGID/start-time records for cleanup
```

`TSM_DATA_DIR` can override the data directory for development and testing.

## How it works

- `module/service.sh` runs at boot, waits for `sys.boot_completed`, and starts
  a watchdog shell loop that keeps `tsm serve` running.
- `tsm serve` runs as root, owns the RPC socket, loads `config.json`, cleans
  stale PID records after verifying kernel process start times and process
  groups, starts enabled services, and reconciles cron every 5 seconds.
- Services are launched in their own session/process group. Termux-user
  services drop to Termux's UID, GID, and supplementary groups. Process groups
  are terminated on stop/restart/update/delete/shutdown so child processes do
  not linger.
- `tsm call <action> [base64-json]` is the WebUI/CLI entry point. It prints a
  single JSON envelope: `{"ok":true,"data":...}` or
  `{"ok":false,"error":"..."}` and exits 0 for application-level errors.
- `tsm start` starts the daemon in the background if it is not responding.
- `tsm status` prints the current status snapshot.
- `tsm cleanup` stops process groups recorded by a previous supervisor (and
  refuses to run while a supervisor is active).
- `module/uninstall.sh` stops the watchdog, requests daemon shutdown, verifies
  the daemon process, runs cleanup if needed, and removes runtime socket/PID
  files while preserving configuration and logs.

## Development and building

The backend lives in `backend/` and uses only the Go standard library. Build
requirements are Go 1.22+ and `zip`; no Nix installation is needed. Build from
the repository root:

```sh
./build.sh
```

The script cross-compiles a static `linux/arm64` binary (`CGO_ENABLED=0`),
stages it as `bin/tsm` inside the module, and writes the following to
`result/` (or the optional output directory argument, e.g. `./build.sh dist`):

- `termux-services-manager_<version>.zip` — flashable module zip
- `update.json` — module update metadata
- `CHANGELOG.md`

GitHub Actions runs the same script using `actions/setup-go`.

Manual backend build:

```sh
mkdir -p module/bin
cd backend
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o ../module/bin/tsm .
```

Local backend smoke test without root:

```sh
TSM_DATA_DIR=/data/data/com.termux/files/usr/tmp/tsm-test ./module/bin/tsm start
TSM_DATA_DIR=/data/data/com.termux/files/usr/tmp/tsm-test ./module/bin/tsm call status
TSM_DATA_DIR=/data/data/com.termux/files/usr/tmp/tsm-test ./module/bin/tsm call daemon.shutdown
```

## Module layout

```text
backend/                 Go supervisor, RPC, cron, dependency, and CLI code
module/
├── module.prop          Module metadata
├── banner.webp          Module banner
├── service.sh           Boot watchdog and daemon launcher
├── uninstall.sh         Clean shutdown and runtime cleanup
├── bin/tsm              Built static helper binary (created by build)
└── webroot/
    ├── index.html
    ├── styles.css
    └── app.js
build.sh                 Cross-compile and module packaging script
CHANGELOG.md
```

## License

See [LICENSE](LICENSE).
