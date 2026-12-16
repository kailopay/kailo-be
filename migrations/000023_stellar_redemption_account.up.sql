ALTER TABLE stellar_transactions
    ADD COLUMN IF NOT EXISTS redemption_account text;
