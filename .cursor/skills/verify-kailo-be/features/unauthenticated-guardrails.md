# Unauthenticated guardrails

Guardrails keep unsigned callers from creating orders or writing payment-callback side effects.

## Sub-features

- `onramp-unauth` rejects unauthenticated on-ramp creation and writes no order row.
- `callback-bad-token` rejects a malformed Xendit callback with the wrong token and writes no gateway event.

## How to get to it (user POV)

- `POST /v1/onramps` without a session cookie or API key.
- `POST /callbacks/payments/xendit` with an invalid `x-callback-token`.

## Driving it with Playwright

Preconditions:

- The API is healthy at `http://127.0.0.1:8080`.
- `DATABASE_DSN` points at `kailopay_e2e`.
- `.cursor/skills/verify-kailo-be/scripts/doctor.sh` reports ready.

- **Unauthenticated on-ramp.** Post an on-ramp without credentials. Run `cd e2e && pnpm exec playwright test tests/api.spec.ts -g "unauthenticated onramp"`. Status `401`. The `orders` count is unchanged.
- **Bad callback token.** Post a callback with the wrong token. Run `cd e2e && pnpm exec playwright test tests/api.spec.ts -g "malformed Xendit callback"`. Status `401`. The `gateway_events` count is unchanged.
- **Proof.** Keep the Playwright output and the before/after row counts from the spec.

## Gotchas

- A 401 without the database assertion is incomplete. The spec checks that no row was written.
- Browser cookie mutations also need an allowed `Origin`. These specs use unauthenticated requests, so they fail closed before that check.
