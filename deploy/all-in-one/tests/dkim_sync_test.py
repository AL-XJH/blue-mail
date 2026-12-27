"""Exercise the DKIM exporter shared by the stack and all-in-one images."""
import base64
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[2] / 'rspamd/sync-dkim.sh'


class DKIMSyncTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.keys = root / 'keys'
        self.env = dict(os.environ, BLUE_MAIL_DB_PATH=str(root / 'domains.db'),
                        BLUE_MAIL_RSPAMD_DKIM_DIR=str(self.keys), TMPDIR=tmp.name)
        self.db = sqlite3.connect(self.env['BLUE_MAIL_DB_PATH'])
        self.addCleanup(self.db.close)
        self.db.execute('CREATE TABLE domains(name,dkim_selector,dkim_private_key,status)')
        self.db.execute("INSERT INTO domains VALUES ('a.test','','YQ==','active')")
        self.db.execute("INSERT INTO domains VALUES ('b.test','s','Yg==','active')")
        self.sync()
        self.a = self.keys / 'a.test.blue-mail.key'
        self.b = self.keys / 'b.test.s.key'

    def sync(self, ok=True):
        self.db.commit()
        result = subprocess.run(['sh', SCRIPT, '--once'], env=self.env, capture_output=True)
        self.assertEqual(result.returncode == 0, ok, result.stderr)

    def test_only_replace_changed_keys_and_remove_disabled(self):
        self.assertEqual(self.a.read_bytes(), b'a')
        self.a.chmod(0o666)
        before = self.a.stat()
        self.db.execute("UPDATE domains SET dkim_private_key=? WHERE name='b.test'",
                        (base64.b64encode(b'rotated').decode(),))
        self.sync()
        self.assertEqual(self.a.stat().st_ino, before.st_ino)
        self.assertEqual(self.a.stat().st_mtime_ns, before.st_mtime_ns)
        self.assertEqual(self.a.stat().st_mode & 0o777, 0o640)
        self.assertEqual(self.b.read_bytes(), b'rotated')
        self.db.execute("UPDATE domains SET status='disabled'")
        self.sync()
        self.assertFalse(list(self.keys.iterdir()))

    def test_read_or_decode_error_preserves_keys(self):
        self.db.execute("UPDATE domains SET dkim_private_key='!!' WHERE name='a.test'")
        self.sync(ok=False)
        self.assertEqual(self.a.read_bytes(), b'a')
        self.db.execute('DROP TABLE domains')
        self.sync(ok=False)
        self.assertEqual(set(self.keys.iterdir()), {self.a, self.b})
        self.assertEqual(self.b.read_bytes(), b'b')


if __name__ == '__main__':
    unittest.main()
