"""Exercise the shipped hostname read stage with an isolated SQLite database."""
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import time
import unittest


ENTRYPOINT = Path(__file__).resolve().parents[1] / "entrypoint.sh"


class PublicHostnameReadTest(unittest.TestCase):
    def prepare_stage(self, root, *, driver="sqlite", hostname="saved.example.test",
                      failures=0, exists=True):
        database = root / "mail.db"
        if exists:
            with sqlite3.connect(database) as db:
                db.execute('CREATE TABLE system_settings ("key" TEXT, value TEXT)')
                if hostname is not None:
                    db.execute("INSERT INTO system_settings VALUES (?, ?)",
                               ("publicHostname", hostname))
        # Execute the actual SQL using SQLite, including its CLI busy timeout.
        client = root / "sqlite3"
        client.write_text('''#!/usr/bin/env python3
import os
from pathlib import Path
import sqlite3
import sys
counter = Path('attempts')
attempt = int(counter.read_text()) + 1 if counter.exists() else 1
counter.write_text(str(attempt))
if attempt <= int(os.environ['SQLITE_FAILURES']):
    print('failed.example.test')
    sys.exit(1)
Path('query-started').touch()
try:
    with sqlite3.connect(sys.argv[-2], timeout=0) as db:
        if '-cmd' in sys.argv:
            command = sys.argv[sys.argv.index('-cmd') + 1]
            assert command.startswith('.timeout ')
            db.execute('PRAGMA busy_timeout=' + str(int(command.split()[1])))
        for row in db.execute(sys.argv[-1]):
            print(row[0])
except sqlite3.Error:
    sys.exit(1)
''')
        client.chmod(0o755)
        sleeper = root / "sleep"
        sleeper.write_text('''#!/usr/bin/env python3
from pathlib import Path
p = Path('sleeps')
p.write_text(str(int(p.read_text()) + 1 if p.exists() else 1))
''')
        sleeper.chmod(0o755)
        source = ENTRYPOINT.read_text()
        stage = source.split("# 域名可能是在后台保存进 DB", 1)[1].split(
            "/usr/local/bin/blue-mail-rspamd-sync-dkim", 1)[0]
        stage = stage[stage.index("\n") + 1:]
        env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"],
                   BLUE_MAIL_DB_DRIVER=driver, BLUE_MAIL_DB_PATH=str(database),
                   BLUE_MAIL_PUBLIC_HOSTNAME="env.example.test",
                   SQLITE_FAILURES=str(failures))
        command = ["sh", "-eu", "-c", stage +
                   '\nprintf \'%s\' "$BLUE_MAIL_PUBLIC_HOSTNAME"\n']
        return command, env

    def run_stage(self, root, **kwargs):
        command, env = self.prepare_stage(root, **kwargs)
        return subprocess.run(command, cwd=root, env=env, capture_output=True,
                              text=True, timeout=10)

    def test_transient_failure_retries_and_uses_saved_hostname(self):
        for driver in ["sqlite", "sqlite3"]:
            for failures in [1, 2]:
                with self.subTest(driver=driver, failures=failures), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp)
                    result = self.run_stage(root, driver=driver, failures=failures)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(result.stdout, "saved.example.test")
                    self.assertEqual(int((root / "attempts").read_text()), failures + 1)
                    self.assertEqual(int((root / "sleeps").read_text()), failures)

    def test_empty_setting_keeps_environment_without_retry(self):
        for hostname in [None, ""]:
            with self.subTest(hostname=hostname), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                result = self.run_stage(root, hostname=hostname)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, "env.example.test")
                self.assertEqual((root / "attempts").read_text(), "1")
                self.assertFalse((root / "sleeps").exists())

    def test_persistent_failure_stops_before_using_old_configuration(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            result = self.run_stage(root, failures=99)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(result.stdout, "")
            self.assertIn("failed to read persisted public hostname", result.stderr)
            self.assertEqual((root / "attempts").read_text(), "3")
            self.assertEqual((root / "sleeps").read_text(), "2")

    def test_missing_database_and_external_drivers_skip_sqlite(self):
        for driver, exists in [("sqlite", False), ("mysql", True), ("postgres", True)]:
            with self.subTest(driver=driver, exists=exists), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                result = self.run_stage(root, driver=driver, exists=exists)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, "env.example.test")
                self.assertFalse((root / "attempts").exists())

    def test_busy_database_waits_then_reads_real_setting(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            command, env = self.prepare_stage(root)
            with sqlite3.connect(root / "mail.db") as writer:
                writer.execute("BEGIN EXCLUSIVE")
                with subprocess.Popen(command, cwd=root, env=env, text=True,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
                    try:
                        deadline = time.monotonic() + 5
                        while not (root / "query-started").exists() and proc.poll() is None and time.monotonic() < deadline:
                            time.sleep(0.01)
                        self.assertTrue((root / "query-started").exists())
                        time.sleep(0.1)
                        self.assertIsNone(proc.poll(), "reader did not wait for the database")
                    finally:
                        writer.rollback()
                        stdout, stderr = proc.communicate(timeout=5)
                self.assertEqual(proc.returncode, 0, stderr)
                self.assertEqual(stdout, "saved.example.test")
                self.assertEqual((root / "attempts").read_text(), "1")


if __name__ == "__main__":
    unittest.main()
