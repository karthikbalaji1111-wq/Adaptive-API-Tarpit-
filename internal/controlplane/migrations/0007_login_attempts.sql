-- Failed sign in attempts, counted per address and per account, shared by
-- every control plane replica. Keys are SHA-256 hashes, so neither emails
-- nor addresses are stored. Unlogged, because losing the counts in a crash
-- only resets the limits.
CREATE UNLOGGED TABLE login_attempts (
    key   text        PRIMARY KEY,
    count integer     NOT NULL,
    until timestamptz NOT NULL
);
