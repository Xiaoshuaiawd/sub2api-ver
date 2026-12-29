-- Keep the original payment timestamp for reconciliation. A held order
-- reserves capacity when an administrator releases it for fulfillment.
ALTER TABLE payment_orders ADD COLUMN IF NOT EXISTS daily_limit_released_at TIMESTAMPTZ;
