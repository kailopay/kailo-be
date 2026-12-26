#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
STATE_DIR="${VERIFY_STATE_DIR:-}"
if [[ -z "$STATE_DIR" && -f /tmp/kailo-be-verify-current ]]; then
  STATE_DIR="$(cat /tmp/kailo-be-verify-current)"
fi
ARTIFACT_DIR="${VERIFY_ARTIFACT_DIR:-}"
if [[ -z "$ARTIFACT_DIR" && -n "$STATE_DIR" && -f "$STATE_DIR/artifact_dir" ]]; then
  ARTIFACT_DIR="$(cat "$STATE_DIR/artifact_dir")"
fi
ARTIFACT_DIR="${ARTIFACT_DIR:-/tmp/kailo-verify-artifacts/manual}"
mkdir -p "$ARTIFACT_DIR/be"

"$ROOT/.cursor/skills/verify-kailo-be/scripts/doctor.sh"

cd "$ROOT/e2e"
if [[ ! -d node_modules ]]; then
  pnpm install
fi
pnpm exec playwright install chromium >/dev/null
API_BASE_URL="${API_BASE_URL:-http://localhost:8080}" \
DATABASE_DSN="${DATABASE_DSN:-postgres://postgres:postgres@localhost:5432/kailopay_e2e?sslmode=disable&TimeZone=UTC}" \
  pnpm test:e2e | tee "$ARTIFACT_DIR/be/playwright.txt"
cp -R playwright-report "$ARTIFACT_DIR/be/playwright-report" 2>/dev/null || true
cp -R test-results "$ARTIFACT_DIR/be/test-results" 2>/dev/null || true
echo "BE evidence: $ARTIFACT_DIR/be"
