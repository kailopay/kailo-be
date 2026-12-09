DROP INDEX IF EXISTS idx_sep10_challenges_account_memo;

ALTER TABLE sep10_challenges
    DROP COLUMN IF EXISTS memo;
