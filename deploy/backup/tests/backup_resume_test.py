#!/usr/bin/env python3
"""Exercise the cold-backup lifecycle with local files and simulated Docker."""

import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest import mock


TOOLS = Path(__file__).resolve().parents[1]


class BackupResumeTest(unittest.TestCase):
    def setUp(self):
        spec = importlib.util.spec_from_file_location(
            "cold_backup_resume_test", TOOLS / "blue-mail-backup.py")
        self.backup = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.backup)
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.app = self.root / "app"
        self.app.mkdir()
        self.output = self.root / "backups"
        (self.app / ".env").write_text("# local fixture\n")
        (self.app / "docker-compose.yml").write_text("# local fixture\n")
        mounts = []
        for name, target in (("data", "/data"), ("mail", "/var/mail/vhosts"),
                             ("dkim", "/var/lib/rspamd/dkim")):
            path = self.app / name
            path.mkdir()
            mounts.append({"Type": "bind", "Source": str(path), "Destination": target})
        (self.app / "data/redis").mkdir()
        (self.app / "data/blue-mail.db").write_bytes(b"database-before-resume")
        (self.app / "mail/message").write_bytes(b"mail-before-resume")
        self.service = {"volumes": [
            {"type": "bind", "source": m["Source"], "target": m["Destination"]}
            for m in mounts
        ]}
        self.config = {"services": {"blue-mail": self.service}}
        self.source = {"Image": "sha256:" + "1" * 64, "Mounts": mounts,
                       "Config": {"Image": "blue-mail:test", "Env": []}}
        self.running = True
        self.starts = 0
        self.config_reads = 0
        self.events = []
        self.hashes = []
        self.failure = None
        self.real_sha = self.backup.sha
        self.real_verify = self.backup.verify

    def inspect(self, container):
        self.assertEqual(container, "backup-resume-test")
        return {**self.source, "State": {"Running": self.running, "ExitCode": 0}}

    def docker_run(self, args, **kwargs):
        self.assertEqual(args[0], "docker")
        if args[1:3] == ["image", "inspect"]:
            return "[{}]"
        if args[-3:] == ["config", "--format", "json"]:
            self.config_reads += 1
            if self.config_reads == 2:
                self.assertFalse(self.running)
                self.events.append("source-checked")
                if self.failure == "source-check":
                    raise self.backup.Failure("source check failed")
            return json.dumps(self.config)
        if args[1] == "exec" and args[-1] in ("dir", "appendonly"):
            return {"dir": "dir\n/data/redis", "appendonly": "appendonly\nyes"}[args[-1]]
        if args[1] == "stop":
            self.running = False
            self.events.append("stop")
            return ""
        if args[1] == "cp":
            self.assertFalse(self.running)
            Path(args[-1]).mkdir()
            return ""
        if args[1] == "start":
            self.starts += 1
            self.events.append("start")
            if self.failure == "start" and self.starts == 1:
                raise self.backup.Failure("start failed")
            self.running = self.failure != "not-running"
            (self.app / "data/blue-mail.db").write_bytes(b"database-after-resume")
            (self.app / "mail/message").write_bytes(b"mail-after-resume")
            return ""
        self.fail(f"unexpected simulated Docker command: {args}")

    def worker(self, image, mounts, script):
        self.assertFalse(self.running)
        mount = mounts[mounts.index("--mount") + 1]
        snapshot = Path(mount.removeprefix("type=bind,source=").removesuffix(",target=/snapshot"))
        (snapshot / "blue-mail.db").write_bytes((self.app / "data/blue-mail.db").read_bytes())
        (snapshot / "redis-dump.rdb").write_bytes(b"redis-snapshot")
        (snapshot / "redis-keyspace.txt").write_text("local fixture\n")
        (snapshot / "redis-work").mkdir()

    def sha(self, path):
        self.hashes.append((path.name, self.running, path.stat().st_size))
        self.events.append("hash")
        if self.failure == "hash" and path.name == "runtime.tar.gz":
            raise self.backup.Failure("hash failed")
        return self.real_sha(path)

    def verify(self, path):
        self.events.append("verify")
        # The set must remain unpublished until its real checksum verification.
        self.assertTrue(path.name.startswith(".incomplete-"))
        self.assertFalse(list(self.output.glob("20*")))
        if self.failure == "verify":
            with (path / "runtime.tar.gz").open("ab") as stream:
                stream.write(b"changed-after-hashing")
        return self.real_verify(path)

    def make_backup(self):
        with contextlib.ExitStack() as stack:
            real_flock = self.backup.fcntl.flock

            def flock(file, operation):
                # The CLI normally holds this lock until process exit.
                stack.callback(file.close)
                return real_flock(file, operation)

            stack.enter_context(mock.patch.object(self.backup.fcntl, "flock", flock))
            stack.enter_context(mock.patch.dict(os.environ, {
                "CONTAINER": "backup-resume-test", "KEEP_DAYS": "14"}, clear=True))
            stack.enter_context(mock.patch.object(self.backup, "run", self.docker_run))
            for name in ("inspect", "worker", "sha", "verify"):
                stack.enter_context(mock.patch.object(self.backup, name, getattr(self, name)))
            stack.enter_context(mock.patch.object(self.backup, "check_config", return_value=self.service))
            stack.enter_context(mock.patch.object(self.backup, "image_identity", return_value={"version": 1}))
            stack.enter_context(contextlib.redirect_stdout(io.StringIO()))
            self.backup.backup(self.app, self.output)

    def assert_no_set(self):
        self.assertEqual([p.name for p in self.output.iterdir()], [".backup.lock"])

    def test_source_resumes_before_archive_hashing_and_verification(self):
        self.make_backup()
        self.assertEqual(self.starts, 1)
        self.assertTrue(self.running)
        self.assertLess(self.events.index("source-checked"), self.events.index("start"))
        self.assertLess(self.events.index("start"), self.events.index("hash"))
        archive_hashes = [(running, size) for name, running, size in self.hashes if name == "runtime.tar.gz"]
        self.assertEqual(len(archive_hashes), 2)
        self.assertEqual(sum(size for running, size in archive_hashes if not running), 0)
        self.assertTrue(all(running for _, running, _ in self.hashes))
        target, = self.output.glob("20*")
        manifest = self.real_verify(target)
        self.assertEqual(manifest["format"], 2)
        with tarfile.open(target / "runtime.tar.gz") as archive:
            for name, expected in (("data/blue-mail.db", b"database-before-resume"),
                                   ("mail/message", b"mail-before-resume"),
                                   ("data/redis/dump.rdb", b"redis-snapshot")):
                self.assertEqual(archive.extractfile("root/" + name).read(), expected)
        self.assertFalse(list(self.output.glob(".incomplete-*")))

    def test_checksum_failure_keeps_source_running_and_removes_incomplete_set(self):
        for failure, message in (("hash", "hash failed"), ("verify", "SHA256 mismatch")):
            with self.subTest(failure=failure):
                self.failure = failure
                self.starts = 0
                self.config_reads = 0
                self.hashes.clear()
                with self.assertRaisesRegex(self.backup.Failure, message):
                    self.make_backup()
                self.assertTrue(self.running)
                self.assertEqual(self.starts, 1)
                self.assertTrue(all(running for _, running, _ in self.hashes))
                self.assert_no_set()

    def test_resume_failure_does_not_hash_or_publish_and_retries_cleanup(self):
        self.failure = "start"
        with self.assertRaisesRegex(self.backup.Failure, "start failed"):
            self.make_backup()
        self.assertTrue(self.running)
        self.assertEqual(self.starts, 2)
        self.assertEqual(self.hashes, [])
        self.assert_no_set()

    def test_nonrunning_source_does_not_hash_or_publish(self):
        self.failure = "not-running"
        with self.assertRaisesRegex(self.backup.Failure, "source did not resume"):
            self.make_backup()
        self.assertFalse(self.running)
        self.assertEqual(self.hashes, [])
        self.assert_no_set()

    def test_source_check_failure_resumes_source_without_hashing_or_publishing(self):
        self.failure = "source-check"
        with self.assertRaisesRegex(self.backup.Failure, "source check failed"):
            self.make_backup()
        self.assertTrue(self.running)
        self.assertEqual(self.starts, 1)
        self.assertEqual(self.hashes, [])
        self.assert_no_set()


if __name__ == "__main__":
    unittest.main()
