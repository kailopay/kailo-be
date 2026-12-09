#!/usr/bin/env bash
# Read-only sandbox demo. Requires a booted API; no credentials or money move.
set -euo pipefail

BASE="${API_BASE_URL:-http://localhost:8080}"
ACCOUNT="GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF"

step() { printf '\n== %s ==\n' "$1"; }
expect() { printf 'expected: %s\n' "$1"; }

step "Health"
status=$(curl -s -o /tmp/kailopay-demo-health.json -w '%{http_code}' "$BASE/health")
echo "HTTP $status"; cat /tmp/kailopay-demo-health.json; echo
expect "HTTP 200 and status=ok"

step "SEP-24 info (KXLM units, standard fees)"
curl -s "$BASE/sep24/info"; echo
expect "deposit.KXLM min/max in asset units and fee_fixed/fee_percent"

step "Federation demo name"
curl -s "$BASE/federation?q=alice*kailopay"; echo
expect "stellar_address plus a memo of at most 28 bytes"

step "Unauthenticated order creation fails closed"
status=$(curl -s -o /tmp/kailopay-demo-order.json -w '%{http_code}' \
  -X POST "$BASE/v1/onramps" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: demo-unauth-1' \
  -d '{"fiat":{"currency":"IDR","amount_minor":"100000"},"stellar_destination":{"account":"'"$ACCOUNT"'"}}')
echo "HTTP $status"; cat /tmp/kailopay-demo-order.json; echo
expect "HTTP 401 with no order row created"

step "SEP-38 rejects an invalid context"
status=$(curl -s -o /tmp/kailopay-demo-sep38.json -w '%{http_code}' \
  "$BASE/sep38/price?sell_asset=iso4217%3AIDR&buy_asset=stellar%3Anative&sell_amount=100000&context=sep99")
echo "HTTP $status"; cat /tmp/kailopay-demo-sep38.json; echo
expect "HTTP 400 invalid request"

step "SEP-10 rejects a malformed client_domain"
status=$(curl -s -o /tmp/kailopay-demo-sep10.json -w '%{http_code}' \
  "$BASE/auth?account=$ACCOUNT&client_domain=localhost")
echo "HTTP $status"; cat /tmp/kailopay-demo-sep10.json; echo
expect "HTTP 400 and no signed challenge"

printf '\nDemo complete. All calls were read-only sandbox/testnet requests.\n'
