#!/usr/bin/env python3
"""Exercise the restore worker AOF wait phase with local command stubs."""

import importlib.util
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock


class RedisRewriteWaitTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        path = Path(__file__).resolve().parents[1] / "blue-mail-backup.py"
        spec = importlib.util.spec_from_file_location("cold_backup_redis_wait_test", path)
        backup = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(backup)
        cls.backup = backup
        _, marker, phase = backup.RESTORE_WORKER.partition(
            "# Enabling AOF starts the initial rewrite; wait for a complete manifest/base.\n"
        )
        if not marker:
            raise AssertionError("restore worker AOF phase is missing")
        cls.phase, marker, _ = phase.partition("\nfingerprint check\n")
        if not marker:
            raise AssertionError("restore worker must verify the completed rewrite")

    def run_phase(self, busy_reads, pending="running", terminal="ok"):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "state").write_text("0\n")
            redis = root / "redis-cli"
            redis.write_text(r'''#!/bin/sh
set -eu
if test "$*" = '-p 16379 config set appendonly yes'; then
 printf 'OK\n'
 exit 0
fi
test "$*" = '-p 16379 info persistence'
read -r count < "$REDIS_WAIT_TEST_DIR/state"
count=$((count+1))
printf '%s\n' "$count" > "$REDIS_WAIT_TEST_DIR/state"
progress=0
scheduled=0
if test "$count" -le "$REDIS_WAIT_TEST_BUSY_READS"; then
 if test "$REDIS_WAIT_TEST_PENDING" = running; then progress=1; else scheduled=1; fi
fi
printf 'aof_rewrite_in_progress:%s\r\naof_rewrite_scheduled:%s\r\naof_last_bgrewrite_status:%s\r\n' "$progress" "$scheduled" "$REDIS_WAIT_TEST_TERMINAL"
''')
            redis.chmod(0o755)
            pause = root / "sleep"
            pause.write_text('''#!/bin/sh
test "$*" = .1 || exit 39
printf 'wait\\n' >> "$REDIS_WAIT_TEST_DIR/waits"
''')
            pause.chmod(0o755)
            result = subprocess.run(
                ["/bin/sh", "-c", "set -eu\n" + self.phase + "\nprintf 'rewrite-complete\\n'\n"],
                env={
                    "PATH": str(root) + ":" + os.defpath,
                    "REDIS_WAIT_TEST_DIR": str(root),
                    "REDIS_WAIT_TEST_BUSY_READS": str(busy_reads),
                    "REDIS_WAIT_TEST_PENDING": pending,
                    "REDIS_WAIT_TEST_TERMINAL": terminal,
                },
                text=True, capture_output=True, check=False, timeout=15,
            )
            waits = root / "waits"
            return result, int((root / "state").read_text()), (
                len(waits.read_text().splitlines()) if waits.exists() else 0
            )

    def test_normal_rewrite_can_finish_after_three_hundred_checks(self):
        for pending in ("running", "scheduled"):
            with self.subTest(pending=pending):
                result, reads, waits = self.run_phase(350, pending=pending)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("rewrite-complete", result.stdout)
                self.assertEqual((reads, waits), (351, 350))

    def test_completed_rewrite_does_not_wait(self):
        result, reads, waits = self.run_phase(0)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((reads, waits), (1, 0))

    def test_failed_rewrite_reports_failure_when_no_work_remains(self):
        result, reads, waits = self.run_phase(4, terminal="err")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Redis AOF rewrite failed", result.stderr)
        self.assertNotIn("rewrite-complete", result.stdout)
        self.assertEqual((reads, waits), (5, 4))

    def test_worker_timeout_still_removes_its_container(self):
        failure = subprocess.TimeoutExpired("docker", 180)
        with mock.patch.object(self.backup.subprocess, "run") as run:
            run.side_effect = [failure, subprocess.CompletedProcess([], 0)]
            with self.assertRaisesRegex(self.backup.Failure, "TimeoutExpired"):
                self.backup.worker("test-image", [], self.backup.RESTORE_WORKER)
        first, cleanup = run.call_args_list
        self.assertEqual(first.kwargs["timeout"], 180)
        self.assertEqual(first.kwargs["input"], self.backup.RESTORE_WORKER)
        name = first.args[0][first.args[0].index("--name") + 1]
        self.assertEqual(cleanup.args[0], ["docker", "rm", "-f", name])
        self.assertEqual(cleanup.kwargs["timeout"], 30)


if __name__ == "__main__":
    unittest.main()
