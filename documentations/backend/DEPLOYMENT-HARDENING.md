# Deployment Hardening

This note records the transport, abuse, and deployment controls for the sandbox
API. It complements `SECRETS-ROTATION.md` and `STELLAR-OPERATIONS.md`.

## Transport

- Production (`APP_ENV=production`) requires a PostgreSQL DSN with
  `sslmode=verify-full`. A keyword DSN is accepted only when it contains that
  field; plaintext or `require` fails startup.
- MinIO TLS is required outside `local` (`MINIO_USE_SSL=true`, CA mounted).
- The API sets `Strict-Transport-Security` when the request arrives over TLS, or
  when `X-Forwarded-Proto: https` is supplied by a proxy listed in
  `HTTP_TRUSTED_PROXIES`. Untrusted clients cannot force HSTS. The API also
  sends `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, and
  `Referrer-Policy: no-referrer`.
- Gin trusts forwarded client IPs only from `HTTP_TRUSTED_PROXIES`. An empty
  list ignores `X-Forwarded-For` and `X-Real-IP`, so rate limits key on the
  direct remote address.
- Production rejects the console email provider and the simulated payout mode.
- Host-only auth cookies must use the `__Host-` prefix in production. The
  interactive SEP-24 cookie is `HttpOnly`, `Secure` outside local, `SameSite=Strict`,
  and path-scoped to `/sep24/interactive`.

## Request integrity and abuse limits

- `Sec-Fetch-Site` present and `cross-site` rejects unsafe methods with 403.
  API clients that omit the header are unaffected; cookie-authenticated browser
  posts also pass the existing origin/referrer check.
- In-process token buckets protect:
  - auth and password routes: 20 requests/minute per IP,
  - SEP-10 challenge/exchange: 30/minute per IP,
  - quote creation: 60/minute per IP,
  - KYC and payment callbacks: 120/minute per IP.
  Multi-replica deployments should add an edge limiter; the in-process bucket is
  a per-instance first line of defence.

## Secrets and containers

- The API loads only SEP-10, auth, and provider secrets; treasury and deposit
  signing secrets are worker-only.
- `cmd/migrate` uses `platform.LoadMigration`, which reads only app, database,
  and logging settings. The migrate container no longer receives MinIO or
  signing credentials.
- API, worker, and migrate containers run with a read-only root filesystem, a
  `/tmp` tmpfs, `no-new-privileges`, and all Linux capabilities dropped.

## CI

The verify job runs `gofmt`, `go vet`, `go build`, `go mod verify`,
`govulncheck`, and uploads a module inventory artifact. A separate job scans the
full Git history with gitleaks. Log redaction is covered by unit tests.
`math/rand` is used only for retry jitter, never for tokens or keys.
