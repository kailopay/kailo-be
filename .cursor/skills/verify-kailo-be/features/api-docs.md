# API docs

API docs let a developer open the sandbox OpenAPI browser and read the public contract.

## Sub-features

- `docs-open` serves Swagger UI at `/docs/`.
- `docs-banner` shows the sandbox/testnet warning.
- `docs-title` identifies the OpenAPI document as the KailoPay Backend API. The browser title is `KailoPay sandbox anchor API`.

## How to get to it (user POV)

- Open `http://localhost:8080/docs/` in a browser.
- Follow the `/docs` redirect to `/docs/`.

## Driving it with Playwright

Preconditions:

- The API is healthy at `http://127.0.0.1:8080`.
- Chromium is installed with `cd e2e && pnpm exec playwright install chromium`.
- `.cursor/skills/verify-kailo-be/scripts/doctor.sh` reports ready.

- **Open docs.** Visit the docs page. Run `cd e2e && pnpm exec playwright test --project=docs`. The document title is `KailoPay sandbox anchor API`.
- **Read the banner.** The same spec asserts the sandbox banner text is visible.
- **Confirm Swagger.** `#swagger-ui` is visible, and the heading `KailoPay Backend API` appears after the UI loads.
- **Proof.** Keep the Chromium screenshot from the docs project and the Playwright output.

## Gotchas

- Swagger UI loads scripts from a CDN. If the heading never appears, check outbound network before treating the API as down.
- The API project ignores `docs.spec.ts`. Run the `docs` project, or the full `pnpm test:e2e` suite.
