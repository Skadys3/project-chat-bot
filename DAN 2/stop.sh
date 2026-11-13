#!/usr/bin/env bash
# Stops the server started by start.sh, waiting for graceful shutdown.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
BINARY="${EHO_BINARY:-$SCRIPT_DIR/eho-center}"
PIDFILE="${EHO_PIDFILE:-$SCRIPT_DIR/eho-center.pid}"

if [[ ! -f "$PIDFILE" ]]; then
    echo "not running: pid file $PIDFILE not found"
    exit 0
fi

pid="$(tr -d '[:space:]' < "$PIDFILE" 2>/dev/null || true)"
if [[ -z "$pid" ]] || ! kill -0 "$pid" 2>/dev/null; then
    rm -f "$PIDFILE"
    echo "not running: stale pid file removed"
    exit 0
fi

if [[ -r "/proc/$pid/cmdline" ]] && ! tr '\0' ' ' < "/proc/$pid/cmdline" | grep -Fq -- "$BINARY"; then
    echo "error: refusing to stop pid $pid: command does not match $BINARY" >&2
    exit 1
fi

kill -TERM "$pid"

for _ in $(seq 1 30); do
    if ! kill -0 "$pid" 2>/dev/null; then
        rm -f "$PIDFILE"
        echo "stopped pid $pid"
        exit 0
    fi
    sleep 1
done

echo "error: pid $pid is still running after 30 seconds" >&2
exit 1
