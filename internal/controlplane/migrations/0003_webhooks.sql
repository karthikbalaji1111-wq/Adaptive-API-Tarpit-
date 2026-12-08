-- Places each tenant sends alerts to. The secret signs every delivery, so
-- it has to be kept as is, not hashed. It is shown once, when created.
CREATE TABLE webhooks (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  TEXT        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    url        TEXT        NOT NULL,
    events     TEXT[]      NOT NULL,
    min_score  REAL        NOT NULL CHECK (min_score BETWEEN 0 AND 100),
    secret     TEXT        NOT NULL,
    disabled   BOOLEAN     NOT NULL DEFAULT false,
    created_by TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX webhooks_tenant ON webhooks (tenant_id);

-- When each alert last went to each webhook, so the same bot is not
-- reported every round.
CREATE TABLE alert_claims (
    webhook_id UUID        NOT NULL REFERENCES webhooks (id) ON DELETE CASCADE,
    key        TEXT        NOT NULL,
    sent_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (webhook_id, key)
);
CREATE INDEX alert_claims_sent ON alert_claims (sent_at);

-- What was sent and how the receiver answered. Kept for a week.
CREATE TABLE webhook_deliveries (
    id          BIGSERIAL   PRIMARY KEY,
    webhook_id  UUID        NOT NULL REFERENCES webhooks (id) ON DELETE CASCADE,
    at          TIMESTAMPTZ NOT NULL,
    event_id    TEXT        NOT NULL,
    event_type  TEXT        NOT NULL,
    status      INT         NOT NULL,
    attempts    INT         NOT NULL,
    error       TEXT        NOT NULL DEFAULT '',
    duration_ms REAL        NOT NULL
);
CREATE INDEX webhook_deliveries_hook ON webhook_deliveries (webhook_id, id DESC);
CREATE INDEX webhook_deliveries_at ON webhook_deliveries (at);
