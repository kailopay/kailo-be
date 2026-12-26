#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
RUN_ID="${VERIFY_RUN_ID:-$(date -u +%Y%m%dT%H%M%SZ)}"
STATE_DIR="${VERIFY_STATE_DIR:-/tmp/kailo-be-verify-${RUN_ID}}"
ARTIFACT_DIR="${VERIFY_ARTIFACT_DIR:-/tmp/kailo-verify-artifacts/${RUN_ID}}"
API_PORT="${API_PORT:-8080}"
DSN="${DATABASE_DSN:-postgres://postgres:postgres@localhost:5432/kailopay_e2e?sslmode=disable&TimeZone=UTC}"

mkdir -p "$STATE_DIR" "$ARTIFACT_DIR"
printf '%s\n' "$RUN_ID" > "$STATE_DIR/run_id"
printf '%s\n' "$ARTIFACT_DIR" > "$STATE_DIR/artifact_dir"
printf '%s\n' "$STATE_DIR" > /tmp/kailo-be-verify-current

port_busy() {
  python3 - "$1" <<'PY'
import socket, sys
port = int(sys.argv[1])
sock = socket.socket()
sock.settimeout(0.3)
busy = sock.connect_ex(("127.0.0.1", port)) == 0
sock.close()
sys.exit(0 if busy else 1)
PY
}

if port_busy "$API_PORT"; then
  if [[ -f "$STATE_DIR/api.pid" ]] && kill -0 "$(cat "$STATE_DIR/api.pid")" 2>/dev/null; then
    echo "API already launched by this verification run at http://127.0.0.1:${API_PORT}"
    exit 0
  fi
  echo "Port ${API_PORT} is already in use by a process this run did not start. Refusing to double-drive a shared API." >&2
  exit 1
fi

if ! command -v docker >/dev/null 2>&1; then
  echo "docker is required to start PostgreSQL" >&2
  exit 1
fi

cd "$ROOT"
docker compose up -d postgres
for _ in $(seq 1 40); do
  if docker compose exec -T postgres pg_isready -U postgres >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
docker compose exec -T postgres pg_isready -U postgres >/dev/null
docker compose exec -T postgres createdb -U postgres kailopay_e2e >/dev/null 2>&1 || true

mapfile -t KEYS < <(cd "$ROOT" && go run ./.cursor/skills/verify-kailo-be/scripts/keygen.go)
if [[ "${#KEYS[@]}" -lt 4 ]]; then
  echo "failed to generate Stellar verification keys" >&2
  exit 1
fi
read -r SEP10_ACCOUNT SEP10_SECRET <<<"${KEYS[0]}"
read -r TREASURY_ACCOUNT TREASURY_SECRET <<<"${KEYS[1]}"
read -r REDEMPTION_ACCOUNT REDEMPTION_SECRET <<<"${KEYS[2]}"
read -r DEPOSIT_ACCOUNT DEPOSIT_SECRET <<<"${KEYS[3]}"

AUTH_TX_KEY="$(openssl rand -base64 32)"
AUTH_EMAIL_KEY="$(openssl rand -base64 32)"
AUTH_SESSION_KEY="$(openssl rand -base64 32)"
PEPPER="$(openssl rand -hex 16)"
TOKEN_SECRET="$(openssl rand -hex 16)"
PERSONA_SECRET="$(openssl rand -hex 16)"
XENDIT_TOKEN="$(openssl rand -hex 16)"

cat > "$STATE_DIR/api.env" <<EOF
APP_ENV=local
APP_VERSION=verify
HTTP_ADDRESS=:${API_PORT}
HTTP_ALLOWED_ORIGINS=http://localhost:3000,http://127.0.0.1:3000
ANCHOR_BASE_URL=http://localhost:${API_PORT}
SEP10_SIGNING_SECRET=${SEP10_SECRET}
SEP10_TOKEN_SECRET=${TOKEN_SECRET}
DATABASE_DSN=${DSN}
MINIO_ENDPOINT=localhost:9000
MINIO_ACCESS_KEY=minioadmin
MINIO_SECRET_KEY=minioadmin
MINIO_BUCKET=kailopay-profile
MINIO_REGION=us-east-1
MINIO_USE_SSL=false
MINIO_SCHEME=http
LOG_LEVEL=info
LOG_FORMAT=text
AUTH_SUCCESS_REDIRECT_URL=http://localhost:3000/
AUTH_EMAIL_LINK_BASE_URL=http://localhost:3000/
AUTH_TRANSACTION_ENCRYPTION_KEY=${AUTH_TX_KEY}
AUTH_EMAIL_ENCRYPTION_KEY=${AUTH_EMAIL_KEY}
AUTH_SESSION_HMAC_KEY=${AUTH_SESSION_KEY}
AUTH_COOKIE_NAME=kailopay_session
AUTH_COOKIE_SECURE=false
EMAIL_PROVIDER=console
PERSONA_API_KEY=persona_sandbox_dummy
PERSONA_INQUIRY_TEMPLATE_ID=itmpl_verify_local
PERSONA_ENVIRONMENT_ID=env_verify_local
PERSONA_WEBHOOK_SECRET=${PERSONA_SECRET}
API_KEY_PEPPER=${PEPPER}
COINMARKETCAP_API_KEY=${COINMARKETCAP_API_KEY:-dummy}
ONRAMP_DELIVERY_ASSET=native_xlm
XENDIT_SECRET_KEY=xnd_development_verify
XENDIT_CALLBACK_TOKEN=${XENDIT_TOKEN}
STELLAR_TREASURY_ACCOUNT=${TREASURY_ACCOUNT}
STELLAR_TREASURY_SECRET=${TREASURY_SECRET}
STELLAR_REDEMPTION_ACCOUNT=${REDEMPTION_ACCOUNT}
STELLAR_REDEMPTION_SECRET=${REDEMPTION_SECRET}
OFFRAMP_DEPOSIT_ACCOUNT=${DEPOSIT_ACCOUNT}
OFFRAMP_DEPOSIT_SECRET=${DEPOSIT_SECRET}
OFFRAMP_PAYOUT_MODE=simulated
EOF

CONFIG_FILE="$STATE_DIR/api.env" DATABASE_DSN="$DSN" go run ./cmd/migrate
CONFIG_FILE="$STATE_DIR/api.env" go run ./cmd/seed >/dev/null

nohup env CONFIG_FILE="$STATE_DIR/api.env" go run ./cmd/api >"$STATE_DIR/api.log" 2>&1 &
echo $! > "$STATE_DIR/api.pid"
nohup env CONFIG_FILE="$STATE_DIR/api.env" go run ./cmd/worker >"$STATE_DIR/worker.log" 2>&1 &
echo $! > "$STATE_DIR/worker.pid"

for _ in $(seq 1 120); do
  if curl -sf "http://127.0.0.1:${API_PORT}/readyz" >/dev/null \
    && kill -0 "$(cat "$STATE_DIR/worker.pid")" 2>/dev/null \
    && [[ -s "$STATE_DIR/worker.log" ]]; then
    echo "API ready at http://127.0.0.1:${API_PORT}"
    echo "STATE_DIR=$STATE_DIR"
    echo "ARTIFACT_DIR=$ARTIFACT_DIR"
    echo "WORKER_LOG=$STATE_DIR/worker.log"
    exit 0
  fi
  sleep 1
done

echo "API did not become ready. Last log lines:" >&2
tail -40 "$STATE_DIR/api.log" >&2 || true
exit 1
