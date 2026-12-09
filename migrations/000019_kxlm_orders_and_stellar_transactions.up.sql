ALTER TABLE orders
    DROP CONSTRAINT orders_asset_code_check;

ALTER TABLE orders
    ADD CONSTRAINT orders_asset_code_check
    CHECK (asset_code IN ('XLM', 'KXLM'));

ALTER TABLE stellar_transactions
    DROP CONSTRAINT stellar_transactions_asset_code_check;

ALTER TABLE stellar_transactions
    ADD CONSTRAINT stellar_transactions_asset_code_check
    CHECK (asset_code IN ('XLM', 'KXLM'));
