#!/system/bin/sh
# Stops the supervisor and everything it started. Configuration and logs in
# /data/adb/termux-services are intentionally preserved.

MODDIR=${0%/*}
[ "$MODDIR" = "$0" ] && MODDIR=.
DATA="${TSM_DATA_DIR:-/data/adb/termux-services}"
BIN="$MODDIR/bin/tsm"

if [ -f "$DATA/run/boot-watch.pid" ]; then
  wpid=$(cat "$DATA/run/boot-watch.pid" 2>/dev/null)
  if [ -n "$wpid" ] && kill -0 "$wpid" 2>/dev/null && grep -q 'boot-watch.pid' "/proc/$wpid/cmdline" 2>/dev/null; then
    kill "$wpid" 2>/dev/null
    i=0
    while kill -0 "$wpid" 2>/dev/null && [ "$i" -lt 5 ]; do
      sleep 1
      i=$((i + 1))
    done
    if kill -0 "$wpid" 2>/dev/null; then
      kill -9 "$wpid" 2>/dev/null
    fi
  fi
  rm -f "$DATA/run/boot-watch.pid"
fi

if [ -x "$BIN" ]; then
  TSM_DATA_DIR="$DATA" "$BIN" call daemon.shutdown >/dev/null 2>&1
fi

if [ -f "$DATA/run/daemon.pid" ]; then
  dpid=$(cat "$DATA/run/daemon.pid" 2>/dev/null)
  if [ -n "$dpid" ] && kill -0 "$dpid" 2>/dev/null; then
    exe=$(readlink "/proc/$dpid/exe" 2>/dev/null)
    case "$exe" in
      */bin/tsm*)
        i=0
        while kill -0 "$dpid" 2>/dev/null && [ "$i" -lt 5 ]; do
          sleep 1
          i=$((i + 1))
        done
        if kill -0 "$dpid" 2>/dev/null; then
          kill -9 "$dpid" 2>/dev/null
        fi
        ;;
    esac
  fi
fi

# If the supervisor was already dead when uninstalling, clean up any service
# process groups recorded by the previous run instead of leaving them behind.
if [ -x "$BIN" ]; then
  TSM_DATA_DIR="$DATA" "$BIN" cleanup >/dev/null 2>&1
fi

rm -f "$DATA/run/daemon.pid" "$DATA/run/daemon.lock" "$DATA/run/control.sock"
exit 0
