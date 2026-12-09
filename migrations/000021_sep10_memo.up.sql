ALTER TABLE sep10_challenges
    ADD COLUMN IF NOT EXISTS memo TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_sep10_challenges_account_memo
    ON sep10_challenges(account, memo)
    WHERE consumed_at IS NOT NULL;
