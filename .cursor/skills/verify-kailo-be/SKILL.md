---
name: verify-kailo-be
description: Drive the KailoPay Go API with the Playwright e2e suite, including HTTP contract checks, PostgreSQL assertions, and the Swagger docs page. Use when verifying backend behavior, running kailo-be e2e, or proving API health, protocol discovery, or unauthenticated guardrails.
---

# Verify KailoPay backend

KailoPay backend is a sandbox/testnet HTTP API. Users and wallets touch it over HTTP. Reviewers also open `/docs/`. The maintained proof path is the Playwright suite in `e2e/`.

The sibling frontend lives in `kailo-web`. Browser journeys for the web app belong to `verify-kailo-web`.

## Launch

From the `kailo-be` repository root:

```sh
.cursor/skills/verify-kailo-be/scripts/launch.sh
```

The script:

1. Starts PostgreSQL with `docker compose up -d postgres`.
2. Creates disposable database `kailopay_e2e` if needed.
3. Writes a disposable `CONFIG_FILE` with local auth keys and unfunded Stellar test accounts.
4. Applies versioned migrations with `go run ./cmd/migrate` and seeds with `go run ./cmd/seed`.
5. Starts `go run ./cmd/api` and `go run ./cmd/worker`.
6. Waits until `GET /readyz` returns `{"status":"ready"}`.

Ready means the API can serve traffic and the worker can deliver console email. A Postgres health check alone is not ready.

MinIO is optional for this suite. Avatar upload is outside the mapped features. If MinIO is down, the API logs a warning and continues.

Default ports: API `8080`, Postgres `5432`. Two stacks cannot share those ports. Launch refuses to start when `8080` is owned by a process this run did not start.

State, PIDs, and logs go under `/tmp/kailo-be-verify-$VERIFY_RUN_ID`. The current state directory is recorded in `/tmp/kailo-be-verify-current`.

Teardown:

```sh
.cursor/skills/verify-kailo-be/scripts/cleanup.sh
```

## Doctor

```sh
.cursor/skills/verify-kailo-be/scripts/doctor.sh
```

Doctor is read-only. It checks that this run's API and worker PIDs are alive, `/health` is `ok`, `/readyz` is `ready`, and `DATABASE_DSN` names a database containing `e2e` or `test`. Run doctor first whenever a drive fails or the instance looks wrong. Never drive an API this run did not launch.

## Drive

Read [features/README.md](features/README.md), then drive the mapped feature.

Full suite:

```sh
.cursor/skills/verify-kailo-be/scripts/drive.sh
```

That command runs `cd e2e && pnpm test:e2e`. API specs use Playwright request fixtures. The docs spec uses Chromium.

One feature:

```sh
cd e2e
API_BASE_URL=http://localhost:8080 \
DATABASE_DSN='postgres://postgres:postgres@localhost:5432/kailopay_e2e?sslmode=disable&TimeZone=UTC' \
  pnpm exec playwright test tests/smoke.spec.ts
```

Prefer the feature file for the exact command and observable result.

## Evidence

Capture the request or browser action and the resulting state.

- API proof: Playwright list output, status codes, and JSON bodies.
- Docs proof: a Chromium screenshot of `/docs/` with the sandbox banner visible.
- Database proof: the suite's PostgreSQL assertions for schema and rejected mutations.
- Store artifacts under `/tmp/kailo-verify-artifacts/$VERIFY_RUN_ID/be`. `drive.sh` copies the Playwright report and test-results there.

Exercise the public HTTP path. Do not prove behavior through repository helpers or by writing rows the API did not write. The suite may read PostgreSQL after an API call; that is observation, not a substitute for the user request.

Live quotes, Xendit checkout, Persona KYC, and funded Stellar settlement need real sandbox credentials. If those credentials are absent, record the unmet precondition. Do not treat a skipped money path as verified.

## Cleanup

```sh
.cursor/skills/verify-kailo-be/scripts/cleanup.sh
```

Cleanup kills only the PIDs recorded by this run. It does not `killall` Go, Node, or Docker. It leaves PostgreSQL running. Proof artifacts stay in the artifact directory named by launch.

## Helpers

All helpers are executable:

```sh
.cursor/skills/verify-kailo-be/scripts/launch.sh
.cursor/skills/verify-kailo-be/scripts/doctor.sh
.cursor/skills/verify-kailo-be/scripts/drive.sh
.cursor/skills/verify-kailo-be/scripts/cleanup.sh
```

`scripts/keygen.go` generates disposable Stellar addresses for the local config. It is invoked by `launch.sh`.
