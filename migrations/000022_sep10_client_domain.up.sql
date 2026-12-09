ALTER TABLE sep10_challenges
    ADD COLUMN IF NOT EXISTS client_domain TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_sep10_challenges_client_domain
    ON sep10_challenges(client_domain)
    WHERE client_domain <> '';
