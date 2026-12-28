# Backend Security

## 1. Security objective

Protect sandbox credentials, testnet signing keys, order integrity, and external-effect correctness while clearly avoiding any claim of production security or regulatory readiness.

Security controls in `v0.1.0` focus on the highest-risk boundaries: API keys,
SEP-10 challenge/JWT authentication, Persona KYC callbacks, payment callbacks, Stellar signing, webhook
SSRF/signing, secret handling, idempotency, and public evidence.

## 2. Security boundaries and assets

Assets:

- Payment gateway sandbox credentials and callback-authentication secret/token.
- Stellar testnet secret keys.
- API-key and webhook-signing secrets.
- Persona API/webhook credentials and KYC status integrity.
- Order/payment/transaction integrity and audit records.
- Deployment/database credentials.
- Public repository and release artifacts.

Trust boundaries:

- Public client to API.
- Payment provider to callback endpoint.
- Persona to the KYC callback endpoint.
- API/worker to PostgreSQL.
- Worker to payment provider and Stellar testnet.
- Worker to arbitrary developer webhook endpoints.
- Deployment runtime to managed secret store.

## 3. Threat and control summary

| Threat | Impact | Required controls |
|---|---|---|
| Forged payment callback | Unauthorized asset issuance | Provider authentication/signature, exact reconciliation, event uniqueness, optional provider status lookup |
| Callback replay | Duplicate asset movement | Unique event ID/fingerprint, idempotent transition, single settlement intent |
| API-key theft | Unauthorized sandbox orders/data access | High-entropy secret, one-time display, hashed storage, revocation, TLS, log redaction, rate limits |
| Stellar secret exposure | Testnet asset/account compromise | Runtime secret injection, worker-only access, no DB/source/log storage, rotation procedure |
| Duplicate/unknown Stellar submission | Double settlement | Stable intent, account serialization, network reconciliation before retry, unique purpose constraint |
| Webhook SSRF | Access to internal/metadata services | HTTPS policy, IP/DNS validation, block private/link-local/metadata ranges, no redirects, revalidation |
| SQL/injection attacks | Data corruption/exposure | Schema validation, parameterized queries/ORM, no shell interpolation, least-privilege DB account |
| Cross-client/cross-user access | Order data exposure | Explicit principal context in every repository query, ownership checks, enumeration policy tests |
| Cookie-authenticated order CSRF | Unauthorized consumer order creation | SameSite session cookie plus exact `Origin`/`Referer` allowlist for order mutations |
| Forged/replayed SEP-10 challenge | Wallet impersonation or cross-wallet order access | Testnet network/home-domain/account checks, signature validation, hashed single-use challenge, short-lived JWT issuer/audience/expiry checks |
| Forged/replayed Persona callback | Unauthorized approval or KYC state corruption | Timestamped raw-body HMAC verification, bounded body, unique provider event, idempotent processing, and safe out-of-order handling |
| Secret leakage in public evidence | Credential compromise | Redaction, secret scanning, sanitized fixtures/logs/screenshots, release checklist |
| Misleading production claim | Legal/reputational risk | Persistent sandbox/testnet labels and explicit non-goals |

## 4. API-key design

Recommended format: `pk_test_<public_id>_<random_secret>`.

- Generate at least 256 bits of cryptographically secure secret entropy.
- Store the public lookup ID and a strong keyed hash/HMAC or password-hash-appropriate verification value; never plaintext.
- Return full key once and show only safe prefix/last characters later.
- Use constant-time comparison.
- Associate key with environment, client, status, and timestamps.
- Revoke immediately and make revocation effective across all instances.
- Do not place API keys in query strings.
- Redact `Authorization` and key-like patterns in logs/error reports.

## 5. Authentication and authorization

