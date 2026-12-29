"""Exercise the DKIM exporter shared by the stack and all-in-one images."""
import base64
import fcntl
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

    def test_waiting_sync_reads_rotations_and_disables_after_lock(self):
        lock = os.open(self.keys, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, lock)
        fcntl.flock(lock, fcntl.LOCK_EX)
        with subprocess.Popen(['sh', SCRIPT, '--once'], env=self.env,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
            try:
                with self.assertRaises(subprocess.TimeoutExpired):
                    proc.wait(timeout=0.4)
                self.db.execute("UPDATE domains SET dkim_private_key='Yw==' WHERE name='a.test'")
                self.db.execute("UPDATE domains SET status='disabled' WHERE name='b.test'")
                self.db.commit()
            finally:
                fcntl.flock(lock, fcntl.LOCK_UN)
            output, err = proc.communicate(timeout=8)
            self.assertEqual(proc.returncode, 0, err)
            self.assertFalse(output)
        self.assertEqual(self.a.read_bytes(), b'c')
        self.assertEqual(list(self.keys.iterdir()), [self.a])

    def test_replaced_key_directory_is_never_updated_under_an_old_lock(self):
        self.db.execute("UPDATE domains SET dkim_private_key='Yw==' WHERE name='a.test'")
        self.db.execute("UPDATE domains SET status='disabled' WHERE name='b.test'")
        self.db.commit()
        stub = self.keys.parent / 'flock'
        stub.write_text('''#!/bin/sh
set -eu
/usr/bin/flock "$@"
dir=$BLUE_MAIL_RSPAMD_DKIM_DIR
mv "$dir" "$dir.old"
mkdir "$dir"
printf current > "$dir/current.key"
''')
        stub.chmod(0o755)
        self.env['PATH'] = str(stub.parent) + os.pathsep + self.env['PATH']
        self.sync(ok=False)
        self.assertEqual([path.name for path in self.keys.iterdir()], ['current.key'])
        self.assertEqual((self.keys / 'current.key').read_bytes(), b'current')
        previous = self.keys.with_suffix('.old')
        self.assertEqual((previous / self.a.name).read_bytes(), b'a')
        self.assertEqual((previous / self.b.name).read_bytes(), b'b')

    def test_read_or_decode_error_preserves_keys(self):
        self.db.execute("UPDATE domains SET dkim_private_key='!!' WHERE name='a.test'")
        self.sync(ok=False)
        self.assertEqual(self.a.read_bytes(), b'a')
        self.db.execute('DROP TABLE domains')
        self.sync(ok=False)
        self.assertEqual(set(self.keys.iterdir()), {self.a, self.b})
        self.assertEqual(self.b.read_bytes(), b'b')

    def test_late_invalid_row_prevents_rotation_and_cleanup(self):
        self.db.execute("UPDATE domains SET dkim_private_key='Yw==' WHERE name='a.test'")
        self.db.execute("UPDATE domains SET status='disabled' WHERE name='b.test'")
        self.db.execute("INSERT INTO domains VALUES ('c.test', 's', '!!', 'active')")
        self.sync(ok=False)
        self.assertEqual(self.a.read_bytes(), b'a')
        self.assertEqual(self.b.read_bytes(), b'b')
        self.db.execute("UPDATE domains SET dkim_private_key='Yw==', dkim_selector='../bad' WHERE name='c.test'")
        self.sync(ok=False)
        self.assertEqual(set(self.keys.iterdir()), {self.a, self.b})
        self.assertEqual(self.a.read_bytes(), b'a')

    def test_unpublishable_filename_prevents_partial_rotation(self):
        self.db.execute("UPDATE domains SET dkim_private_key='Yw==' WHERE name='a.test'")
        self.db.execute("UPDATE domains SET status='disabled' WHERE name='b.test'")
        # Four legal DNS labels can still exceed NAME_MAX with the selector suffix.
        domain = '.'.join(['a' * 62] * 4)
        self.db.execute("INSERT INTO domains VALUES (?, '', 'eA==', 'active')", (domain,))
        self.sync(ok=False)
        self.assertEqual(self.a.read_bytes(), b'a')
        self.assertEqual(self.b.read_bytes(), b'b')
        self.assertEqual(set(self.keys.iterdir()), {self.a, self.b})
        self.db.execute("UPDATE domains SET name='blocked.test' WHERE name=?", (domain,))
        blocked = self.keys / 'blocked.test.blue-mail.key'
        blocked.mkdir()
        self.sync(ok=False)
        self.assertEqual(self.a.read_bytes(), b'a')
        self.assertEqual(self.b.read_bytes(), b'b')
        self.assertTrue(blocked.is_dir())

    def test_replaces_links_without_changing_external_permissions(self):
        external = self.keys.parent / 'other'
        external.write_bytes(b'a')
        external.chmod(0o600)
        self.a.unlink()
        self.a.hardlink_to(external)
        self.b.unlink()
        self.b.symlink_to(external)
        self.sync()
        self.assertFalse(self.a.samefile(external))
        self.assertFalse(self.b.is_symlink())
        self.assertEqual(self.b.read_bytes(), b'b')
        self.assertEqual(external.read_bytes(), b'a')
        self.assertEqual(external.stat().st_mode & 0o777, 0o600)

    def test_batch_reuses_files_without_external_encoders(self):
        self.db.executemany("INSERT INTO domains VALUES (?, '', 'eA==', 'active')",
                            [(f'site{i}.test',) for i in range(200)])
        self.sync()
        before = {p.name: (p.stat().st_ino, p.stat().st_mtime_ns) for p in self.keys.iterdir()}
        self.assertEqual(len(before), 202)
        # An external base64 call per unchanged domain would fail here.
        stub = self.keys.parent / 'base64'
        stub.write_text('#!/bin/sh\nexit 1\n')
        stub.chmod(0o755)
        self.env['PATH'] = str(stub.parent) + os.pathsep + self.env['PATH']
        self.sync()
        self.assertEqual(before, {p.name: (p.stat().st_ino, p.stat().st_mtime_ns)
                                  for p in self.keys.iterdir()})


if __name__ == '__main__':
    unittest.main()
