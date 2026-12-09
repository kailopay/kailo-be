# ADR-003: Payout Gateway

- Status: Accepted
- Date: 2026-12-08

## Context
Off-ramp withdrawals need a clear boundary between sandbox simulation and real payout rails.

## Decision
- Define a `PayoutGateway` port for withdrawal execution.
- Sandbox simulation adapter is allowed only in local/test/sandbox environments.
- Production must use a real adapter; simulated payout is forbidden.
- Persist payout evidence/reference IDs and reconcile provider outcomes.

## Consequences
- Clear safety boundary for portfolio demo vs production.
- Real provider integration remains explicit follow-up work.
