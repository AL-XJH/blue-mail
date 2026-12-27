-- Postfix and Dovecot match mixed-case addresses with lower(). The UNIQUE
-- indexes on the original strings cannot serve these expression lookups.
BEGIN;
CREATE INDEX IF NOT EXISTS idx_mailboxes_active_address_lower
    ON mailboxes(lower(address)) WHERE status='active';
CREATE INDEX IF NOT EXISTS idx_aliases_enabled_source_lower
    ON aliases(lower(source)) WHERE enabled=1;
COMMIT;
