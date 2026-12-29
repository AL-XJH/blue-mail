"""Run the shipping Postfix and Dovecot maps against indexed SQLite data."""
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import unittest


DEPLOY = Path(__file__).resolve().parents[2]
INDEX_FILE = DEPLOY / "rspamd/mail-lookup-indexes.sql"
INDEXES = INDEX_FILE.read_text()


def query(path, prefix):
    lines = (DEPLOY / path).read_text().splitlines()
    return next(line.strip().removeprefix(prefix) for line in lines if line.strip().startswith(prefix))


ALIASES = query("postfix/sqlite-aliases.cf", "query = ").replace("'%s'", ":value")
MAILBOXES = query("postfix/sqlite-mailboxes.cf", "query = ").replace("'%s'", ":value")
BCC = query("postfix/sqlite-collection-bcc.cf", "query = ").replace("'%s'", ":value")
PASSWORD = query("dovecot/dovecot.conf", "query = ").replace("'%{user}'", ":value")
# Reverse lookups used by collectionAliasAllowed and collectionTargetInUseWith.
ALIAS_TARGETS = """SELECT COUNT(*) FROM domain_collections c
                   JOIN mailboxes m ON m.id=c.target_mailbox_id WHERE m.address=:value"""
MAILBOX_TARGET = """SELECT 1 FROM domain_collections c
                    JOIN mailboxes m ON m.id=c.target_mailbox_id WHERE m.id=:value LIMIT 1"""
# dmarcReportAddressContext prefers postmaster, then the oldest active mailbox.
DMARC_REPORT = """SELECT address FROM mailboxes WHERE domain_id=:value AND status='active'
                  ORDER BY CASE WHEN local_part='postmaster' THEN 0 ELSE 1 END, created_at LIMIT 1"""


