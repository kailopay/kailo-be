DROP INDEX IF EXISTS idx_sep10_challenges_client_domain;

ALTER TABLE sep10_challenges
    DROP COLUMN IF EXISTS client_domain;
