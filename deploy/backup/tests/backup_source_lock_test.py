#!/usr/bin/env python3
"""Check source locking across independent cold-backup processes."""

import importlib.util
import os
from pathlib import Path
import select
import subprocess
import sys
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).resolve().parents[1] / "blue-mail-backup.py"
HOLDER = r'''
import importlib.util, os, sys
from pathlib import Path
from unittest import mock
spec = importlib.util.spec_from_file_location('source_lock_holder', sys.argv[1])
backup = importlib.util.module_from_spec(spec)
spec.loader.exec_module(backup)
backup.SOURCE_LOCK_DIR = Path(sys.argv[2])
os.environ['CONTAINER'] = 'source-alias'
os.environ['KEEP_DAYS'] = '14'
def hold(*args):
    print('entered', flush=True)
    sys.stdin.readline()
with mock.patch.object(backup, 'inspect', return_value={'Id': sys.argv[3]}), \
     mock.patch.object(backup, '_backup_source', side_effect=hold):
    backup.backup(sys.argv[4], sys.argv[5])
'''


class BackupSourceLockTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.app = self.root / "app"
        self.app.mkdir()
        (self.app / ".env").write_text("# local fixture\n")
        spec = importlib.util.spec_from_file_location("source_lock_test", SCRIPT)
        self.backup = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.backup)
        self.backup.SOURCE_LOCK_DIR = self.root / "locks"
        self.source = "1" * 64
        patcher = mock.patch.dict(os.environ, {"CONTAINER": "other-alias", "KEEP_DAYS": "14"})
        patcher.start()
        self.addCleanup(patcher.stop)

    def holder(self):
        process = subprocess.Popen(
            [sys.executable, "-B", "-c", HOLDER, str(SCRIPT),
             str(self.backup.SOURCE_LOCK_DIR), self.source, str(self.app),
             str(self.root / "holder-output")],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True,
        )

        def cleanup():
            if process.poll() is None:
                process.kill()
            process.communicate(timeout=5)

        self.addCleanup(cleanup)
        ready, _, _ = select.select([process.stdout], [], [], 5)
        self.assertTrue(ready, "source lock holder did not start")
        self.assertEqual(process.stdout.readline().strip(), "entered")
        return process

    def invoke(self, output, source=None, failure=None):
        with mock.patch.object(self.backup, "inspect", return_value={"Id": source or self.source}), \
             mock.patch.object(self.backup, "_backup_source", side_effect=failure) as collect:
            self.backup.backup(self.app, self.root / output)
            collect.assert_called_once_with(self.app, self.root / output, 14, source or self.source)

    def test_aliases_and_different_outputs_share_one_source_lock(self):
        holder = self.holder()
        with self.assertRaisesRegex(self.backup.Failure, "another backup is running for this source container"):
            self.invoke("contender-output")
        self.assertTrue((self.root / "contender-output/.backup.lock").exists())
        self.assertIsNone(holder.poll())
        # An independent source can collect while the first source is held.
        self.invoke("other-source-output", source="2" * 64)
        holder.communicate("resume\n", timeout=5)
        self.assertEqual(holder.returncode, 0)
        self.invoke("after-resume-output")

    def test_process_exit_releases_source_lock(self):
        holder = self.holder()
        holder.kill()
        holder.communicate(timeout=5)
        self.invoke("after-exit-output")

    def test_collection_failure_releases_source_lock(self):
        with self.assertRaisesRegex(self.backup.Failure, "local collection failed"):
            self.invoke("failed-output", failure=self.backup.Failure("local collection failed"))
        self.invoke("retry-output")


if __name__ == "__main__":
    unittest.main()
