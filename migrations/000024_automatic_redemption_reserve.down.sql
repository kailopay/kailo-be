DROP TABLE IF EXISTS reserve_ledger_entries;

ALTER TABLE stellar_transactions
    DROP COLUMN IF EXISTS reserve_account;

ALTER TABLE orders
    DROP COLUMN IF EXISTS delivery_reserve_account;
ALTER TABLE orders
    DROP COLUMN IF EXISTS delivery_redemption_account;
