#!/usr/bin/env bash
set -euo pipefail

STATE_DIR="${VERIFY_STATE_DIR:-}"
if [[ -z "$STATE_DIR" && -f /tmp/kailo-be-verify-current ]]; then
  STATE_DIR="$(cat /tmp/kailo-be-verify-current)"
fi

stop_tree() {
  local pid="$1"
  local child
  for child in $(pgrep -P "$pid" || true); do
    stop_tree "$child"
  done
  kill "$pid" 2>/dev/null || true
}

stop_pidfile() {
  local file="$1"
  if [[ -f "$file" ]]; then
    local pid
    pid="$(cat "$file")"
    if kill -0 "$pid" 2>/dev/null; then
      stop_tree "$pid"
      for _ in $(seq 1 20); do
        kill -0 "$pid" 2>/dev/null || break
        sleep 0.2
      done
      kill -9 "$pid" 2>/dev/null || true
    fi
    rm -f "$file"
  fi
}

if [[ -n "$STATE_DIR" && -d "$STATE_DIR" ]]; then
  stop_pidfile "$STATE_DIR/api.pid"
  stop_pidfile "$STATE_DIR/worker.pid"
fi

echo "cleanup: stopped verification API and worker"
if [[ -n "$STATE_DIR" && -f "$STATE_DIR/artifact_dir" ]]; then
  echo "cleanup: evidence remains at $(cat "$STATE_DIR/artifact_dir")"
fi
