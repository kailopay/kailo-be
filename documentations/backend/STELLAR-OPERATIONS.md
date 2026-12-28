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
| Native-XLM reserve (optional, may equal issuer) | `STELLAR_RESERVE_SECRET` | worker only | `STELLAR_RESERVE_ACCOUNT` |
| Automatic-redemption account | `STELLAR_REDEMPTION_SECRET` | bootstrap only | `STELLAR_REDEMPTION_ACCOUNT` |
| Off-ramp deposit / retirement sink | `OFFRAMP_DEPOSIT_SECRET` | worker only | `OFFRAMP_DEPOSIT_ACCOUNT` |
| Xendit callbacks | `XENDIT_CALLBACK_TOKEN` | API | n/a |

The API never loads any Stellar signing secret. Every worker starts
`stellar.New` with `ExpectedSignerAddress`; a secret whose derived address
differs from the configured account aborts startup. Keys are never reused across
roles when `STELLAR_REQUIRE_SIGNER_SEPARATION=true`.

Multi-signature accounts can supply optional second signers with
`STELLAR_TREASURY_SECONDARY_SECRET`, `STELLAR_RESERVE_SECONDARY_SECRET`, and
`OFFRAMP_DEPOSIT_SECONDARY_SECRET`. When `STELLAR_REQUIRE_MULTISIG=true`, the
worker refuses to start unless the required secondary secrets are present and
Horizon reports at least two weighted signers and a medium threshold of 2 for
the issuer, reserve, and deposit accounts. Transactions are signed with all
available keys.

Clawback is gated by `STELLAR_ALLOW_CLAWBACK`. Production refuses to start with
clawback enabled unless `STELLAR_REQUIRE_MULTISIG=true`. Disable clawback only
if the off-ramp retirement and native redemption flows are intentionally
unavailable.

**Signer port.** Settlement signs through the `stellar.Signer` port:
`LocalSigner` holds an in-process key, and `ExternalHTTPSSigner` exchanges only a
32-byte transaction hash and a signature with a KMS/HSM or remote signer
(`STELLAR_SIGNER_MODE=external`, `STELLAR_EXTERNAL_SIGNER_URL`). A separated
reserve account requires its own signer; production startup fails when the
required signer is absent.

## Native delivery custody

In `native_xlm` mode the issuer, reserve, and redemption roles form three
distinct responsibilities:

- **Issuer** (`STELLAR_TREASURY_ACCOUNT`) signs KXLM issuance and clawback.
- **Reserve** (`STELLAR_RESERVE_ACCOUNT`, default issuer) signs the native XLM
  payment to the buyer and must be funded above `STELLAR_MINIMUM_RESERVE_STROOPS`.
- **Redemption** (`STELLAR_REDEMPTION_ACCOUNT`) is anchor-owned, does not sign
  settlement, and must hold an authorized, clawback-enabled KXLM trustline.

One transaction issues KXLM to redemption, claws it back, then pays native XLM
from the reserve. The operations are atomic: a failure aborts all three.

Startup refuses to run when:
- the reserve ledger balance is below the configured floor or cannot cover
  pending deliveries plus outstanding obligations,
- a production redemption account is missing, unauthorized, or not
  clawback-enabled,
- a required secondary, reserve, or external signer is not configured.

Fund and verify the roles with `go run ./cmd/bootstrap -fund-stroops <n>` and
inspect `GET /v1/ops/reserve/reconciliation` with `OPS_API_TOKEN`.

### Hot, warm, and cold split

- **Hot:** the issuer and reserve keys used by the settlement worker, holding
  only the working balance needed for the next settlement window.
- **Warm:** an operator-controlled reserve account or funding account that can
  top up the hot reserve with a reviewed transaction.
- **Cold:** the offline custodian for issuer root keys and recovery signers;
  never loaded by the API or worker process.
Rebalance by funding the reserve on Stellar testnet and recording the credit;
never edit `reserve_ledger_entries` to hide an on-chain movement.

## Rotation and signer loss

1. **Routine rotation:** add the new signer/key with weight 1, verify Horizon
   reports it, then remove the old signer. Never rotate the issuer and reserve
   keys in the same transaction.
2. **Lost reserve signer:** stop the worker, move the reserve balance to a new
   account with the surviving signer or the issuer, update
   `STELLAR_RESERVE_ACCOUNT`/`STELLAR_RESERVE_SECRET`, re-run bootstrap, and
   confirm the reserve reconciliation ledger before restarting.
3. **Lost issuer signer:** issuance and clawback stop. Do not bypass the issuer;
   restore from the documented secret custodian or recover via the account's
   remaining signers. A new issuer changes the KXLM asset identity and therefore
   the SEP-38 identifiers and trustlines.
4. **Lost redemption key:** the account does not sign settlement, so delivery
   continues. Create a replacement redemption account with bootstrap, move any
   stranded balance with the issuer clawback, then update configuration.
5. **External signer outage:** submissions become `unknown`; the worker
   reconciles by persisted hash before retrying. Never rebuild an unknown
   transaction without reconciling first.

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
5. Permanent failures move the paid order to `stellar_failed` and keep the
   treasury reservation held until an operator refunds, retries, or explicitly
   releases inventory after checking the network.

## Incident checklist

- `tx_bad_seq` loop: confirm no other process submits for the same source; check
  the advisory lock is reachable and the worker host clock is sane.
- `tx_insufficient_fee`: raise `STELLAR_MAX_BASE_FEE`, then let the retry rebuild.
- Account not found at startup: verify the secret matches `*_ACCOUNT` and the
  network passphrase is `Test SDF Network ; September 2015`.
- Suspected key compromise: rotate the role secret, restart only the process that
  uses it, and move funds with the multi-signer runbook.
