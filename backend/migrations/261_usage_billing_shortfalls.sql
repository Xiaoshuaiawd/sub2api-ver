-- Immutable evidence of failed settlements. No request bodies or key secrets.
CREATE TABLE IF NOT EXISTS usage_billing_shortfalls (
    request_id TEXT NOT NULL,
    api_key_id BIGINT NOT NULL,
    user_id BIGINT NOT NULL,
    reason TEXT NOT NULL,
    quote JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (request_id, api_key_id)
);

-- A successful retry supersedes the receipt, even after dedup archival.
CREATE OR REPLACE VIEW usage_billing_unsettled AS
SELECT s.* FROM usage_billing_shortfalls s
WHERE NOT EXISTS (
    SELECT 1 FROM usage_billing_dedup d
    WHERE d.request_id = s.request_id AND d.api_key_id = s.api_key_id
)
AND NOT EXISTS (
    SELECT 1 FROM usage_billing_dedup_archive a
    WHERE a.request_id = s.request_id AND a.api_key_id = s.api_key_id
);
