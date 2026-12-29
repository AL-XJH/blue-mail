-- Postfix and Dovecot look up the folded address alone. Mailbox and alias
-- creation also constrain domain_id and must detect disabled records. A
-- single-column index can lose to a scan of the domain's entire page index.
BEGIN;
CREATE INDEX IF NOT EXISTS idx_mailboxes_address_lower_domain
    ON mailboxes(lower(address),domain_id);
CREATE INDEX IF NOT EXISTS idx_aliases_source_lower_domain
    ON aliases(lower(source),domain_id);
-- Retire the old delivery-only indexes once both replacements exist.
DROP INDEX IF EXISTS idx_mailboxes_active_address_lower;
DROP INDEX IF EXISTS idx_aliases_enabled_source_lower;
COMMIT;

-- The primary key serves delivery by source domain. Reverse checks before
-- alias changes and mailbox deletion (including RESTRICT) need the target.
-- Keep the two delivery indexes above even on older databases without this table.
CREATE INDEX IF NOT EXISTS idx_domain_collections_target_mailbox
    ON domain_collections(target_mailbox_id);

-- DNS record generation only needs the first eligible DMARC report address.
-- Match dmarcReportAddressContext's ordering so LIMIT 1 can stop at that row.
CREATE INDEX IF NOT EXISTS idx_mailboxes_active_dmarc
    ON mailboxes(domain_id, CASE WHEN local_part='postmaster' THEN 0 ELSE 1 END, created_at)
    WHERE status='active';
