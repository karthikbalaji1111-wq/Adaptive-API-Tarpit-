-- Lets old audit entries be found by age across all tenants, for
-- TARPIT_AUDIT_RETENTION.
CREATE INDEX audit_log_at ON audit_log (at);
