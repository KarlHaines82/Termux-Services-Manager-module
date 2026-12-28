# Changelog

## v1.0.0

- Initial release of Termux Services Manager.
- Material 3 WebUI with Services, Distros, Cron, Logs, and Settings tabs.
- Go supervisor helper (`bin/tsm`) shipped as a static ARM64 binary with no
  on-device Go runtime requirement.
- Boot watchdog and daemon supervision with configurable service restart
  policies, process-group cleanup, PID start-time verification, and backoff.
- Termux-user and root service execution; proot-distro command support with
  automatic rootfs detection and Termux-user enforcement.
- Optional cronie/crond supervision, crontab editor/preview, default Termux
  environment insertion, external crond detection, and on-demand dependency
  installation via `pkg` (auto-install cronie optional and off by default).
- Persistent configuration and logs in `/data/adb/termux-services/` with log
  rotation; updates and uninstall preserve data while stopping only
  module-managed processes.
