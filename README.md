# KailoPay Backend

Go backend boilerplate for the KailoPay sandbox/testnet modular monolith.
The module path is `github.com/febry3/kailopay-be`.

## Stack

- Go 1.25+
- Gin for HTTP delivery
- Viper for startup configuration
- PostgreSQL through GORM
- Private profile-image storage through MinIO
- Xendit Payment Sessions sandbox hosted checkouts
- CoinMarketCap reference pricing and native XLM on Stellar testnet
- `log/slog` for structured logging

The backend is intentionally implemented in Go. For this repository, that is
the accepted implementation of the SOW's Node.js/TypeScript backend wording;
the separate TypeScript SDK remains available for Node.js integrations.

## Live sandbox

The project owner confirmed these public locations on 2026-09-25:

- Web app: [kailopay.com](https://kailopay.com)
- Backend API: [api.kailopay.com](https://api.kailopay.com)
- TypeScript SDK: [@kailopay/sdk on npm](https://www.npmjs.com/package/@kailopay/sdk)

See the [completion report draft](documentations/backend/COMPLETION-REPORT-DRAFT.md)
for test status, evidence links, and remaining SOW acceptance items. See the
[v0.1.0 release notes](CHANGELOG.md) for the sandbox scope and limitations.

## Problem and scope

KailoPay is a sandbox/testnet payments anchor: users pay IDR through Xendit's
sandbox checkout, receive KXLM on Stellar testnet, and can off-ramp by sending
KXLM back to a deposit account. It demonstrates correct idempotency, settlement
fencing, reconciliation, SEP-10/24/38 interoperability, and explicit failure
handling. It never moves real money.

## Architecture

The backend is a modular monolith: Gin handlers call use cases, use cases depend
on narrow repository/network ports, and adapters implement Xendit, Persona,
Horizon, MinIO, and email. PostgreSQL is the coordination point for treasury
reservations, idempotency records, settlement outbox rows, and audit events. A
separate worker leases outbox rows and reconciles Stellar and webhook effects.

See [BACKEND-ARCHITECTURE.md](documentations/backend/BACKEND-ARCHITECTURE.md)
and [DEEP-DIVES.md](documentations/backend/DEEP-DIVES.md).

## Verification

```sh
gofmt -l . && go vet ./... && go build ./... && go test ./... -count=1
TEST_DATABASE_DSN='postgres://…/kailopay_test' go test ./internal/repository/
cd e2e && pnpm test:e2e
```

The full ticket-to-test mapping is in
[TEST-MATRIX.md](documentations/backend/TEST-MATRIX.md). The read-only reviewer
walkthrough is [scripts/demo.sh](scripts/demo.sh) and [DEMO.md](documentations/backend/DEMO.md).

## Key decisions

- Versioned SQL migrations are the schema authority; no AutoMigrate path.
- Treasury inventory, order creation, and idempotency are one transaction.
- Settlement persists the signed hash before submission and reconciles unknown
  outcomes instead of retrying blindly.
- Per-source advisory locks serialize sequence use; dynamic fees are capped.
- SEP-10 verifies on-chain thresholds, muxed/memo accounts, and optional
  client_domain signatures.
- SEP-24 uses a one-time browser token, CSRF/origin checks, and atomic quote
  consumption.

## Limitations and next steps

- Stellar testnet only; sandbox Xendit/Persona credentials; no real fiat.
- Issuer and treasury share an account in the sandbox topology; production needs
  separate multi-signer accounts and a real `PayoutGateway` adapter.
- The authenticated SEP-24 round-trip needs a funded testnet account and is not
  in the CI e2e job.
- Remaining hardening work is tracked in `../.scratch/portfolio-hardening`.

## Layout minimum

```text
cmd/api                 HTTP process composition root
cmd/automigrate         guarded local/test GORM schema bootstrap
internal/entity         domain entities and invariants
internal/handler/http    HTTP transport and router
internal/handler/middleware HTTP middleware
internal/usecase         business workflows / use cases
internal/repository      persistence adapters and repository queries
internal/adapter         external payment/Stellar adapters
internal/platform        config, database lifecycle, and logging
```

Folder capability, provider adapter, dan worker tidak perlu dibuat sampai ada
workflow yang menggunakannya. Struktur Go ini sengaja tumbuh bersama fitur,
bukan membuat seluruh kemungkinan folder di hari pertama.

## Mengapa `platform` terpisah?

`internal` melindungi seluruh kode aplikasi. `internal/platform` mengelompokkan
runtime mechanics yang dipakai lintas capability: membaca config, membuat
connection pool, dan menyiapkan `slog`. Platform bukan tempat business rule;
`cmd/*` menyusun platform, repository, adapter, handler, dan usecase melalui
constructor injection.

Bedakan dua tanggung jawab database:

- `internal/platform/database.go` mengelola lifecycle koneksi GORM dan pool.
- `internal/repository` menerjemahkan operasi bisnis ke query dan
  model persistence.

## Di mana use case?

Use case berada di `internal/usecase`. Setiap capability memakai file yang
jelas, misalnya `auth_usecase.go` atau `order_usecase.go`; tidak perlu membuat
subfolder capability hanya untuk memenuhi diagram folder.

The dependency direction is inward: handlers and adapters depend on usecases,
and usecases depend on entities. Interfaces belong to the package that
consumes them. For this MVP, table models are grouped in `internal/entity`
one file per table; repository queries remain in `internal/repository`.

## Local setup

1. Copy `.env.example` to `.env` and set the authentication keys.
2. Start the local PostgreSQL and MinIO services:

   ```powershell
   docker compose up -d postgres minio minio-init
   ```

   PostgreSQL is available at `localhost:5432`. MinIO exposes its S3 API at
   `http://localhost:9000` and its console at `http://localhost:9001`. The API
   creates the private `kailopay-profile` bucket automatically in local/test.

3. Apply the versioned Week 1 schema:

   ```powershell
   go run ./cmd/migrate
   ```

4. Start the API:

   ```powershell
   go run ./cmd/api
   ```

   Health endpoints are available at `/livez`, `/readyz`, and `/startupz`.
   `/health`, `/healthz`, and `/ready` remain compatibility aliases.
   Interactive Swagger UI is available at `http://localhost:8080/docs/`.

   For live reload during development, run Air instead:

   ```powershell
   air
   ```

   The repository-level `.air.toml` builds `./cmd/api` into the ignored
   `tmp/api.exe` and reloads when Go source or `.env` changes.

5. Run the settlement worker in a second terminal after configuring the funded
   Stellar testnet distribution account and `STELLAR_TREASURY_SECRET`, plus the
   deposit account and matching `OFFRAMP_DEPOSIT_SECRET` for sell retirement:

   ```powershell
   go run ./cmd/worker
   ```

Consumer flow: sign in with a verified email account (email/password or Google),
complete and pass approved Persona KYC, then use the `kailopay_session` cookie
with `POST /v1/onramps` or `POST /v1/offramps`; browser mutations must include
an allowed frontend `Origin`. `GET /v1/orders` and `GET /v1/orders/{id}` return
only that user's consumer orders. Developer flow remains API-key based: after
approved Persona KYC and enabling Developer Mode, create a one-time `pk_test_`
key, then use it as `Authorization: Bearer <key>`. Both flows require
`Idempotency-Key` for order creation. On-ramp `xendit` returns a hosted
checkout URL; `qris` and `bri_va` restrict the hosted channel. See
`openapi/openapi.yaml` and
`documentations/backend/CONSUMER-SESSION-ORDER-FLOW.md`.

Stop the local services with `docker compose down`. Add `-v` only when you
intentionally want to remove the PostgreSQL and MinIO development data.

`cmd/automigrate` refuses environments other than `local` and `test`. Do not
use GORM `AutoMigrate` as a production/shared-database migration mechanism;
production changes must use reviewed, versioned migrations.

Authentication is self-hosted (ADR-002): `POST /auth/register` and
`POST /auth/login` accept email and password (Argon2id), and
`GET /auth/google/login` starts optional Google sign-in with PKCE. Email
verification and password reset use single-use hashed tokens; the Gmail sender
uses KailoPay-branded HTML emails with plain-text fallbacks and an inline logo.
The default console sender logs the links instead. To send them through Gmail,
set `EMAIL_PROVIDER=gmail`, `GMAIL_USERNAME`, and `GMAIL_APP_PASSWORD` in `.env`.
Profile endpoints are `GET/PATCH /auth/me` and `GET/PUT/DELETE /auth/me/avatar`.
Leave `GOOGLE_CLIENT_ID`/`GOOGLE_CLIENT_SECRET` empty to disable Google
sign-in.

## Verification

```powershell
gofmt -w (rg --files -g '*.go')
go vet ./...
go test ./...
go test -race ./...
go test ./openapi -run TestDocumentValidatesAuthContract -count=1
go build -buildvcs=false ./...
```

See [backend documentation](documentations/backend/README.md) and
[the server deployment guide](DEPLOYMENT.md) and
[the agent architecture rules](AGENTS.md) for the full boundary and safety
guidance.
