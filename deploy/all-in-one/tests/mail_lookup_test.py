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


ALIASES = query("postfix/sqlite-aliases.cf", "query = ").replace("'%s'", ":address")
PASSWORD = query("dovecot/dovecot.conf", "query = ").replace("'%{user}'", ":address")


class MailLookupTest(unittest.TestCase):
    def setUp(self):
        self.db = sqlite3.connect(":memory:")
        self.addCleanup(self.db.close)
        self.db.executescript("""
            CREATE TABLE users(id TEXT PRIMARY KEY, disabled INTEGER);
            CREATE TABLE domains(id TEXT PRIMARY KEY, name TEXT UNIQUE, status TEXT);
            CREATE TABLE domain_collections(domain_id TEXT PRIMARY KEY, target_mailbox_id TEXT);
            CREATE TABLE mailboxes(id TEXT PRIMARY KEY, user_id TEXT, domain_id TEXT,
                                   address TEXT UNIQUE, status TEXT, password_hash TEXT);
            CREATE TABLE aliases(source TEXT UNIQUE, destination TEXT, enabled INTEGER);
            INSERT INTO users VALUES ('u', 0);
            INSERT INTO domains VALUES ('d', 'a.test', 'active');
            INSERT INTO domain_collections VALUES ('d', '1');
            WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<5000)
              INSERT INTO mailboxes SELECT i, 'u', 'd', 'M'||i||'@a.test', 'active', 'hash' FROM seq;
            INSERT INTO aliases SELECT 'Sales'||id||'@a.test', address, 1 FROM mailboxes;
            INSERT INTO aliases VALUES ('Sales3+VIP@a.test', 'M2@a.test', 1);
        """)
        self.db.executescript(INDEXES)
        self.db.executescript(INDEXES)  # container restart

    def lookup(self, sql, address):
        # A full scan of either table exceeds this SQLite VM instruction budget.
        self.db.set_progress_handler(lambda: 1, 5000)
        try:
            return self.db.execute(sql, {"address": address}).fetchall()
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

    def test_stack_waits_for_migrations_and_indexes_existing_data_once(self):
        with tempfile.TemporaryDirectory() as root:
            folder = Path(root)
            database = folder / "blue-mail.db"
            self.db.executescript("""
                DROP INDEX idx_mailboxes_active_address_lower;
                DROP INDEX idx_aliases_enabled_source_lower;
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
            revision = disk.execute("PRAGMA schema_version").fetchone()
            run("sqlite")
            self.assertEqual(disk.execute("PRAGMA schema_version").fetchone(), revision)
            self.db = disk
            self.assertEqual(self.lookup(PASSWORD, "m5000@A.TEST"), [("M5000@a.test", "hash")])
            self.assertEqual(self.lookup(ALIASES, "unknown@a.test"), [("M1@a.test",)])

    def test_active_password_only(self):
        self.assertEqual(self.lookup(PASSWORD, "m5000@A.TEST"), [("M5000@a.test", "hash")])
        self.db.execute("UPDATE mailboxes SET status='disabled' WHERE id='5000'")
        self.assertEqual(self.lookup(PASSWORD, "m5000@a.test"), [])


if __name__ == "__main__":
    unittest.main()
