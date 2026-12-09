-- Ticket 05: deposit pipeline reconciliation + memo lookup support.

CREATE TABLE IF NOT EXISTS offramp_reconciliation_records (
    id uuid PRIMARY KEY,
    order_id uuid REFERENCES orders(id),
    transaction_hash text NOT NULL,
    sender text NOT NULL DEFAULT '',
    asset_code text NOT NULL DEFAULT '',
    asset_issuer text NOT NULL DEFAULT '',
    amount_stroops bigint NOT NULL DEFAULT 0,
    memo text NOT NULL DEFAULT '',
    reason text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_offramp_reconciliation_order_created
    ON offramp_reconciliation_records(order_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_offramp_reconciliation_hash
    ON offramp_reconciliation_records(transaction_hash);

-- Support memo-based deposit matching for pending off-ramp orders.
CREATE INDEX IF NOT EXISTS idx_orders_offramp_pending_memo
    ON orders(stellar_memo)
    WHERE direction = 'offramp' AND status = 'asset_pending';

CREATE TABLE IF NOT EXISTS deposit_scan_cursors (
    account_id text PRIMARY KEY,
    cursor text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);
