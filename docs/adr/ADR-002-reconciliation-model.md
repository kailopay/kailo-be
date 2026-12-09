# ADR-002: Reconciliation Model

- Status: Accepted
- Date: 2026-12-08

## Context
Payment callbacks, Horizon submissions, and deposit scans can be duplicated, late, out-of-order, or partially observed.

## Decision
- Persist idempotency/callback receipts and reconcile provider state before side effects.
- Treat unknown external outcomes as reconcileable, not success/failure guesses.
- Record stray/mismatched deposits in reconciliation records; keep orders pending when a valid deposit may still arrive.
- Use bounded retries and dead-letter/visibility for exhausted jobs.

## Consequences
- More state and operator visibility, fewer silent money-path drops.
- Requires reconciliation tables/queries and operational follow-up.
