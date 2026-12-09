# ADR-001: Verification Strategy

- Status: Accepted
- Date: 2026-12-08

## Context
KailoPay handles money-movement state transitions. Bugs were hidden when tests bypassed migrations, real DB constraints, or real Horizon/provider shapes.

## Decision
- Versioned SQL migrations are the schema authority; do not use GORM AutoMigrate as verification path.
- Run repository/integration tests against disposable PostgreSQL with migrations applied.
- Use a Playwright request-only API suite that asserts API responses and DB state (orders/settlements/reservations/outbox/idempotency/reconciliation).
- Keep provider/Horizon fixtures for error classification.

## Consequences
- Higher confidence in constraints/locking/jsonb/idempotency behavior.
- Requires local/CI Postgres; tests must refuse non-disposable DB names.
