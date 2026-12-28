#!/system/bin/sh
# Starts the Termux Services Manager supervisor after boot.

umask 077

MODDIR=${0%/*}
[ "$MODDIR" = "$0" ] && MODDIR=.
DATA="${TSM_DATA_DIR:-/data/adb/termux-services}"
BIN="$MODDIR/bin/tsm"
LOG="$DATA/logs/daemon.log"

mkdir -p "$DATA/logs" "$DATA/run" "$DATA/run/services" 2>/dev/null
chmod 700 "$DATA" "$DATA/logs" "$DATA/run" "$DATA/run/services" 2>/dev/null
chmod 755 "$BIN" 2>/dev/null

# Never start a second watchdog if one is already supervising this data dir.
if [ -f "$DATA/run/boot-watch.pid" ]; then
  old_wp=$(cat "$DATA/run/boot-watch.pid" 2>/dev/null)
  if [ -n "$old_wp" ] && kill -0 "$old_wp" 2>/dev/null && grep -q 'boot-watch.pid' "/proc/$old_wp/cmdline" 2>/dev/null; then
    exit 0
  fi
fi

# Wait for Android to finish booting. The daemon also re-checks Termux
# availability, so a missing Termux mount at boot is handled gracefully.
i=0
while [ "$(getprop sys.boot_completed 2>/dev/null)" != "1" ] && [ "$i" -lt 180 ]; do
  sleep 2
  i=$((i + 1))
done

# Supervise the supervisor. A separate sh process is used so $$ is the
# watchdog's own PID (not service.sh's PID), which uninstall.sh can target.
TSM_DATA_DIR="$DATA" TSM_BIN="$BIN" TSM_LOG="$LOG" /system/bin/sh -c '
  echo $$ > "$TSM_DATA_DIR/run/boot-watch.pid"
  while true; do
    alive=0
    if [ -f "$TSM_DATA_DIR/run/daemon.pid" ]; then
      dp=$(cat "$TSM_DATA_DIR/run/daemon.pid" 2>/dev/null)
      if [ -n "$dp" ] && kill -0 "$dp" 2>/dev/null; then
        exe=$(readlink "/proc/$dp/exe" 2>/dev/null)
        case "$exe" in
          */bin/tsm*) alive=1 ;;
        esac
      fi
    fi
    if [ "$alive" = "1" ]; then
      sleep 2
      continue
    fi
    if [ -f "$TSM_LOG" ]; then
      size=$(wc -c < "$TSM_LOG" 2>/dev/null)
      if [ -n "$size" ] && [ "$size" -gt 2097152 ] 2>/dev/null; then
        mv -f "$TSM_LOG" "$TSM_LOG.old" 2>/dev/null
      fi
    fi
    "$TSM_BIN" serve >> "$TSM_LOG" 2>&1
    sleep 2
  done
' >> "$LOG" 2>&1 &
