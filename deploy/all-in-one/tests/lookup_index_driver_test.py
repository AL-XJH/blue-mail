"""Run the shipped index preparation for each supported SQLite driver name."""
import os
from pathlib import Path
import shlex
import sqlite3
import subprocess
import tempfile
import unittest


DEPLOY = Path(__file__).resolve().parents[2]
INDEX_FILE = DEPLOY / "rspamd/mail-lookup-indexes.sql"
ENTRYPOINT = DEPLOY / "all-in-one/entrypoint.sh"
PREPARE = DEPLOY / "rspamd/prepare-mail-lookups.sh"


class LookupIndexDriverTest(unittest.TestCase):
    def run_stage(self, stage, driver, root, *, fail=False):
        database = root / "mail.db"
        with sqlite3.connect(database) as db:
            db.executescript("""
                CREATE TABLE IF NOT EXISTS mailboxes(address TEXT, status TEXT);
                CREATE TABLE IF NOT EXISTS aliases(source TEXT, enabled INTEGER);
            """)
        # Use SQLite itself without requiring the sqlite3 command on the host.
        # The shell still chooses the driver and executes the shipped index SQL.
        client = root / "sqlite3"
        client.write_text("#!/usr/bin/env python3\n"
                          "import pathlib, sqlite3, sys\n"
                          "pathlib.Path('called').touch()\n" +
                          ("sys.exit(1)\n" if fail else
                           "with sqlite3.connect(sys.argv[-1]) as db:\n"
                           "    db.executescript(sys.stdin.read())\n"))
        client.chmod(0o755)
        for name in ["curl", "sleep"]:
            stub = root / name
            stub.write_text("#!/bin/sh\nexit 0\n")
            stub.chmod(0o755)
        env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"],
                   BLUE_MAIL_DB_DRIVER=driver, BLUE_MAIL_DB_PATH=str(database))
        if stage == "container":
            source = ENTRYPOINT.read_text()
            block = source.split("# 等 API 完成建表并退出后", 1)[1].split(
                "# 域名可能是在后台保存进 DB", 1)[0]
            block = block[block.index("\n") + 1:]
            block = block.replace("/usr/local/share/blue-mail/mail-lookup-indexes.sql",
                                  shlex.quote(str(INDEX_FILE)))
            command = ["sh", "-eu", "-c", block]
        else:
            command = ["sh", str(PREPARE), str(INDEX_FILE)]
        return subprocess.run(command, cwd=root, env=env, capture_output=True,
                              text=True, timeout=10)

    def test_sqlite_driver_names_prepare_real_indexes(self):
        for stage in ["container", "separate"]:
            for driver in ["sqlite", "sqlite3"]:
                with self.subTest(stage=stage, driver=driver), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    result = self.run_stage(stage, driver, root)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    with sqlite3.connect(root / "mail.db") as db:
                        indexes = {row[0] for row in db.execute(
                            "SELECT name FROM sqlite_master WHERE type='index'")}
                        self.assertEqual(indexes, {"idx_mailboxes_active_address_lower",
                                                   "idx_aliases_enabled_source_lower"})
                        plans = [db.execute(query).fetchall() for query in [
                            "EXPLAIN QUERY PLAN SELECT address FROM mailboxes "
                            "WHERE status='active' AND lower(address)='user@example.test'",
                            "EXPLAIN QUERY PLAN SELECT source FROM aliases "
                            "WHERE enabled=1 AND lower(source)='team@example.test'",
                        ]]
                        self.assertTrue(all("USING INDEX" in str(plan) for plan in plans))
                        revision = db.execute("PRAGMA schema_version").fetchone()
                    again = self.run_stage(stage, driver, root)
                    self.assertEqual(again.returncode, 0, again.stderr)
                    with sqlite3.connect(root / "mail.db") as db:
                        self.assertEqual(db.execute("PRAGMA schema_version").fetchone(), revision)

    def test_external_drivers_skip_sqlite(self):
        for stage in ["container", "separate"]:
            for driver in ["postgres", "mysql"]:
                with self.subTest(stage=stage, driver=driver), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    result = self.run_stage(stage, driver, root)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertFalse((root / "called").exists())

    def test_failed_index_creation_preserves_startup_behavior(self):
        for stage in ["container", "separate"]:
            with self.subTest(stage=stage), tempfile.TemporaryDirectory() as tmp:
                result = self.run_stage(stage, "sqlite3", Path(tmp), fail=True)
                self.assertEqual(result.returncode, 0 if stage == "container" else 1)
                self.assertIn("failed to prepare", result.stderr)


if __name__ == "__main__":
    unittest.main()