- Self-hosted email/password or Google OIDC resolves to one local user; authentication middleware then resolves either one active API client or one active retail session. A request cannot silently switch between contexts.
- Application/repository methods receive an explicit API-client or retail-session `OrderPrincipal` for order operations; an empty client ID is never used as a retail signal.
- Provider subjects are stored in `user_identities` with a unique `(provider, subject)` constraint; email is not used as the authentication key.
- Every API order and webhook endpoint query is scoped by API-client ownership; every developer-management query is scoped through the client owner; every retail order query requires no API client, a non-null creating session, and the authenticated user as creator.
- Retail session tokens are high entropy, stored only as hashes, sent only through secure HTTP-only cookies, expired and revocable, and protected against CSRF for browser mutations.
- The Google callback uses Authorization Code + PKCE, validates issuer, audience, signature, expiry, subject, and nonce, and consumes a database-backed state transaction once. PKCE verifiers are encrypted at rest; state, nonce, and local session lookup values are HMAC-SHA-256 digests.
- The browser receives only the KailoPay local session cookie. Google provider tokens remain inside the backend callback exchange and are discarded.
- Local sessions use an eight-hour absolute lifetime, thirty-minute idle timeout, logout revocation, disabled-user checks, `SameSite=Lax`, `HttpOnly`, and `Secure` outside local development.
- Forgot-password requests return the same accepted response regardless of account existence; the local backend owns password-reset token validation.
- Email-verification and password-reset tokens are high-entropy, single-use, stored only as HMAC hashes, and delivered through the configured console or Gmail adapter. Console delivery logs the recipient and a redacted link; query tokens are not written to logs.
- Profile avatars accept only bounded JPEG, PNG, or WebP bytes, use server-generated object keys, stay in a private MinIO bucket, and are streamed only after local-session authorization.
- Developer Mode and direct `owner_user_id` checks are enforced before developer-session configuration actions.
- Approved Persona KYC is enforced before API-key creation and order creation;
  the backend gate remains authoritative over frontend redirects.
- Developer-session endpoints use CSRF/session protections appropriate to the selected frontend auth approach.
- Session-authenticated `POST /v1/onramps` and `POST /v1/offramps` require an exact configured `Origin`; if `Origin` is absent, a matching `Referer` origin is accepted. API-key requests skip this browser-origin check.
- Order reads and replay lookups use the same authenticated owner scope. Retail idempotency is keyed by user, not by the current session ID, so a renewed session cannot create a duplicate retry.
- There is no public endpoint that accepts an arbitrary `client_id` as authorization.
- Operator/admin functionality is not publicly exposed in `v0.1.0`; use controlled database/runbook procedures where necessary.

## 6. Input and protocol controls

- Validate body, path, query, headers, content type, and maximum size at the boundary.
- Reject unknown/ambiguous enum and precision values according to OpenAPI policy.
- Validate Stellar public keys and memo/muxed rules using trusted libraries.
- Normalize URLs only through a dedicated webhook URL policy.
- Apply request timeouts and bounded parsing.
- Use HTTPS for all public endpoints and external calls.
- Configure secure response headers and restrictive CORS for browser-facing routes.

## 7. Payment callback security

- Preserve raw bytes required for signature verification.
- Verify configured provider mechanism before trusting payload fields.
- Reconcile provider ID, order reference, currency, exact amount, method, and final paid state.
- Persist event identity/fingerprint under a unique constraint.
- Never perform Stellar signing directly in the callback request.
- Rate/size-limit callbacks without blocking valid provider ranges unless the provider supplies authoritative IP guidance.

## 7.1 Persona KYC callback security

- Verify the `Persona-Signature` header over the exact raw body using the
  configured webhook secret. The signed message is `timestamp + "." + raw body`.
- Reject malformed signatures, invalid HMACs, and timestamps outside the
  configured tolerance before parsing provider fields.
- Bound the request body and never persist the raw callback. Store only the
  provider event ID, normalized event type/status, timestamps, and SHA-256 body
  hash.
- Enforce unique `(provider, provider_event_id)` handling. Duplicate delivery is
  acknowledged idempotently; a conflicting event identity is rejected.
- Accept provider event reordering without allowing a later/unknown event to
  downgrade an approved inquiry.
- Treat the Persona embedded SDK `onComplete` callback as a prompt to refresh;
  only the verified server callback can establish approval.

## 8. Stellar key and transaction security

- SEP-10 uses a dedicated anchor signing secret and never reuses treasury,
  deposit, or payout credentials. Challenge payloads are not stored; only a
  hash is retained until the one-time exchange consumes it.
- Signing secrets are injected into the worker only.
- Use dedicated testnet accounts and least-funded balances suitable for the demo.
- Serialize submissions per source account or enforce account-level locking.
- Configure network passphrase explicitly; assert testnet at startup.
- Include deterministic order correlation without leaking sensitive data.
- Reconcile unknown outcomes before retry.
- Store transaction hashes and public accounts, not secret seeds.

Production HSM, MPC, multisig governance, custody policy, and dual control are Future requirements.

## 9. Secret management

Secret categories:

- Database credential.
- Google OIDC client secret and callback configuration, when Google sign-in is enabled.
- Gateway sandbox credential and callback secret/token.
- Persona API key and webhook-signing secret; Persona template and environment
  IDs are configuration identifiers and must still be kept out of public
  evidence when they reveal deployment details.
