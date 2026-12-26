# KailoPay end-to-end API suite

Playwright suite that drives the public HTTP API, asserts the resulting state
directly in local PostgreSQL, and opens the Swagger docs in Chromium. API specs
use Playwright's `APIRequestContext` and `pg`. The docs spec uses a real
browser.

This is the reviewer-facing acceptance gate for the portfolio hardening plan.
See `.scratch/portfolio-hardening/spec.md` at the workspace root.

## What it proves

- The API is reachable and ready.
- Versioned SQL migrations created the real schema (not GORM `AutoMigrate`).
- Persisted state matches the API's claims: orders, Stellar transactions,
  treasury reservations, outbox rows, idempotency records, order events, and
  reconciliation rows.
- Asynchronous worker effects eventually land, via bounded polling instead of
  fixed sleeps.

## Prerequisites

- Go 1.25+
- Node.js 20+ and pnpm
- Docker with Compose

## Setup

From `kailo-be/`, create a disposable database and run the local stack against
it. Use the same `DATABASE_DSN` for migrations, the API, the worker, and this
suite:

```sh
docker compose up -d postgres minio
docker compose exec postgres createdb -U postgres kailopay_e2e

export DATABASE_DSN='postgres://postgres:postgres@localhost:5432/kailopay_e2e?sslmode=disable&TimeZone=UTC'
go run ./cmd/migrate
go run ./cmd/api      # separate terminal, same DATABASE_DSN
go run ./cmd/worker   # separate terminal, same DATABASE_DSN
```

If the API reads `.env` instead of the exported value, update its `DATABASE_DSN`
to the same disposable database. Never point this suite at your development
database.

Install the suite:

```sh
cd e2e
pnpm install
cp .env.example .env
```

Edit `e2e/.env` if your ports differ. Then run:

```sh
pnpm test:e2e
```

Install Chromium once before the docs spec:

```sh
pnpm exec playwright install chromium
```

## Environment

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `API_BASE_URL` | no | `http://localhost:8080` | API under test |
| `DATABASE_DSN` | yes | — | Disposable PostgreSQL used for assertions |
| `E2E_OPS_TOKEN` | no | — | Operator token used to assert reserve reconciliation when enabled |
| `SKIP_API_CHECK` | no | — | Set to `1` for DB-only schema runs |

Native automatic-redemption checks: configure the API with
`ONRAMP_DELIVERY_ASSET=native_xlm`, a funded reserve, and a provisioned
redemption account. The protocol spec derives the configured delivery asset from
`/sep24/info`, so the same suite also covers `kxlm` mode. `E2E_OPS_TOKEN` enables
the operator reconciliation assertion.

Safety guard: the database name must contain `e2e` or `test`. The suite refuses
to connect otherwise, and `resetOperationalData()` refuses to truncate.

## Writing a spec

The pattern is: act through the API, then prove the result in PostgreSQL.

```ts
import { expect, test } from '@playwright/test';
import { query, waitFor } from './helpers/db';

test('an on-ramp order is persisted with the requested asset', async ({ request }) => {
  const response = await request.post('/v1/onramps', { data: { /* ... */ } });
  expect(response.ok()).toBe(true);

  const orderID = (await response.json()).id;

  const order = await waitFor(async () => {
    const result = await query('SELECT status, asset_code FROM orders WHERE id = $1', [orderID]);
    return result.rows[0];
  }, { description: `order ${orderID} to exist` });

  expect(order.asset_code).toBe('KXLM');
});
```

Use `resetOperationalData()` in a `beforeAll` only for specs that need a clean
slate, and generate unique idempotency keys and memos per test. Keep specs
independent; workers is set to `1` because the suite shares one database by
default.

## CI

Run this as a dedicated job with a PostgreSQL service:

1. Start PostgreSQL and create `kailopay_e2e`.
2. Apply migrations with the migration command.
3. Start the API and worker.
4. `pnpm --dir e2e install`, `pnpm --dir e2e exec playwright install --with-deps chromium`, and `pnpm --dir e2e test:e2e`.

The job must fail on migration, contract, or assertion failures.

## Troubleshooting

- `Cannot reach PostgreSQL`: check `DATABASE_DSN`, and start `docker compose up -d postgres`.
- `Database is missing required tables`: run `go run ./cmd/migrate` with the same `DATABASE_DSN`.
- `Cannot reach the API`: start `go run ./cmd/api`, and check `API_BASE_URL`.
- `Refusing to run against database`: use a name containing `e2e` or `test`.
