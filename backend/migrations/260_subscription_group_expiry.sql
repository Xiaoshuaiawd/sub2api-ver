-- Coverage retained from an earlier paid period ends on its original date.
-- A missing group entry inherits the subscription end date.
ALTER TABLE user_subscriptions
    ADD COLUMN IF NOT EXISTS group_expires_at JSONB NOT NULL DEFAULT '{}'::jsonb;
