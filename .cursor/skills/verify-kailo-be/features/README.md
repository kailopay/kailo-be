# KailoPay backend verification map

This directory is the maintained source for verifying the user-facing behavior of the KailoPay API. Read this index before driving the service, then use the matching feature file as the recipe.

## Baseline preconditions

- Launch the API at `http://127.0.0.1:8080` with disposable database `kailopay_e2e`.
- Start the worker so asynchronous email and settlement jobs can run.
- Run `.cursor/skills/verify-kailo-be/scripts/doctor.sh` and require `/health` `ok` and `/readyz` `ready`.
- Never drive an instance that was not started by this verification run.

## Driving conventions

- Start every recipe from the baseline state unless its preconditions say otherwise.
- Drive HTTP with Playwright request fixtures from `e2e/`.
- Drive `/docs/` with Playwright Chromium.
- Observe database side effects with the suite's `pg` helpers after the API call.
- Treat every command as literal.

## Proof and skip reporting

- Capture the request and the response, not only a final status code.
- Mutation proof includes a PostgreSQL read of the affected table when the suite already asserts it.
- Browser proof for docs includes a screenshot of `/docs/`.
- Record the feature ID and entry point used with every artifact.
- Report an unreachable path with the attempted command and the unmet precondition.
- Do not report a skipped entry point as verified through a different path.

## Feature entry contract

Each feature file starts with an H1 title and one paragraph describing the user-visible behavior. It then uses exactly four H2 sections in this order.

1. `Sub-features` lists short IDs with one line for each behavior.
2. `How to get to it (user POV)` lists every user entry point.
3. `Driving it with Playwright` starts with `Preconditions:` and uses labeled bullets that pair each user action with an exact command and observable result.
4. `Gotchas` lists traps that can waste or invalidate a verification run.

## Features

- [API health](./health.md) covers liveness, readiness, and database reachability.
- [Protocol discovery](./protocol-discovery.md) covers SEP-24 info, SEP-38 info, and federation.
- [Unauthenticated guardrails](./unauthenticated-guardrails.md) covers rejected on-ramp creation and payment callbacks.
- [API docs](./api-docs.md) covers the Swagger UI sandbox banner and title.
