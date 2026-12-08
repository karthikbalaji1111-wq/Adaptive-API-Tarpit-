-- A replaced signing secret keeps signing deliveries, next to the new
-- one, until old_secret_until. Receivers can then switch without missing
-- a delivery.
ALTER TABLE webhooks ADD COLUMN old_secret TEXT;
ALTER TABLE webhooks ADD COLUMN old_secret_until TIMESTAMPTZ;
