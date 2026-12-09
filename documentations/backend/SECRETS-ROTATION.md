# Secret Management and Rotation

KailoPay treats every long-lived credential as a secret-manager value. Local
development uses `.env`; CI and deployment must inject values from the platform
secret store (for example AWS Secrets Manager, GCP Secret Manager, or the
orchestrator's sealed secret mechanism). No secret is committed, baked into an
image, or printed in logs.

## Key classes

| Purpose | Environment variable | Format |
| --- | --- | --- |
| OAuth transaction encryption root | `AUTH_TRANSACTION_ENCRYPTION_KEY` | base64, 32 bytes |
| Previous OAuth transaction root | `AUTH_TRANSACTION_ENCRYPTION_PREVIOUS_KEY` | optional base64, 32 bytes |
| Email payload encryption root | `AUTH_EMAIL_ENCRYPTION_KEY` | base64, 32 bytes |
| Previous email payload root | `AUTH_EMAIL_ENCRYPTION_PREVIOUS_KEY` | optional base64, 32 bytes |
| Session and token HMAC root | `AUTH_SESSION_HMAC_KEY` | base64, 32 bytes |
| API-key pepper | `API_KEY_PEPPER` | at least 32 random characters |
| SEP-10 JWT root | `SEP10_TOKEN_SECRET` | at least 32 random characters |
| SEP-10 challenge signing seed | `SEP10_SIGNING_SECRET` | Stellar `S...` seed |
| Persona webhook secret | `PERSONA_WEBHOOK_SECRET` | at least 32 bytes |
| Xendit callback token | `XENDIT_CALLBACK_TOKEN` | provider-issued |

The application derives purpose-scoped subkeys with HKDF (`kailopay/subkeys/salt/v1`)
so the OAuth transaction, email payload, session token, API-key pepper, and
webhook secret keys are independent even when one root is reused. The SEP-10 JWT
key is derived separately with its own salt and `kid`.

## Rotation

1. Generate a new 32-byte value: `openssl rand -base64 32`.
2. Store it as the current variable in the secret manager.
3. Move the old value to the matching `*_PREVIOUS_*` variable. Deploy both.
4. Wait until every row written with the old key has been read (transaction and
   email payloads are short-lived, so one deployment window is enough).
5. Remove the previous variable in a follow-up deployment.

The webhook secret box supports previous-key decryption through its constructor;
API-key hashes cannot be rotated in place, so issue a new API key and revoke the
old one after the pepper changes.

## Redaction

`internal/platform/logging.go` replaces values for keys containing `password`,
`secret`, `token`, `authorization`, `cookie`, `api_key`, and related suffixes
with `[REDACTED]`. `internal/platform/logging_test.go` enforces this in CI, and
the `secret-scan` job runs gitleaks over the full history. Do not add new secret
fields without the same suffix convention.
