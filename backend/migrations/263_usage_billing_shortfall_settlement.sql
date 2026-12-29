-- Preserve the original failed quote. A successful retry can settle at a
-- different price or use a different funding source.
ALTER TABLE usage_billing_shortfalls
    ADD COLUMN IF NOT EXISTS settled_cost NUMERIC(20,8),
    ADD COLUMN IF NOT EXISTS settled_billing_type SMALLINT,
    ADD COLUMN IF NOT EXISTS settled_subscription_id BIGINT,
    ADD COLUMN IF NOT EXISTS settled_rate_multiplier NUMERIC;

-- A delayed zero-cost log and a retry lock the same shortfall before either
-- writes the log. This works even when the retry never sends a second log.
CREATE OR REPLACE FUNCTION usage_log_apply_shortfall_settlement() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    receipt usage_billing_shortfalls%ROWTYPE;
BEGIN
    SELECT * INTO receipt
    FROM usage_billing_shortfalls
    WHERE request_id = NEW.request_id AND api_key_id = NEW.api_key_id AND user_id = NEW.user_id
    FOR NO KEY UPDATE;

    IF receipt.settled_cost IS NOT NULL THEN
        NEW.actual_cost := receipt.settled_cost;
        NEW.billing_type := receipt.settled_billing_type;
        NEW.subscription_id := receipt.settled_subscription_id;
        NEW.rate_multiplier := COALESCE(receipt.settled_rate_multiplier, NEW.rate_multiplier);
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER usage_log_apply_shortfall_settlement
BEFORE INSERT ON usage_logs
FOR EACH ROW WHEN (NEW.actual_cost = 0 AND NEW.request_id IS NOT NULL)
EXECUTE FUNCTION usage_log_apply_shortfall_settlement();
