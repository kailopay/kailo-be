# ADR Index

| ADR | Status | Summary |
|---|---|---|
| [ADR-001 Verification strategy](ADR-001-verification-strategy.md) | Accepted | Use versioned SQL migrations + real Postgres integration tests + Playwright API suite against a disposable DB. |
| [ADR-002 Reconciliation model](ADR-002-reconciliation-model.md) | Accepted | Treat external money/chain effects as reconcileable facts; record stray deposits and reconcile callbacks/idempotency instead of dropping. |
| [ADR-003 Payout gateway](ADR-003-payout-gateway.md) | Accepted | Model payouts behind a `PayoutGateway` port; sandbox simulation allowed only in non-production, real adapter required for production. |
