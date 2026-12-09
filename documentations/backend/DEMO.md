# Demo Script

`scripts/demo.sh` exercises the public sandbox surface without credentials or
money movement:

1. `GET /health` — process liveness.
2. `GET /sep24/info` — KXLM limits and standard fee fields.
3. `GET /federation?q=alice*kailopay` — documented demo name resolution.
4. `POST /v1/onramps` without auth — expected 401, no order row.
5. `GET /sep38/price` with `context=sep99` — expected 400.
6. `GET /auth?client_domain=localhost` — expected 400.

```sh
cd kailo-be
API_BASE_URL=http://localhost:8080 ./scripts/demo.sh
```

Expected: every step prints `HTTP <status>` and a short body; the script exits
non-zero only when a call cannot be made at all. The authenticated money paths
(on-ramp payment, SEP-10 wallet login, SEP-24 interactive completion) require
sandbox provider credentials and a funded testnet account; use
`documentations/backend/TEST-MATRIX.md` for those suites.
