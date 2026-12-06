-- Every published policy is kept forever, so any change can be audited or
-- rolled back. The newest row is the active policy.
CREATE TABLE policy_revisions (
    version    BIGINT      PRIMARY KEY CHECK (version > 0),
    body       JSONB       NOT NULL,
    author     TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
