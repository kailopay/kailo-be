#!/usr/bin/env bash
# Optional Stellar TESTNET proof for automatic native-XLM redemption.
#
# Prerequisites:
#   1. A disposable PostgreSQL and the API/worker configuration are not needed.
#   2. The issuer flags, redemption account trustline, and reserve funding have
#      been provisioned with: go run ./cmd/bootstrap -fund-stroops <n>
#
# Required environment:
#   STELLAR_TREASURY_SECRET, STELLAR_TREASURY_ACCOUNT,
#   STELLAR_REDEMPTION_ACCOUNT
# Optional:
#   STELLAR_RESERVE_ACCOUNT (defaults to issuer),
#   STELLAR_RESERVE_SECRET (required when reserve differs)
#
# This script moves testnet XLM only. No real IDR or real money moves.
set -euo pipefail

cd "$(dirname "$0")/.."

STELLAR_TESTNET_E2E=1 go test ./internal/adapter/stellar/ \
  -run TestTestnetAutomaticRedemptionE2E -count=1 -v

echo "testnet automatic redemption proof complete: Stellar TESTNET only; no real IDR moved"
