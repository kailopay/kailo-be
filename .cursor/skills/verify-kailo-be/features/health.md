# API health

Health lets an operator or client confirm the API process is alive, ready to serve traffic, and connected to PostgreSQL.

## Sub-features

- `health-live` reports process liveness.
- `health-ready` reports readiness after migrations and database ping.
- `health-db` confirms the e2e suite can query PostgreSQL.

## How to get to it (user POV)

- `GET /health` or `GET /healthz` on the API origin.
- `GET /readyz` on the API origin.
- Open the API origin in a client and inspect the JSON body.

## Driving it with Playwright

Preconditions:

- The API is healthy at `http://127.0.0.1:8080`.
- `DATABASE_DSN` points at `kailopay_e2e`.
- `.cursor/skills/verify-kailo-be/scripts/doctor.sh` reports ready.

- **Liveness.** Request health. Run `cd e2e && pnpm exec playwright test tests/smoke.spec.ts -g "reports healthy"`. Status `200` and body `{"status":"ok"}`.
- **Readiness.** Request readiness. Run `cd e2e && pnpm exec playwright test tests/smoke.spec.ts -g "reports ready"`. Status `200` and body `{"status":"ready"}`.
- **Database.** Query PostgreSQL from the suite. Run `cd e2e && pnpm exec playwright test tests/smoke.spec.ts -g "PostgreSQL is reachable"`. The query returns `1`.
- **Proof.** Keep the Playwright list output. The three smoke tests pass.

## Gotchas

- `/health` can pass while migrations are still missing. Readiness and the schema spec are the usable checks.
- The suite refuses a database whose name does not contain `e2e` or `test`.
- Compatibility aliases exist, but the smoke spec asserts `/health` and `/readyz`.
