#!/usr/bin/env bash
set -euo pipefail

API_PORT="${API_PORT:-8080}"
DSN="${DATABASE_DSN:-postgres://postgres:postgres@localhost:5432/kailopay_e2e?sslmode=disable&TimeZone=UTC}"
STATE_DIR="${VERIFY_STATE_DIR:-}"
if [[ -z "$STATE_DIR" && -f /tmp/kailo-be-verify-current ]]; then
  STATE_DIR="$(cat /tmp/kailo-be-verify-current)"
fi

fail() {
  echo "doctor: $*" >&2
  exit 1
}

[[ -n "$STATE_DIR" && -d "$STATE_DIR" ]] || fail "no verification state directory; run launch.sh first"
[[ -f "$STATE_DIR/api.pid" ]] || fail "missing api.pid"
kill -0 "$(cat "$STATE_DIR/api.pid")" 2>/dev/null || fail "API pid is not running"
[[ -f "$STATE_DIR/worker.pid" ]] || fail "missing worker.pid"
kill -0 "$(cat "$STATE_DIR/worker.pid")" 2>/dev/null || fail "worker pid is not running"

health="$(curl -sf "http://127.0.0.1:${API_PORT}/health")" || fail "GET /health failed"
ready="$(curl -sf "http://127.0.0.1:${API_PORT}/readyz")" || fail "GET /readyz failed"
[[ "$health" == *'"status":"ok"'* ]] || fail "unexpected /health body: $health"
[[ "$ready" == *'"status":"ready"'* ]] || fail "unexpected /readyz body: $ready"

python3 - "$DSN" <<'PY'
import sys
from urllib.parse import urlparse
name = urlparse(sys.argv[1]).path.lstrip("/")
if "e2e" not in name and "test" not in name:
    raise SystemExit(f"database name {name!r} is not a disposable e2e/test database")
PY

echo "doctor: API http://127.0.0.1:${API_PORT} ready"
echo "doctor: state $STATE_DIR"
echo "doctor: database $(python3 - "$DSN" <<'PY'
from urllib.parse import urlparse
import sys
print(urlparse(sys.argv[1]).path.lstrip("/"))
PY
)"
