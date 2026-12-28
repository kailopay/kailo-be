# Deep Dives

Four design decisions carry most of the correctness risk in this codebase.

## 1. Settlement fencing and double issuance

The outbox is the only path from a confirmed payment to Stellar submission.
`OnrampRepository.ReserveAndCreate` locks treasury inventory and writes the
order, reservation, and idempotency record in one transaction; the settlement
worker then leases an outbox row with `FOR UPDATE SKIP LOCKED`, signs once, and
persists the transaction hash **before** submitting. If the HTTP call times out,
the hash is reconciled through Horizon; only a hash that never reached the
ledger is cleared and rebuilt. Permanent failures and settlement dead-letters
move the paid order to `stellar_failed` and keep the reservation held.
Expired unpaid reservations are swept in bounded batches.

Files: `internal/repository/onramp_repository.go`,
`internal/usecase/settlement_usecase.go`,
`internal/repository/settlement_repository.go`.
Tests: `settlement_race_integration_test.go`, `settlement_outbox_test.go`,
`TestUnknownSubmissionReconcilesHashBeforeRetry`,
`TestSourceLockSerializesBuildAndSubmit`.

## 2. SSRF and DNS rebinding

Webhook delivery and SEP-10 `client_domain` both fetch user-controlled hosts.
The webhook path resolves the host, rejects private/loopback/link-local
addresses, and pins the connection; the SEP-10 client-domain resolver does the
same for `https://<domain>/.well-known/stellar.toml`, adds HTTPS-only, no
redirects, a response cap, and a short cache. A resolver that returns a private
address is rejected before dialing.

Files: `internal/usecase/webhook_usecase.go`,
`internal/adapter/stellar/sep10_client_domain.go`.
Tests: `TestWebhookURLPolicyRejectsUnsafeHosts`,
`TestSEP10ClientDomainResolverRejectsPrivateAddresses`.

## 3. Deposit pipeline and reconciliation

Off-ramp creation persists deterministic deposit instructions (source account,
memo, expiry) in `asset_pending`. The scanner pages Horizon payments after a
stored cursor, matches memo, asset/issuer, and the exact quoted stroop amount,
and records `asset_received`. Clawback and payout use that verified deposit
amount. Mismatched assets, inexact amounts, and duplicate memos are recorded
for reconciliation instead of silently crediting an order. Expiry drains pending orders and lets the
retirement worker release or fail deterministically.

Files: `internal/usecase/offramp_usecase.go`,
`internal/repository/offramp_repository.go`,
`internal/usecase/offramp_worker_usecase.go`.
Tests: `offramp_integration_test.go`,
`TestDepositScanner*`, `TestOfframpReconciliation*`.

## 4. SEP-10 and SEP-24 correctness

SEP-10 verifies the wallet's on-chain signer set and medium threshold, excludes
the server signer from client weight, supports muxed accounts and memo IDs,
enforces shared-account memo consistency, and verifies an optional
`client_domain` signature from a pinned `stellar.toml` fetch. The JWT is typed
(`sep10+jwt`), uses a dedicated HKDF key with a `kid`, and rejects algorithm
confusion. SEP-24 keeps the browser hand-off separate from order creation: a
one-time hashed token becomes a scoped cookie, CSRF and origin checks protect
posts, the GET is side-effect free, and the firm quote is consumed in the same
transaction as order creation. Status and amount projections follow the
protocol, with internal order states projected through an explicit mapping.

Files: `internal/usecase/sep10_usecase.go`,
`internal/adapter/stellar/sep10_signer.go`,
`internal/usecase/sep24_interactive_usecase.go`,
`internal/handler/http/sep24_handler.go`.
Tests: `TestSEP10*`, `TestSEP24Interactive*`, `TestSEP24*` in usecase,
handler, adapter, and repository packages.
