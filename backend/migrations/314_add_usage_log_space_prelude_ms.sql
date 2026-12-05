ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS space_prelude_ms INTEGER;
