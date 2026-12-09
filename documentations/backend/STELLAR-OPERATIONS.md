# Stellar Operations Runbook

KailoPay runs on Stellar **testnet** only. This runbook covers signing roles,
sequence handling, fees, and recovery. It is the operator companion to
`STELLAR-ANCHOR-INTEGRATION.md`.

## Signing roles

| Role | Secret variable | Loaded by | Public account |
| --- | --- | --- | --- |
| SEP-10 challenge signing | `SEP10_SIGNING_SECRET` | API | advertised `SIGNING_KEY` |
| SEP-10 JWT HMAC | `SEP10_TOKEN_SECRET` (HKDF) | API | n/a |
| Treasury / KXLM issuer | `STELLAR_TREASURY_SECRET` | worker only | `STELLAR_TREASURY_ACCOUNT` |
| Off-ramp deposit / retirement sink | `OFFRAMP_DEPOSIT_SECRET` | worker only | `OFFRAMP_DEPOSIT_ACCOUNT` |
| Xendit callbacks | `XENDIT_CALLBACK_TOKEN` | API | n/a |

The API never loads `STELLAR_TREASURY_SECRET` or `OFFRAMP_DEPOSIT_SECRET`. Every
worker starts `stellar.New` with `ExpectedSignerAddress`; a secret whose derived
address differs from the configured account aborts startup. Keys are never
reused across roles.

Multi-signature accounts can supply an optional second signer with
`STELLAR_TREASURY_SECONDARY_SECRET` and `OFFRAMP_DEPOSIT_SECONDARY_SECRET`.
When `STELLAR_REQUIRE_MULTISIG=true`, the worker refuses to start unless both
secondary secrets are present and Horizon reports at least two weighted signers
and a medium threshold of 2 for both operational accounts. Transactions are
signed with both keys.

Clawback is gated by `STELLAR_ALLOW_CLAWBACK`. Production refuses to start with
clawback enabled unless `STELLAR_REQUIRE_MULTISIG=true`. Disable clawback only
if the off-ramp retirement flow is intentionally unavailable.

**Known sandbox limitation:** the treasury account is also the KXLM issuer. A
production deployment should split the issuer (supply) from the treasury
(working balance) and move both to multi-signer accounts; the code path accepts
distinct source accounts but the current seed/trustline bootstrap does not
provision that topology.

## Thresholds and multi-signature

The sandbox bootstrap uses single-signer accounts for simplicity. A production
account must set:

```sh
stellar tx new set-options --source <account> \
  --med-threshold 2 --high-threshold 2 \
  --signer <key1>:1 --signer <key2>:1
```

Keep the master weight at 1 only after two independent signers are enrolled.
Clawback authorization is a high-threshold operation; restrict it to an operator
runbook and log every invocation. The API only builds clawback when the holder's
trustline reports `is_clawback_enabled`, and never clawbacks the issuer itself.

## Sequence numbers

Different intents may share a source account. The settlement worker therefore
takes a PostgreSQL session advisory lock keyed by the source account
(`AcquireSourceLock`) around build-and-submit. A second worker gets
`ErrSourceBusy` and reschedules the intent instead of racing the account
sequence. The lock is released even when build or submit fails.

## Fees

When `STELLAR_MAX_BASE_FEE` is greater than the network minimum, the adapter
reads Horizon `/fee_stats` and uses `fee_charged.p90` (falling back to `mode`),
capped by `STELLAR_MAX_BASE_FEE`. A failed lookup falls back to the 100-stroop
minimum so settlement is never blocked by fee pricing. The value is cached for
30 seconds.

## Submission and recovery

1. Build signs the transaction and persists the hash before submission.
2. Submit outcomes are classified: `confirmed`, `pending`, `retryable`,
   `permanent`, or `unknown`.
3. `tx_bad_seq`, `tx_too_late`, and `tx_insufficient_fee` are retryable: the
   stored hash is cleared and the next attempt rebuilds and re-signs a new
   envelope. A stale signed envelope is never resubmitted.
4. Timeouts and 5xx responses are `unknown`: the worker reconciles by the stored
   hash with Horizon before any retry, preventing double issuance.
5. Permanent failures release the treasury reservation (ticket 04).

## Incident checklist

- `tx_bad_seq` loop: confirm no other process submits for the same source; check
  the advisory lock is reachable and the worker host clock is sane.
- `tx_insufficient_fee`: raise `STELLAR_MAX_BASE_FEE`, then let the retry rebuild.
- Account not found at startup: verify the secret matches `*_ACCOUNT` and the
  network passphrase is `Test SDF Network ; September 2015`.
- Suspected key compromise: rotate the role secret, restart only the process that
  uses it, and move funds with the multi-signer runbook.
