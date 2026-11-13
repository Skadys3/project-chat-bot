#!/usr/bin/env bash
# Starts the compiled server binary from this directory.
# Build first: go build -trimpath -o eho-center .
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

BINARY="${EHO_BINARY:-$SCRIPT_DIR/eho-center}"
PIDFILE="${EHO_PIDFILE:-$SCRIPT_DIR/eho-center.pid}"

if [[ ! -e "$BINARY" ]]; then
    echo "error: binary not found: $BINARY" >&2
    echo "build it first: go build -trimpath -o eho-center ." >&2
    exit 1
fi
if [[ ! -x "$BINARY" ]]; then
    echo "error: binary is not executable: $BINARY" >&2
    exit 1
fi

if [[ -f "$PIDFILE" ]]; then
    pid="$(tr -d '[:space:]' < "$PIDFILE" 2>/dev/null || true)"
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
        echo "error: already running with pid $pid" >&2
        exit 1
    fi
    rm -f "$PIDFILE"
fi

"$BINARY" "$@" &
child=$!
printf '%s\n' "$child" > "$PIDFILE"

forward_term() {
    kill -TERM "$child" 2>/dev/null || true
}
trap forward_term INT TERM

status=0
while kill -0 "$child" 2>/dev/null; do
    wait "$child" || status=$?
done

rm -f "$PIDFILE"
trap - INT TERM
exit "$status"