class MailLookupTest(unittest.TestCase):
    def setUp(self):
        self.db = sqlite3.connect(":memory:")
        self.addCleanup(self.db.close)
        self.db.executescript("""
            CREATE TABLE users(id TEXT PRIMARY KEY, disabled INTEGER);
            CREATE TABLE domains(id TEXT PRIMARY KEY, name TEXT UNIQUE, status TEXT);
            CREATE TABLE domain_collections(domain_id TEXT PRIMARY KEY, target_mailbox_id TEXT);
            CREATE TABLE system_settings(key TEXT PRIMARY KEY, value TEXT);
            CREATE TABLE mailboxes(id TEXT PRIMARY KEY, user_id TEXT, domain_id TEXT,
                                   address TEXT UNIQUE, status TEXT, password_hash TEXT,
                                   local_part TEXT, created_at TEXT, UNIQUE(domain_id, local_part));
            CREATE TABLE aliases(id TEXT PRIMARY KEY, domain_id TEXT, source TEXT UNIQUE,
                                 destination TEXT, enabled INTEGER);
            CREATE INDEX idx_mailboxes_domain_page ON mailboxes(domain_id,address,id);
            CREATE INDEX idx_aliases_domain_page ON aliases(domain_id,source,id);
            INSERT INTO users VALUES ('u', 0);
            INSERT INTO domains VALUES ('d', 'a.test', 'active');
            INSERT INTO domain_collections VALUES ('d', '1');
            WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<5000)
              INSERT INTO mailboxes SELECT i, 'u', 'd', 'M'||i||'@a.test', 'active', 'hash',
                                           'm'||i, datetime('2026-01-01', '+'||i||' seconds') FROM seq;
            INSERT INTO aliases SELECT id, domain_id, 'Sales'||id||'@a.test', address, 1 FROM mailboxes;
            INSERT INTO aliases VALUES ('vip', 'd', 'Sales3+VIP@a.test', 'M2@a.test', 1);
        """)
        self.db.executescript(INDEXES)
        self.db.executescript(INDEXES)  # container restart

    def lookup(self, sql, value, **params):
        # A full scan of either table exceeds this SQLite VM instruction budget.
        self.db.set_progress_handler(lambda: 1, 5000)
        try:
            return self.db.execute(sql, {"value": value, **params}).fetchall()
        finally:
            self.db.set_progress_handler(None, 0)

    def test_alias_precedence_and_collection(self):
        self.assertEqual(self.lookup(ALIASES, "sales3+vip@A.TEST"), [("M2@a.test",)])
        self.assertEqual(self.lookup(ALIASES, "sales5000+tag@a.test"), [("M5000@a.test",)])
        self.assertEqual(self.lookup(ALIASES, "M4+tag@a.test"), [("M4@a.test",)])
        self.assertEqual(self.lookup(ALIASES, "unknown@a.test"), [("M1@a.test",)])
        self.db.execute("UPDATE aliases SET enabled=0 WHERE source='Sales3+VIP@a.test'")
        self.assertEqual(self.lookup(ALIASES, "sales3+vip@a.test"), [("M3@a.test",)])
        self.db.execute("UPDATE users SET disabled=1")
        self.assertEqual(self.lookup(ALIASES, "unknown@a.test"), [])

    def test_matched_recipient_skips_domain_index_probe(self):
        comparisons = 0

        def compare(left, right):
            nonlocal comparisons
            comparisons += 1
            return (left > right) - (left < right)

        # Count real B-tree comparisons without depending on EXPLAIN wording.
        self.db.create_collation("counted", compare)
        self.db.executescript("""
            ALTER TABLE domains RENAME TO original_domains;
            CREATE TABLE domains(id TEXT PRIMARY KEY, name TEXT COLLATE counted UNIQUE, status TEXT);
            INSERT INTO domains SELECT * FROM original_domains;
            INSERT INTO domains SELECT 's'||id, 's'||id||'.test', 'active' FROM mailboxes;
        """)
        comparisons = 0
        for key in ("m4@a.test", "M4+tag@A.TEST", "sales4@a.test", "sales4+tag@a.test"):
            self.assertEqual(self.lookup(ALIASES, key), [("M4@a.test",)])
        self.assertEqual(comparisons, 0)
        self.assertEqual(self.lookup(ALIASES, "unknown@a.test"), [("M1@a.test",)])
        self.assertGreater(comparisons, 0)

    def test_tagged_delivery_and_collection_do_not_copy_to_self(self):
        for suffix in ("", "+", "+tag", "+tag+more", "+订阅"):
            with self.subTest(suffix=suffix):
                target = "M1" + suffix + "@A.TEST"
                other = "M5000" + suffix + "@A.TEST"
                self.assertEqual(self.lookup(MAILBOXES, target), [("vhosts/a.test/m1/Maildir/",)])
                self.assertEqual(self.lookup(MAILBOXES, other), [("vhosts/a.test/m5000/Maildir/",)])
                self.assertEqual(self.lookup(BCC, target), [])
                self.assertEqual(self.lookup(BCC, other), [("M1@a.test",)])
        for value in ("@a.test", "a.test", "M1@other.test"):
            self.assertEqual(self.lookup(BCC, value), [])
        self.db.execute("UPDATE mailboxes SET status='disabled' WHERE id='1'")
        self.assertEqual(self.lookup(BCC, "M5000+tag@a.test"), [])
        self.assertEqual(self.lookup(MAILBOXES, "M1+tag@a.test"), [])
        self.db.execute("INSERT INTO system_settings VALUES ('catchAllEnabled','true')")
        self.assertEqual(self.lookup(MAILBOXES, "M1+tag@a.test"), [("vhosts/a.test/__unregistered__/Maildir/",)])

    def test_alias_and_mailbox_overlap_without_collection_fallback(self):
        self.db.executemany("INSERT INTO aliases(domain_id,source,destination,enabled) VALUES ('d', ?, ?, 1)", [
            ("M4@a.test", "M4@a.test"),
            ("M4+vip@a.test", "other@a.test"),
            ("m4+VIP@a.test", "third@a.test"),
        ])
        self.assertEqual(self.lookup(ALIASES, "M4+other+tag@a.test"), [("M4@a.test",)])
        self.assertCountEqual(self.lookup(ALIASES, "M4+VIP@A.TEST"), [
            ("M4@a.test",), ("other@a.test",), ("third@a.test",),
        ])
        self.db.execute("UPDATE mailboxes SET status='disabled' WHERE id='4'")
        self.assertEqual(self.lookup(ALIASES, "m4@a.test"), [("M4@a.test",)])
        self.db.execute("UPDATE aliases SET enabled=0 WHERE source='M4@a.test'")
        self.assertEqual(self.lookup(ALIASES, "m4@a.test"), [("M1@a.test",)])
        for key in ("a.test", "@a.test", "", "m4"):
            self.assertEqual(self.lookup(ALIASES, key), [])

    def test_address_reservations_include_disabled_records_without_scanning_domain(self):
        # createMailboxWithPasswordHashTx and beginAliasWrite both hold a domain
        # lock here. An absent address is the common successful creation path.
        self.db.execute("UPDATE mailboxes SET status='disabled' WHERE id='5000'")
        self.db.execute("UPDATE aliases SET enabled=0 WHERE id='5000'")
        for table, column, address in (("mailboxes", "address", "m5000@a.test"),
                                       ("aliases", "source", "sales5000@a.test")):
            with self.subTest(table=table):
                sql = f"SELECT 1 FROM {table} WHERE domain_id=:domain AND LOWER({column})=:value LIMIT 1"
                self.assertEqual(self.lookup(sql, "free@a.test", domain="d"), [])
                self.assertEqual(self.lookup(sql, address, domain="d"), [(1,)])
                self.assertEqual(self.lookup(sql, address, domain="other"), [])
        self.assertEqual(self.lookup(PASSWORD, "m5000@a.test"), [])
        self.assertEqual(self.lookup(ALIASES, "sales5000@a.test"), [("M1@a.test",)])

    def test_dmarc_report_address_does_not_sort_all_active_mailboxes(self):
        self.assertEqual(self.lookup(DMARC_REPORT, 'd'), [('M1@a.test',)])
        self.db.execute("UPDATE mailboxes SET local_part='postmaster', address='postmaster@a.test' WHERE id='5000'")
        self.assertEqual(self.lookup(DMARC_REPORT, 'd'), [('postmaster@a.test',)])
        self.db.execute("UPDATE mailboxes SET status='disabled' WHERE id IN ('1','5000')")
        self.assertEqual(self.lookup(DMARC_REPORT, 'd'), [('M2@a.test',)])
        self.assertEqual(self.lookup(DMARC_REPORT, 'other'), [])
        self.db.execute("UPDATE mailboxes SET status='disabled'")
        self.assertEqual(self.lookup(DMARC_REPORT, 'd'), [])

    def test_stack_waits_for_migrations_and_indexes_existing_data_once(self):
        with tempfile.TemporaryDirectory() as root:
            folder = Path(root)
            database = folder / "blue-mail.db"
            self.db.executescript("""
                DROP INDEX idx_mailboxes_address_lower_domain;
                DROP INDEX idx_aliases_source_lower_domain;
                CREATE INDEX idx_mailboxes_active_address_lower ON mailboxes(lower(address)) WHERE status='active';
                CREATE INDEX idx_aliases_enabled_source_lower ON aliases(lower(source)) WHERE enabled=1;
                DROP INDEX idx_domain_collections_target_mailbox;
                DROP INDEX idx_mailboxes_active_dmarc;
                INSERT INTO domain_collections SELECT 'src'||id, '2' FROM mailboxes;
            """)
            disk = sqlite3.connect(database)
            self.addCleanup(disk.close)
            self.db.backup(disk)
            # Stand in for the API readiness probe. The SQLite client and maps are real.
            probe = folder / "curl"
            probe.write_text("#!/bin/sh\necho check >> probes\ntest -e ready\n")
            probe.chmod(0o755)
            pause = folder / "sleep"
            pause.write_text("#!/bin/sh\ntouch ready\n")
            pause.chmod(0o755)
            env = dict(os.environ, BLUE_MAIL_DB_PATH=str(database),
                       PATH=root + os.pathsep + os.environ["PATH"])

            def run(driver):
                subprocess.run(["sh", DEPLOY / "rspamd/prepare-mail-lookups.sh", INDEX_FILE],
                               cwd=root, env=dict(env, BLUE_MAIL_DB_DRIVER=driver),
                               check=True, timeout=10)

            run("postgres")
            self.assertFalse((folder / "probes").exists())
            run("sqlite")
            self.assertEqual((folder / "probes").read_text().splitlines(), ["check", "check"])
            self.assertEqual(disk.execute("""SELECT name FROM sqlite_schema WHERE type='index' AND name IN
                ('idx_mailboxes_active_address_lower','idx_aliases_enabled_source_lower')""").fetchall(), [])
            revision = disk.execute("PRAGMA schema_version").fetchone()
            run("sqlite")
            self.assertEqual(disk.execute("PRAGMA schema_version").fetchone(), revision)
            self.db = disk
            self.assertEqual(self.lookup(PASSWORD, "m5000@A.TEST"), [("M5000@a.test", "hash")])
            self.assertEqual(self.lookup(ALIASES, "unknown@a.test"), [("M1@a.test",)])
            self.assertEqual(self.lookup(MAILBOX_TARGET, "5000"), [])
            self.assertEqual(self.lookup(DMARC_REPORT, "d"), [("M1@a.test",)])

    def test_active_password_only(self):
        self.assertEqual(self.lookup(PASSWORD, "m5000@A.TEST"), [("M5000@a.test", "hash")])
        self.db.execute("UPDATE mailboxes SET status='disabled' WHERE id='5000'")
        self.assertEqual(self.lookup(PASSWORD, "m5000@a.test"), [])

    def test_collection_target_guards_use_bounded_lookups(self):
        self.db.executescript("""
            INSERT INTO domains SELECT 'src'||id, 'src'||id||'.test', 'active' FROM mailboxes;
            INSERT INTO domain_collections SELECT 'src'||id, '2' FROM mailboxes;
        """)
        # Many source domains can share a mailbox. A miss must not visit all of them.
        self.assertEqual(self.lookup(ALIAS_TARGETS, "M5000@a.test"), [(0,)])
        self.assertEqual(self.lookup(MAILBOX_TARGET, "5000"), [])
        self.assertEqual(self.lookup(MAILBOX_TARGET, "2"), [(1,)])
        self.db.execute("UPDATE domain_collections SET target_mailbox_id='5000' WHERE domain_id='src5000'")
        self.assertEqual(self.lookup(ALIAS_TARGETS, "M5000@a.test"), [(1,)])
        self.assertEqual(self.lookup(MAILBOX_TARGET, "5000"), [(1,)])
        self.assertEqual(self.db.execute(ALIAS_TARGETS, {"value": "M2@a.test"}).fetchall(), [(4999,)])


if __name__ == "__main__":
    unittest.main()
