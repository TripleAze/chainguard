CREATE TABLE IF NOT EXISTS dashboard_oauth_transactions (
    state_hash    TEXT PRIMARY KEY,
    code_verifier TEXT NOT NULL,
    expires_at    TIMESTAMPTZ NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_dashboard_oauth_transactions_expires_at
    ON dashboard_oauth_transactions (expires_at);
