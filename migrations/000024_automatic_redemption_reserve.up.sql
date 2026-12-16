ALTER TABLE orders
    ADD COLUMN IF NOT EXISTS delivery_redemption_account text NOT NULL DEFAULT '';
ALTER TABLE orders
    ADD COLUMN IF NOT EXISTS delivery_reserve_account text NOT NULL DEFAULT '';

ALTER TABLE stellar_transactions
    ADD COLUMN IF NOT EXISTS reserve_account text;

CREATE TABLE IF NOT EXISTS reserve_ledger_entries (
    id uuid PRIMARY KEY,
    treasury_id uuid NOT NULL REFERENCES treasury_accounts(id),
    order_id uuid REFERENCES orders(id),
    entry_type text NOT NULL CHECK (entry_type IN (
        'credit', 'debit', 'pending_delivery', 'pending_release',
        'obligation', 'obligation_release', 'adjustment'
    )),
    amount_stroops bigint NOT NULL CHECK (amount_stroops <> 0),
    reference text NOT NULL,
    metadata jsonb,
    created_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_reserve_ledger_treasury_created
    ON reserve_ledger_entries(treasury_id, created_at);
CREATE INDEX IF NOT EXISTS idx_reserve_ledger_order
    ON reserve_ledger_entries(order_id);
CREATE INDEX IF NOT EXISTS idx_reserve_ledger_type
    ON reserve_ledger_entries(entry_type);
