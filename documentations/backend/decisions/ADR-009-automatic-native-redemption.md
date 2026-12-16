# ADR-009: Deliver native XLM through automatic KXLM redemption

- Status: Accepted
- Date: 2026-12-09
- Supersedes: the delivery half of ADR-008 for deployments that select native delivery

## Context

ADR-008 issues and burns KXLM so the anchor demonstrates a real Stellar token
lifecycle. Requiring every buyer to establish a KXLM trustline before a first
purchase is poor wallet UX and makes the sandbox harder to demonstrate. At the
same time, removing KXLM issuance would lose the issuance/clawback evidence the
portfolio depends on.

## Decision

1. Add an operator-selected delivery asset:
   - `native_xlm` (default): a confirmed buy delivers native XLM.
   - `kxlm`: existing issued-KXLM delivery, requiring a clawback-enabled
     destination trustline.
2. In native mode, settlement builds one atomic Stellar transaction sourced by
   the issuer:
   - pay KXLM from the issuer to an anchor-owned redemption account,
   - claw the KXLM back from that account, destroying it,
   - pay the quoted native XLM from the reserve account to the buyer.
   If any operation fails, Stellar aborts the whole transaction, so no KXLM
   remains at the redemption account and the buyer is never partially paid.
3. Treasury reservations in native mode cover the delivered XLM amount plus a
   network-fee buffer. KXLM mode continues to reserve only the fee buffer.
4. The reserve is tracked by an append-only ledger with credits, debits,
   pending deliveries, and KXLM obligations. Order creation, settlement
   confirmation, failure, expiry, and sell clawback each write their movement in
   the same database transaction as the order state change.
5. Delivery fails closed when reserve balance minus pending deliveries and
   outstanding obligations cannot cover the new delivery.
6. Production startup validates the reserve floor, the redemption account and
   its clawback-enabled trustline, and the configured signer policy. Signing is
   abstracted through a signer port so local keys, separated reserve keys, and a
   future KMS/HSM or remote signer share one settlement path.
7. SEP-24, SEP-38, OpenAPI, and the SDK advertise the configured delivery asset.
   In native mode they present `XLM`/`stellar:native` and never expose the
   internal redemption account or clawback operations.

## Consequences

- Buyers in native mode need no KXLM trustline or issued-asset knowledge.
- The sandbox still demonstrates issuance and burn on every native delivery, in
  one transaction with unchanged total KXLM supply after execution.
- Operators must provision a redemption account and fund a native-XLM reserve
  before enabling native delivery.
- KXLM remains the only asset accepted by the off-ramp in this scope; native
  mode changes the buy-delivery surface, not the sell path.
- Native mode requires an accurate reserve ledger. Unexplained on-chain reserve
  changes must be reconciled by an operator rather than auto-credited.

## References

- `documentations/backend/KXLM-TESTNET-SETUP.md`
- `documentations/backend/STELLAR-OPERATIONS.md`
- `.scratch/automatic-redemption/issues/`