- Stellar testnet secret keys.
- API-key hashing pepper/key.
- Webhook signing/encryption master key.
- Developer-session secret.

Rules:

- Inject from the selected managed environment; local development uses ignored `.env` files based on `.env.example`.
- Fail startup when required secrets are missing or obviously invalid.
- `SEP24_TEST_AUTO_APPROVE_KYC=true` is accepted only with `APP_ENV=test` and
  the Stellar testnet passphrase; it is not a request-controlled bypass.
- The off-ramp worker requires exact verified KXLM deposits from the configured
  issuer and uses the issuer's testnet key to claw back (burn) the accepted
  amount from the deposit account. `STELLAR_TREASURY_SECRET` is worker-only and
  must match `STELLAR_TREASURY_ACCOUNT`. Existing native-XLM retirement intents
  may still use `OFFRAMP_DEPOSIT_SECRET`, which must match
  `OFFRAMP_DEPOSIT_ACCOUNT`. The payout simulator never contacts a bank; public
  evidence must disclose that no real IDR moved.
- Never echo secrets during startup or health checks.
- Rotate exposed secrets and document testnet account replacement.
- CI runs the pinned Gitleaks CLI against the Git commit range introduced by
  each push or pull request. Review the full repository history separately when
  auditing inherited commits.

## 10. Database security

- Use TLS to managed PostgreSQL when supported/required.
- Runtime account receives only required schema permissions; migration credentials may be separate.
- Parameterize all queries.
- Encrypt/minimize synthetic withdrawal destinations and webhook signing secrets.
- Backups inherit secret/PII controls and are not published as evidence.
- Database errors map to safe public errors.

## 11. Logging and evidence redaction

Never log or publish:

- `Authorization` headers or complete API keys.
- Payment gateway credentials/signatures/tokens.
- Stellar secret seeds or signed envelopes that create avoidable risk.
- Webhook signing secrets.
- Persona inquiry session tokens, API keys, webhook secrets, and raw identity or
  verification payloads.
- Database URLs with credentials.
- Real identity documents, bank details, or unnecessary raw callbacks.

Safe logs use IDs, provider name, safe status/code, payload hash, amount/currency where appropriate, and transaction hash/public account. For KYC, log only the local inquiry ID, provider event ID, safe status, and payload hash.

Screenshots and demo recordings require the same review as source code.

## 12. Dependency and supply-chain controls

- Pin dependencies with a committed lockfile.
- Use the supported Go toolchain declared by `go.mod` and keep dependencies current through reviewed updates.
- Run dependency vulnerability scanning and record unresolved findings.
- Minimize provider SDKs; prefer documented HTTPS clients when SDK quality/compatibility is poor.
- CI build/test/lint/secret scan must pass before release.
- Release tag identifies exact code and lockfile used for evidence.

## 13. Security verification checklist

- Invalid/revoked API keys fail and are not logged.
- Cross-client and cross-user order access fails.
- Retail order reads/replays remain visible across valid sessions for the same user.
- Session-authenticated order mutations reject missing and mismatched origins.
- Callback with missing/invalid authentication cannot mutate state.
- Callback replay cannot duplicate settlement.
- Invalid Persona signatures and stale/replayed timestamps cannot change KYC state.
- Duplicate and out-of-order Persona events are safe, and an approved inquiry
  cannot be downgraded by a later event.
- API-key and order creation are rejected until KYC status is approved.
- Amount/currency/reference mismatch cannot confirm payment.
- Unknown Stellar result reconciles before retry.
- Webhook registration blocks loopback/private/link-local/metadata destinations and redirects.
- Webhook signature sample has positive and negative tests.
- Public repository, logs, screenshots, video, and docs pass secret/PII review.
- Deployment confirms sandbox provider and Stellar testnet at startup.
- SEP-10 challenge replay, wrong-account signatures, expired/wrong-audience
  JWTs, and wallet-scoped SEP-24 lookups are rejected.
- Test KYC auto-approval and simulated payout modes are rejected when their
  testnet/environment guards are not satisfied.

## 14. Residual risk and future requirements

`v0.1.0` is a sandbox demonstration and is not suitable for real funds. The
Persona integration is a sandbox status gate, not production KYC/AML or
regulatory compliance. Before production, complete independent threat modelling,
penetration testing, secure custody/key management, production KYC/AML/privacy
controls, incident response, vulnerability management, access governance,
regulatory review, reconciliation, and production operations design.
