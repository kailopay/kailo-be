# Portfolio Test Matrix

Every hardening ticket maps to at least one executable check. Commands assume a
disposable PostgreSQL at `TEST_DATABASE_DSN`.

| Ticket | Claim | Test / command |
| --- | --- | --- |
| 01 | Versioned migrations are schema authority; KXLM columns exist | `go test ./internal/repository/ -run TestMigratedSchema -count=1` |
| 02 | Reviewer can boot API + DB and prove guardrails | `cd e2e && pnpm test:e2e` with `API_BASE_URL` and `DATABASE_DSN` |
| 03 | Pricing/off-ramp retries are safe | `go test ./internal/usecase/ -run 'TestQuote|TestOfframp|TestDeposit'` |
| 04 | Settlement fencing, reservation release, worker retry | `go test ./internal/repository/ -run 'TestSettlement|TestReservation'` |
| 05 | Deposit pipeline records mismatch/dust and reconciles | `go test ./internal/usecase/ ./internal/repository/ -run 'TestDeposit|TestOfframpReconciliation'` |
| 06 | Webhook SSRF, signing, retry/backoff | `go test ./internal/usecase/ -run TestWebhook` |
| 07 | SEP-10 threshold, muxed/memo, client_domain, token typing | `go test ./internal/usecase/ ./internal/adapter/stellar/ ./internal/handler/http/ -run TestSEP10` and `go test ./internal/repository/ -run TestSEP10` |
| 08 | Purpose-scoped keys, rotation, password bounds | `go test ./internal/usecase/ ./internal/platform/ -run 'TestAuth|TestEmail|TestWebhook'` |
| 09 | Interactive token/CSRF/quote atomicity | `go test ./internal/usecase/ ./internal/handler/http/ -run TestSEP24Interactive` and `go test ./internal/repository/ -run 'TestSEP24|TestSEP38QuoteIsConsumed'` |
| 10 | SEP-24 info/status/projection contract | `go test ./internal/handler/http/ -run TestSEP24` and `cd e2e && pnpm test:e2e` |
| 11 | SEP-38 context/method/expiry and federation | `go test ./internal/usecase/ ./internal/handler/http/ -run 'TestSEP38|TestFederation'` |
| 12 | Callbacks, idempotency replay, late payments | `go test ./internal/usecase/ ./internal/adapter/xendit/ -run 'TestCheckoutReconciliation|TestVerifyCallback|TestGetPaymentState'` |
| 13 | Fees, source serialization, signer/account validation | `go test ./internal/adapter/stellar/ -run 'TestBuildUsesCapped|TestNewRejects'` and `go test ./internal/usecase/ -run 'TestSourceLock|TestBusySource'` |
| 14 | SDK KXLM decoding and OpenAPI drift | `cd kailo-sdk && pnpm test` and `KAILOPAY_BACKEND_OPENAPI=../kailo-be/openapi/openapi.yaml pnpm openapi:check` |
| 15 | Production transport/config/abuse controls | `go test ./internal/platform/ ./internal/handler/middleware/ -run 'TestProduction|TestLoadRejectsUnsafe|TestRequireFetchMetadata|TestRateLimit|TestSecurityHeaders'` |
| 16 | Evidence pack is runnable and honest | `cd kailo-be && ./scripts/demo.sh` against a booted API |

## Automatic redemption (2026-12)

| Ticket | Claim | Test / command |
| --- | --- | --- |
| AR-01 | Native delivery is one atomic issue/clawback/pay transaction; KXLM mode remains green | `go test ./internal/adapter/stellar/ -run 'TestBuildNativeRedemption|TestBuildCreatesSignedNative'` and `go test ./internal/usecase/ -run 'TestCreateNative'` |
| AR-02 | Reserve ledger, concurrency, failure release, and invariant | `TEST_DATABASE_DSN=... go test ./internal/repository/ -run 'TestNative|TestConcurrentNative|TestReserveReconciliation|TestKXLMObligation'` |
| AR-03 | SEP-24/SEP-38 advertise the configured delivery asset | `go test ./internal/handler/http/ -run 'TestSEP24InfoAdvertisesNative|TestSEP24NativeProjection'` and `cd e2e && pnpm test:e2e` |
| AR-04 | Bootstrap, floor, and native-mode protocol contract | `go run ./cmd/bootstrap` on Stellar testnet, then `cd e2e && pnpm test:e2e` |
| AR-05 | Production config and signer-separation guardrails | `go test ./internal/platform/ -run 'TestWeek1Config|TestProduction'` |

Overall gates:

```sh
cd kailo-be && gofmt -l . && go vet ./... && go build ./... && go test ./... -count=1
cd kailo-sdk && pnpm build && pnpm test
```

Sandbox boundary: every money-moving check uses Stellar testnet and Xendit
sandbox credentials. No check moves real value.
