-- A tenant is one protected API.
CREATE TABLE tenants (
    id         TEXT        PRIMARY KEY,
    name       TEXT        NOT NULL,
    hosts      TEXT[]      NOT NULL,
    upstream   TEXT        NOT NULL,
    disabled   BOOLEAN     NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Every published policy is kept forever, so any change can be audited or
-- rolled back. The newest row for a tenant is its active policy.
CREATE TABLE policy_revisions (
    tenant_id  TEXT        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    version    BIGINT      NOT NULL CHECK (version > 0),
    body       JSONB       NOT NULL,
    author     TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, version)
);

-- A single counter that goes up on any change proxies care about. Proxies
-- use it to know whether their copy of the configuration is current.
CREATE TABLE config_version (
    singleton BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
    version   BIGINT  NOT NULL
);
INSERT INTO config_version (version) VALUES (0);
