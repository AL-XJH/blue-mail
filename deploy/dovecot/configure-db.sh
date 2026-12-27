#!/bin/sh
set -eu

# 只支持 SQLite：Dovecot 直接读 /data/blue-mail.db。
cat >/etc/dovecot/dovecot-sql.conf.ext <<'EOF'
driver = sqlite
connect = /data/blue-mail.db
default_pass_scheme = BLF-CRYPT
password_query = SELECT address AS user, password_hash AS password FROM mailboxes WHERE lower(address)=lower('%u') AND status='active'
user_query = SELECT '/var/mail/vhosts/' || d.name || '/' || COALESCE(m.local_part, '__unregistered__') AS home, 'maildir:/var/mail/vhosts/' || d.name || '/' || COALESCE(m.local_part, '__unregistered__') || '/Maildir' AS mail, 5000 AS uid, 5000 AS gid, '*:storage=' || CAST(CASE WHEN m.local_part IS NULL THEN 1024 ELSE m.quota_mb END AS TEXT) || 'M' AS quota_rule FROM domains d LEFT JOIN mailboxes m ON m.domain_id=d.id AND m.local_part=lower(CASE WHEN instr(substr('%u', 1, instr('%u', '@') - 1), '+') > 0 THEN substr(substr('%u', 1, instr('%u', '@') - 1), 1, instr(substr('%u', 1, instr('%u', '@') - 1), '+') - 1) ELSE substr('%u', 1, instr('%u', '@') - 1) END) AND m.status='active' WHERE d.name=lower(substr('%u', instr('%u', '@') + 1)) AND d.status='active' AND (m.local_part IS NOT NULL OR EXISTS (SELECT 1 FROM system_settings WHERE key='catchAllEnabled' AND value='true'))
EOF
chmod 0600 /etc/dovecot/dovecot-sql.conf.ext
