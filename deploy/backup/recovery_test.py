#!/usr/bin/env python3
"""Round-trip actual Compose files and recovery sets without a Docker daemon."""
import csv
import datetime as dt
import fcntl
import gzip
import importlib.util
import io
import json
import os
from pathlib import Path
import shlex
import shutil
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("recovery", HERE / "blue-mail-backup.py")
recovery = importlib.util.module_from_spec(spec)
spec.loader.exec_module(recovery)


@unittest.skipUnless(all(shutil.which(name) for name in ("redis-server", "redis-cli", "redis-check-rdb")),
                     "Redis tools required for the real snapshot worker")
class RedisSnapshotTest(unittest.TestCase):
    def test_worker_requires_active_aof_and_complete_final_command(self):
        # Respect isolated test scratch space. Keep the short fallback for
        # Linux Unix socket paths (107 bytes plus the terminating NUL).
        scratch = Path(tempfile.gettempdir())
        if len(os.fsencode(scratch / "tmpXXXXXXXX/truncated/redis.sock")) > 107:
            scratch = Path("/tmp")
        with tempfile.TemporaryDirectory(dir=scratch) as temp:
            root = Path(temp)
            config = root / "redis.conf"
            config.write_text('appendonly yes\nappenddirname "appendonly"\nsave ""\n')
            source = root / "data/redis/appendonly"
            source.mkdir(parents=True)
            manifest = source / "appendonly.aof.manifest"
            manifest.write_text("file appendonly.aof.1.incr.aof seq 1 type i\n")
            segment = source / "appendonly.aof.1.incr.aof"
            commands = (b"*3\r\n$3\r\nSET\r\n$1\r\na\r\n$5\r\nfirst\r\n"
                        b"*3\r\n$3\r\nSET\r\n$1\r\nb\r\n$4\r\nlast\r\n")
            for case in ("complete", "truncated", "comments", "history", "missing"):
                with self.subTest(case=case):
                    output = root / case
                    output.mkdir()
                    if case == "comments":
                        manifest.write_text("# no active segment\n")
                    elif case == "history":
                        manifest.write_text("file appendonly.aof.1.incr.aof seq 1 type h\n")
                    elif case == "missing":
                        manifest.unlink()
                    segment.write_bytes(commands[:-5] if case == "truncated" else commands)
                    before = {p.name: p.read_bytes() for p in source.iterdir()}
                    result = subprocess.run(["sh", "-eu", "-c", recovery.REDIS_SNAPSHOT, "sh",
                                             root / "data", output, config], capture_output=True, timeout=15)
                    self.assertEqual(before, {p.name: p.read_bytes() for p in source.iterdir()})
                    dump = output / "redis-dump.rdb"
                    if case == "complete":
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn("db0:keys=2,", (output / "redis-keyspace.txt").read_text())
                        self.assertTrue(dump.stat().st_size)
                    else:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertFalse(dump.exists())


class ImageExportTest(unittest.TestCase):
    def test_restore_exports_local_image_once_only_when_config_proof_is_needed(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            blob = b'{"architecture":"amd64","os":"linux","rootfs":{}}'
            digest = recovery.hashlib.sha256(blob).hexdigest()
            config = "blobs/sha256/" + digest
            archive = root / "image.tar"
            with tarfile.open(archive, "w") as tar:
                for name, body in ((config, blob), ("layer.tar", bytes(8 * 1024 * 1024)),
                                   ("manifest.json", json.dumps([{"Config": config}]).encode())):
                    info = tarfile.TarInfo(name)
                    info.size = len(body)
                    tar.addfile(info, io.BytesIO(body))
            docker = root / "docker"
            docker.write_text('''#!/bin/sh
set -eu
case "$1 $2 $3" in
    "image inspect fixture") cat "$FIXTURE/inspect.json" ;;
    "image save local-id") echo saved >> "$FIXTURE/exports"; cat "$FIXTURE/image.tar" ;;
    *) exit 1 ;;
esac
''')
            docker.chmod(0o700)
            platform = {"Architecture": "amd64", "Os": "linux", "Variant": ""}
            local = dict(platform, Id="local-id", RepoDigests=[])
            identity = dict(version=1, repo_digests=[], platform=platform, config_digest="sha256:" + digest)
            other = "sha256:" + "b" * 64
            exports = root / "exports"
            with mock.patch.dict(os.environ, FIXTURE=temp, PATH=temp + os.pathsep + os.environ["PATH"]):
                for case, image, expected, count, error in (
                        ("local", local, identity, 1, None),
                        ("retagged", dict(local, RepoDigests=["fixture@" + other]), identity, 1, None),
                        ("mismatch", local, dict(identity, config_digest=other), 1, "config digest mismatch"),
                        ("platform", local, dict(identity, platform={}), 0, "platform changed"),
                        ("registry", local, dict(identity, repo_digests=[other]), 0, "registry digest mismatch")):
                    with self.subTest(case=case):
                        exports.write_text("")
                        recovery.dump(root / "inspect.json", [image])
                        manifest = {"image": "fixture", "image_identity": expected}
                        if error:
                            with self.assertRaisesRegex(recovery.Failure, error):
                                recovery.recovery_image(manifest)
                        else:
                            self.assertEqual(recovery.recovery_image(manifest), "local-id")
                        self.assertEqual(len(exports.read_text().splitlines()), count)


class RecoveryTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if not shutil.which("docker") or subprocess.run(
                ["docker", "compose", "version"], capture_output=True).returncode:
            raise unittest.SkipTest("Docker Compose plugin required")

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        root = Path(temp.name)
        self.app, self.sets, self.dest = root / "source", root / "sets", root / "restored"
        self.spool = root / "spool"
        self.spool.mkdir()
        for name in ("data/redis", "mail/cur", "dkim", "logos"):
            (self.app / name).mkdir(parents=True)
        self.redis_config = {"dir": "/data/redis", "appendonly": "yes",
                             "appenddirname": "appendonly", "appendfilename": "appendonly.aof"}
        self.manifest = self.seed_redis(self.app / "data/redis")
        (self.app / ".env").touch()
        self.compose = self.app / "docker-compose.yml"
        shutil.copyfile(HERE.parent / "docker-compose.yml", self.compose)
        self.db = self.app / "data/blue-mail.db"
        conn = sqlite3.connect(self.db)
        conn.execute("CREATE TABLE fixture(id INTEGER PRIMARY KEY)")
        conn.close()
        self.env = mock.patch.dict(os.environ, {"PATH": os.environ["PATH"], "APP_DIR": str(self.app),
                                             "BACKUP_DIR": str(self.sets), "CONTAINER": "source"}, clear=True)
        self.env.start()
        self.addCleanup(self.env.stop)
        self.real_run = recovery.run
        self.image = {"Id": "fixture", "RepoDigests": ["fixture@sha256:" + "a" * 64]}
        self.running = True
        self.started_at = "initial"
        for name, handler in (("run", self.docker), ("worker", self.worker)):
            patch = mock.patch.object(recovery, name, handler)
            patch.start()
            self.addCleanup(patch.stop)

    def seed_redis(self, path):
        manifest = path / "appendonly/appendonly.aof.manifest"
        manifest.parent.mkdir()
        manifest.write_text("file appendonly.aof.1.incr.aof seq 1 type i\n")
        (manifest.parent / "appendonly.aof.1.incr.aof").touch()
        return manifest

    def configure(self, project="source"):
        config = json.loads(self.real_run(["docker", "compose", "-p", project, "-f", str(self.compose),
                                           "config", "--format", "json"]))
        service = config["services"]["blue-mail"]
        mounts = []
        self.bound = {}
        for mount in service["volumes"]:
            live = {"Type": mount["type"], "Destination": mount["target"]}
            if mount["type"] == "bind":
                # inspect reports real paths, compose config escapes dollars.
                live["Source"] = mount["source"].replace("$$", "$")
                meta = Path(live["Source"]).stat()
                self.bound[mount["target"]] = f"{meta.st_dev}:{meta.st_ino}"
            else:
                live["Name"] = config["volumes"][mount["source"]]["name"]
            mounts.append(live)
        self.source = {"Id": "fixture-source", "Image": self.image["Id"], "Mounts": mounts,
                       "Config": {"Image": service["image"], "Labels": {"com.docker.compose.project": project},
                                  "Env": [f"{k}={v}" for k, v in service["environment"].items()]}}

    def docker(self, args, **kwargs):
        self.assertEqual(args[0], "docker")
        if args[1] == "compose":
            return self.real_run(args, **kwargs)
        if args[1:3] == ["image", "inspect"]:
            return json.dumps([self.image])
        if args[1] == "inspect":
            return json.dumps([dict(self.source, State={"Running": self.running, "ExitCode": 0, "StartedAt": self.started_at})])
        if args[1] == "exec":
            if args[3] == "sh":
                self.assertEqual(args[7], "/var/spool/postfix")
                return self.real_run([*args[3:7], str(self.spool), *args[8:]])
            if args[3] == "stat":
                return "\n".join(self.bound[t] for t in args[args.index("--") + 1:])
            self.assertEqual(args[3:7], ["redis-cli", "--raw", "config", "get"])
            return "\n".join(f"{k}\n{self.redis_config[k]}" for k in reversed(args[7:]) if k in self.redis_config)
        if args[1] in ("stop", "start"):
            self.running = args[1] == "start"
        elif args[1] == "cp":
            Path(args[-1]).mkdir()
        elif args[1] != "ps":
            self.fail("unexpected daemon command")
        return ""

    def mount_source(self, mounts):
        fields, = csv.reader([mounts[-1]], strict=True)
        self.assertEqual(fields[0], "type=bind")
        self.assertTrue(fields[1].startswith("source="))
        self.assertIn(fields[2:], (["target=/snapshot"], ["target=/restore"], ["target=/check", "readonly"]))
        return Path(fields[1].removeprefix("source="))

    def worker(self, image, mounts, script):
        source = self.mount_source(mounts)
        self.assertTrue(source.is_dir())
        if script == recovery.SNAPSHOT_WORKER:
            self.assertFalse(self.running)
            snapshot = source
            shutil.copyfile(self.db, snapshot / "blue-mail.db")
            (snapshot / "redis-work").mkdir()
            (snapshot / "redis-keyspace.txt").touch()
            (snapshot / "redis-dump.rdb").write_bytes(b"fixture")
        elif script == recovery.RESTORE_WORKER:
            self.seed_redis(source)

    def backup(self):
        recovery.backup()
        self.assertTrue(self.running)
        result, = [p for p in self.sets.iterdir() if p.is_dir()]
        return result

    def test_backup_uses_live_project_for_spool(self):
        self.configure("mail-prod")
        os.environ["COMPOSE_PROJECT_NAME"] = "other"
        config = json.loads((self.backup() / "compose.json").read_text())
        self.assertEqual(config["name"], "mail-prod")
        self.assertEqual(config["volumes"]["postfix-spool"]["name"], "mail-prod_postfix-spool")

    def cli(self, *arguments, tty=False, uid=0):
        with mock.patch("sys.argv", ["backup.py", *arguments]), mock.patch("signal.signal"), \
                mock.patch("os.geteuid", return_value=uid), mock.patch("os.umask"), \
                mock.patch("sys.stdout", new_callable=io.StringIO) as output:
            output.isatty = lambda: tty
            recovery.main()
            return output.getvalue()

    def test_help_matches_installed_and_embedded_commands(self):
        self.configure()
        backup = self.backup()
        env = dict(os.environ, COLUMNS="100")
        for base in (HERE, backup):
            for command, visible, hidden in (("backup", "--dry-run", "--deep"),
                                              ("list", "--min-points", "--dry-run"),
                                              ("verify", "--json", "--max-age-hours"),
                                              ("restore", "--source-app-dir", "--min-points")):
                name = "blue-mail-restore" if command == "restore" else "blue-mail-backup"
                args = [command] if command in ("verify", "list") else []
                result = subprocess.run(["bash", base / (name + ".sh"), *args, "--help"],
                                        capture_output=True, text=True, timeout=10, env=env)
                self.assertEqual(result.returncode, 0, result.stderr)
                prog = name if base == HERE else f"bash {name}.sh"
                usage = " ".join([prog, *args])
                self.assertIn(f"usage: {usage} ", result.stdout)
                self.assertIn(visible, result.stdout)
                self.assertNotIn(hidden, result.stdout)
                if command in ("backup", "restore"):
                    self.assertIn("--json", result.stdout)
                    self.assertIn("--min-free-mib", result.stdout)
                    self.assertIn("with --dry-run", " ".join(result.stdout.split()))
                else:
                    self.assertNotIn("--min-free-mib", result.stdout)
                self.assertNotIn("{backup,restore,verify,list}", result.stdout)
                if command == "backup":
                    for action in ("list", "verify"):
                        self.assertIn(f"{prog} {action} --help", result.stdout.splitlines()[-2 if action == "list" else -1])
        helper = [sys.executable, "-B", HERE / "blue-mail-backup.py"]
        overview = subprocess.check_output([*helper, "--help"], text=True, timeout=10)
        self.assertIn("{backup,restore,verify,list}", overview)
        # Direct Python callers may still supply options before the command.
        result = subprocess.check_output([*helper, "--backup-dir", backup, "--json", "verify"], text=True, timeout=10)
        self.assertEqual(json.loads(result)["status"], "checksum-only")

    def test_narrow_help_keeps_flags_and_commands_together(self):
        self.configure()
        backup = self.backup()
        for columns in (40, 52, 64):
            env = dict(os.environ, COLUMNS=str(columns), TERM="dumb", NO_COLOR="1")
            overview = subprocess.check_output([sys.executable, "-B", HERE / "blue-mail-backup.py", "--help"],
                                               env=env, text=True, timeout=10)
            self.assertLessEqual(max(map(len, overview.splitlines())), columns)
            self.assertIn("{backup,restore,verify,list}", overview)
            for base in (HERE, backup):
                commands = (
                    ("blue-mail-backup.sh", (), "--dry-run", "/root/blue-mail-backups"),
                    ("blue-mail-backup.sh", ("list",), "--min-points N", "specified by --app-dir"),
                    ("blue-mail-backup.sh", ("verify",), "--deep", "checksum-only"),
                    ("blue-mail-restore.sh", (), "--source-app-dir PATH", "--dry-run."),
                )
                for script, args, option, phrase in commands:
                    with self.subTest(columns=columns, embedded=base == backup, script=script, args=args):
                        result = subprocess.run(["bash", base / script, *args, "--help"], env=env,
                                                capture_output=True, text=True, timeout=10, check=True)
                        lines = result.stdout.splitlines()
                        self.assertLessEqual(max(map(len, lines)), columns)
                        self.assertIn(f"  {option}\n    ", result.stdout)
                        self.assertIn(phrase, " ".join(result.stdout.split()))
                        self.assertNotIn("\033", result.stdout)
                        if script == "blue-mail-backup.sh" and not args:
                            prog = "bash blue-mail-backup.sh" if base == backup else "blue-mail-backup"
                            self.assertEqual(lines[-2:], [f"  {prog} {action} --help" for action in ("list", "verify")])

    def test_terminal_reports_keep_start_command_copyable_and_cron_output_plain(self):
        self.configure()
        backup = self.backup()
        verify = ("verify", "--backup-dir", str(backup), "--deep")
        with mock.patch.dict(os.environ, TERM="xterm", COLUMNS="100"):
            plain = self.cli(*verify)
            self.assertNotIn("\033", plain)
            pretty = self.cli(*verify, tty=True)
            self.assertIn("\033[1;32mrecovery set:\033[0m\n  all SHA256 and archive structure verified\n", pretty)
            self.assertEqual(pretty.splitlines()[-1], plain.splitlines()[-1])
            for option in ({"NO_COLOR": "1"}, {"TERM": "dumb"}, {"TERM": ""}):
                with mock.patch.dict(os.environ, option):
                    self.assertEqual(self.cli(*verify, tty=True), plain)

            dest = self.dest.with_name("team's mail; archive")
            with mock.patch.dict(os.environ, COLUMNS="36"):
                result = self.cli("restore", "--backup-dir", str(backup), "--app-dir", str(dest), tty=True)
            self.assertIn(f"\033[1;32mrestore done:\033[0m\n  {dest}\n", result)
            _, _, *details, title, command = result.splitlines()
            self.assertTrue(all(line.startswith("  ") and len(line) <= 36 for line in details))
            self.assertEqual(" ".join(line.strip() for line in details),
                             "all SHA256 verified SQLite integrity ok "
                             "Redis RDB→AOF→restart per-key digest/absolute-expiry verified")
            self.assertEqual(title, "\033[1;36mStart explicitly:\033[0m")
            self.assertNotIn("\033", command)
            self.check_start_command(command, dest)

    def test_backup_dry_run_matches_archive_without_mutation(self):
        (self.app / ".env").write_text("BLUE_MAIL_OPTION=private-fixture\n")
        (self.app / "mail/cur/private-message").write_bytes(b"mail fixture")
        (self.app / "data/blue-mail.db.old").write_bytes(b"rollback")
        (self.app / "data/redis/input").write_bytes(b"aof")
        (self.app / "backups/work").mkdir(parents=True)
        os.mkfifo(self.app / "backups/work/excluded")
        (self.app / "logos/link").symlink_to(self.compose)
        self.configure()
        with mock.patch.object(recovery, "run", wraps=self.docker) as run, \
                mock.patch.object(recovery, "worker", side_effect=AssertionError):
            summary = self.cli("backup", "--dry-run")
            self.assertFalse(self.sets.exists())
            self.sets.mkdir()
            self.sets.chmod(0o750)
            self.assertEqual(self.cli("backup", "--dry-run").split("excluding")[0], summary.split("excluding")[0])
            self.assertEqual(list(self.sets.iterdir()), [])
            self.assertEqual(self.sets.stat().st_mode & 0o777, 0o750)
            self.assertTrue(all(call.args[0][1] in ("image", "inspect", "exec", "compose", "ps")
                                for call in run.call_args_list))
        self.assertIn("backup dry run passed", summary)
        self.assertNotIn("private", summary)
        with tarfile.open(self.backup() / "runtime.tar.gz") as archive:
            files = [m for m in archive if m.isfile() and m.name not in
                     ("root/data/blue-mail.db", "root/data/redis/dump.rdb")]
        self.assertIn(f"{len(files)} files, {sum(m.size for m in files)} bytes", summary)

    def test_dry_run_json_measures_inputs_and_rehearsed_files_without_paths(self):
        (self.app / "mail/cur/private-message").write_bytes(b"body")
        (self.app / ".env").write_text("BLUE_MAIL_OPTION=private-value\n")
        (self.db.parent / "blue-mail.db-wal").write_bytes(b"wal")
        (self.db.parent / "blue-mail.db-journal").write_bytes(b"journal")
        (self.db.parent / "blue-mail.db-shm").write_bytes(b"ignored")
        (self.manifest.parent / "appendonly.aof.1.incr.aof").write_bytes(b"segment")
        self.configure()
        free = shutil.disk_usage(self.sets.parent)
        with mock.patch.dict(os.environ, TERM="xterm"), mock.patch.object(shutil, "disk_usage", return_value=free):
            live = json.loads(self.cli("backup", "--dry-run", "--json", tty=True))
        self.assertFalse(self.sets.exists())
        backup = self.backup()
        with tarfile.open(backup / "runtime.tar.gz") as archive:
            files = [m for m in archive if m.isfile()]
        runtime = [m for m in files if m.name not in ("root/data/blue-mail.db", "root/data/redis/dump.rdb")]
        self.assertEqual(live, {"status": "preflight-passed", "binds": len(self.bound),
                                "runtime_files": len(runtime), "runtime_bytes": sum(m.size for m in runtime),
                                "sqlite_input_bytes": self.db.stat().st_size + len(b"waljournal"),
                                "redis_input_bytes": self.manifest.stat().st_size + len(b"segment"),
                                "available_bytes": free.free})
        args = ("restore", "--dry-run", "--json", "--backup-dir", str(backup), "--app-dir", str(self.dest))
        with mock.patch.dict(os.environ, TERM="xterm"), mock.patch.object(recovery, "worker", wraps=self.worker) as work:
            result = json.loads(self.cli(*args, tty=True))
        self.assertEqual(work.call_count, 2)
        self.assertEqual(result, {"status": "rehearsal-passed", "files": len(files),
                                  "unpacked_bytes": sum(m.size for m in files)})
        self.assertFalse(self.dest.exists())
        self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

    def test_failed_json_rehearsal_prints_no_success_before_cleanup(self):
        self.configure()
        backup = self.backup()
        args = ["restore", "--dry-run", "--json", "--backup-dir", str(backup), "--app-dir", str(self.dest)]
        cleanup = shutil.rmtree

        def fail_cleanup(path):
            cleanup(path)
            raise OSError("cleanup failed")

        with mock.patch("sys.argv", ["backup.py", *args]), mock.patch("signal.signal"), \
                mock.patch("os.geteuid", return_value=0), mock.patch("os.umask"), \
                mock.patch("sys.stdout", new_callable=io.StringIO) as out, mock.patch.object(shutil, "rmtree", fail_cleanup):
            with self.assertRaisesRegex(OSError, "cleanup failed"):
                recovery.main()
        self.assertEqual(out.getvalue(), "")
        self.assertFalse(self.dest.exists())

    def test_runtime_scan_resolves_directories_and_links_once_per_branch(self):
        mail = self.app / "mail"
        cur = mail / "cur"
        for i in range(100):
            (cur / f"{i}:2,S").write_bytes(b"message")
        link = cur / "alias"
        link.symlink_to(cur / "1:2,S")

        def scan():
            return list(recovery.runtime_entries({str(mail): "mail"}, self.sets, "data", set()))

        with mock.patch.object(os.path, "realpath", wraps=os.path.realpath) as resolve:
            entries = scan()
        self.assertEqual(len(entries), 103)
        self.assertTrue(os.path.samestat(entries[-1][2], (cur / "1:2,S").stat()))
        self.assertLessEqual(resolve.call_count, 4)
        link.unlink()
        self.sets.mkdir()
        (self.sets / "output").touch()
        link.symlink_to(self.sets / "output")
        with self.assertRaisesRegex(recovery.Failure, "backup output"):
            scan()
        link.unlink()
        link.symlink_to(mail)
        with self.assertRaisesRegex(recovery.Failure, "directory cycle"):
            scan()

    def test_backup_checks_open_file_before_archiving_a_scanned_message(self):
        self.configure()
        message = self.app / "mail/cur/1:2,S"
        message.write_bytes(b"original")
        entries = recovery.runtime_entries

        def swap(*args):
            for entry in entries(*args):
                if entry[0] == message:
                    message.rename(self.app / "moved")
                    message.write_bytes(b"new file")
                yield entry

        with mock.patch.object(recovery, "runtime_entries", swap), \
                self.assertRaisesRegex(recovery.Failure, "changed before archiving"):
            recovery.backup()
        self.assertTrue(self.running)
        self.assertFalse(any(p.is_dir() for p in self.sets.iterdir()))

    def test_backup_dry_run_detects_queued_mail_and_invalid_runtime_files(self):
        self.configure()
        queue = self.spool / "deferred/A/private-id"
        queue.parent.mkdir(parents=True)
        queue.touch()
        with self.assertRaisesRegex(recovery.Failure, "queued mail"):
            self.cli("backup", "--dry-run")
        queue.unlink()
        bad = self.app / "mail/cur/invalid"
        os.mkfifo(bad)
        with self.assertRaisesRegex(recovery.Failure, "FIFO"):
            recovery.backup(dry_run=True)
        bad.unlink()
        bad.touch(mode=0o4755)
        with self.assertRaisesRegex(recovery.Failure, "setuid"):
            recovery.backup(dry_run=True)
        self.assertFalse(self.sets.exists())
        with self.assertRaisesRegex(recovery.Failure, "setuid"):
            recovery.backup()
        self.assertTrue(self.running)
        self.assertFalse(any(p.is_dir() for p in self.sets.iterdir()))

    def test_live_postfix_queue_blocks_cold_backup_without_downtime(self):
        self.configure()
        with mock.patch.object(recovery, "run", wraps=self.docker) as run:
            for name in recovery.POSTFIX_QUEUES:
                message = self.spool / name / "A/private-id"
                message.parent.mkdir(parents=True)
                message.touch()
                with self.subTest(queue=name):
                    with self.assertRaisesRegex(recovery.Failure, "Postfix has queued mail") as err:
                        recovery.backup()
                    self.assertNotIn("private-id", str(err.exception))
                message.unlink()
        self.assertFalse(any(c.args[0][1] in ("stop", "start", "cp") for c in run.call_args_list))
        self.assertFalse(self.sets.exists())

    def test_postfix_arrival_during_stop_still_aborts_backup_and_resumes(self):
        self.configure()
        events = []

        def arrival(args, **kwargs):
            result = self.docker(args, **kwargs)
            if args[1:4] == ["exec", self.source["Id"], "sh"]:
                events.append("live")
            if args[1] in ("stop", "cp", "start"):
                events.append(args[1])
            if args[1] == "cp":
                deferred = Path(args[-1]) / "deferred/A"
                deferred.mkdir(parents=True)
                (deferred / "late-message").touch()
            return result

        with mock.patch.object(recovery, "run", arrival), mock.patch.object(recovery, "worker", side_effect=AssertionError):
            with self.assertRaisesRegex(recovery.Failure, "Postfix has queued mail"):
                recovery.backup()
        self.assertEqual(events, ["live", "stop", "cp", "start"])
        self.assertTrue(self.running)
        self.assertFalse(any(p.is_dir() for p in self.sets.iterdir()))

    def test_free_space_floor_blocks_writes_and_downtime_on_real_filesystem(self):
        self.configure()
        floor = str(shutil.disk_usage(self.app.parent).total // (1024 * 1024) + 1)
        for options in ((), ("--dry-run", "--json")):
            with mock.patch.object(recovery, "run", wraps=self.docker) as run, \
                    self.assertRaisesRegex(recovery.Failure, "insufficient free space"):
                self.cli("backup", "--min-free-mib", floor, *options)
            self.assertFalse(any(c.args[0][1] in ("stop", "start", "cp") for c in run.call_args_list))
            self.assertFalse(self.sets.exists())
        self.cli("backup", "--min-free-mib", "1")
        backup, = self.sets.glob("20*")
        target = self.dest / "nested/mail"
        args = ("restore", "--backup-dir", str(backup), "--app-dir", str(target))
        for options in ((), ("--dry-run", "--json")):
            with mock.patch.object(recovery, "staging_directory", side_effect=AssertionError), \
                    self.assertRaisesRegex(recovery.Failure, "insufficient free space"):
                self.cli(*args, "--min-free-mib", floor, *options)
            self.assertFalse(self.dest.exists())
        self.cli(*args, "--min-free-mib", "1", "--dry-run")
        self.assertFalse(self.dest.exists())
        self.cli(*args, "--min-free-mib", "1")
        self.assertTrue((target / "data/blue-mail.db").is_file())

    def test_free_space_floor_rechecked_before_stop_to_the_byte(self):
        self.configure()
        usage = shutil.disk_usage(self.app.parent)
        enough = usage._replace(free=1024 * 1024)
        low = usage._replace(free=enough.free - 1)
        with mock.patch.object(shutil, "disk_usage", side_effect=[enough, low]), \
                mock.patch.object(recovery, "run", wraps=self.docker) as run, \
                self.assertRaisesRegex(recovery.Failure, "1048575 bytes available"):
            self.cli("backup", "--min-free-mib", "1")
        self.assertFalse(any(c.args[0][1] == "stop" for c in run.call_args_list))
        self.assertFalse(list(self.sets.glob(".incomplete-*")))
        with mock.patch.object(shutil, "disk_usage", return_value=enough):
            result = self.cli("backup", "--min-free-mib", "1", "--dry-run", "--json")
        self.assertEqual(json.loads(result)["available_bytes"], enough.free)

    def test_free_space_floor_rejects_invalid_requests_before_io(self):
        for action, value in (("backup", "0"), ("restore", "-1"), ("list", "1"), ("verify", "1")):
            with self.subTest(action=action), mock.patch("sys.stderr", new_callable=io.StringIO) as errors, \
                    self.assertRaises(SystemExit) as failure:
                self.cli(action, "--min-free-mib", value)
            self.assertEqual(failure.exception.code, 2)
            self.assertIn("--min-free-mib requires", errors.getvalue())

    def test_backup_dry_run_checks_destination_and_environment(self):
        self.configure()
        (self.spool / "file").touch()
        with self.assertRaisesRegex(recovery.Failure, "writable directory"):
            recovery.backup(backup_dir=self.spool / "file", dry_run=True)
        self.sets.mkdir()
        with (self.sets / ".backup.lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            with self.assertRaisesRegex(recovery.Failure, "another backup"):
                recovery.backup(dry_run=True)
        (self.app / ".env").write_text("BLUE_MAIL_OPTION=changed\n")
        with self.assertRaisesRegex(recovery.Failure, "compose environment differs"):
            recovery.backup(dry_run=True)

    def test_archive_is_read_once_for_independent_verification(self):
        self.configure()
        (self.app / 'mail/cur/sample').write_bytes(os.urandom(2 * 1024 * 1024))
        with mock.patch.object(recovery, 'sha', wraps=recovery.sha) as digest:
            result = self.backup()
        archives = [call for call in digest.call_args_list if call.args[0].name == 'runtime.tar.gz']
        self.assertEqual(len(archives), 1)
        recovery.verify(result)

    def refresh_checksums(self, backup):
        (backup / "SHA256SUMS").write_text("".join(
            f"{recovery.sha(backup / name)}  {name}\n" for name in sorted(recovery.PAYLOAD)))

    def test_list_offline_filters_sources_and_never_reads_payloads(self):
        self.configure()
        latest = self.backup().rename(self.sets / "20261220-160000")
        other = shutil.copytree(latest, self.sets / "20261219-160000")
        manifest = recovery.verify(other)
        manifest.update(source_app_dir="/private/elsewhere", created="2026-12-19T16:00:00+08:00",
                        image="private-image", redis_snapshot_keyspace="private-content")
        recovery.dump(other / "manifest.json", manifest)
        self.refresh_checksums(other)
        (self.sets / ".incomplete-private").mkdir()
        (self.sets / "unrelated").touch()
        args = ("list", "--backup-dir", str(self.sets))
        before = {p: recovery.fingerprint(p.stat()) for p in self.sets.rglob("*")}
        with mock.patch.object(recovery, "sha", side_effect=AssertionError), \
                mock.patch.object(recovery, "run", side_effect=AssertionError):
            table = self.cli(*args)
            self.assertIn("Metadata only", table)
            self.assertNotIn("private", table)
            self.assertEqual(self.cli(*args, "--app-dir", "/missing", "--json"), "[]\n")
            selected = json.loads(self.cli(*args, "--app-dir", str(self.app) + "/", "--json"))
            self.assertEqual([row["set"] for row in selected], [latest.name])
        # Exercise the actual helper embedded in a set on a machine without Docker.
        output = subprocess.check_output([sys.executable, "-B", latest / "blue-mail-backup.py", *args, "--json"],
                                         env={"PATH": ""}, text=True, timeout=10)
        self.assertNotIn("private", output)
        self.assertNotIn(str(self.app), output)
        self.assertEqual(json.loads(output), selected + [{
            "set": other.name, "status": "metadata-only", "created": "2026-12-19T08:00:00+00:00",
            "archive_bytes": (other / "runtime.tar.gz").stat().st_size,
        }])
        self.assertEqual(before, {p: recovery.fingerprint(p.stat()) for p in self.sets.rglob("*")})

    def test_offline_verify_checks_space_on_the_restore_staging_filesystem(self):
        self.configure()
        backup = self.backup()
        command = [sys.executable, "-B", backup / "blue-mail-backup.py", "verify", "--backup-dir", backup]

        def verify(*args):
            return subprocess.run([*command, *args], env={"PATH": ""}, text=True, capture_output=True, timeout=10)

        target = self.dest / "private" / "mail"
        plain = verify("--deep", "--json")
        self.assertEqual(plain.returncode, 0, plain.stderr)
        baseline = json.loads(plain.stdout)
        self.assertNotIn("available_bytes", baseline)
        result = verify("--deep", "--json", "--space-for", target)
        self.assertEqual(result.returncode, 0, result.stderr)
        plan = json.loads(result.stdout)
        self.assertGreaterEqual(plan.pop("available_bytes"), baseline["unpacked_bytes"])
        self.assertIs(plan.pop("space_ok"), True)
        self.assertEqual(plan, baseline)
        self.assertFalse(self.dest.exists())

        # Linux procfs has no free data blocks. No fill files, mounts or root needed.
        result = verify("--deep", "--json", "--space-for", "/proc/blue-mail-restore-fixture")
        self.assertEqual(result.returncode, 1)
        self.assertIn("insufficient free space", result.stderr)
        self.assertNotIn("/proc", result.stderr + result.stdout)
        self.assertEqual(json.loads(result.stdout), dict(baseline, available_bytes=0, space_ok=False))

        result = verify("--deep", "--space-for", target)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("available at restore staging filesystem", result.stdout)
        self.assertIn("excludes filesystem overhead and Redis reconstruction", result.stdout)
        self.assertNotIn(str(target), result.stdout + result.stderr)
        self.dest.symlink_to(self.app, target_is_directory=True)
        for options, status, message in (
                (("--json", "--space-for", target), 2, "--space-for requires verify --deep"),
                (("--deep", "--json", "--space-for", target), 1, "symlink destination/ancestor is forbidden"),
                (("--deep", "--json", "--space-for", self.sets), 1, "must be outside each other")):
            with self.subTest(message=message):
                result = verify(*options)
                self.assertEqual(result.returncode, status, result.stderr)
                self.assertIn(message, result.stderr)
                self.assertEqual(result.stdout, "")

    def test_terminal_inventory_wraps_without_changing_cron_or_json(self):
        self.configure()
        backup = self.backup()
        args = ("list", "--backup-dir", str(self.sets), "--deep", "--max-age-hours", "24")
        plain = self.cli(*args)
        raw = self.cli(*args, "--json")
        row, = json.loads(raw)
        size = f"{row['archive_bytes']:,}"
        created = row["created"].replace("+00:00", "Z")
        with mock.patch.dict(os.environ, TERM="xterm", COLUMNS="120"):
            wide = self.cli(*args, tty=True)
            header, record = wide.splitlines()[:2]
            self.assertTrue(header.startswith("\033[1mSET"))
            self.assertIn(size, record)
            self.assertTrue(record.endswith(created))
            self.assertNotIn(str(self.app), wide)
            self.assertEqual(self.cli(*args, "--json", tty=True), raw)
            for option in ({"NO_COLOR": "1"}, {"TERM": "dumb"}, {"TERM": ""}):
                with mock.patch.dict(os.environ, option):
                    self.assertEqual(self.cli(*args, tty=True), plain)

            for width in (32, 40, 80):
                with mock.patch.dict(os.environ, COLUMNS=str(width)):
                    compact = self.cli(*args, tty=True)
                    self.assertIn(f"\033[1m{backup.name}\033[0m", compact)
                    self.assertIn("\033[1;32mverified\033[0m", compact)
                    self.assertIn("\033[1;32mrecent\033[0m", compact)
                    self.assertIn(size, compact)
                    self.assertIn(created, compact)
                    for code in ("\033[1m", "\033[1;32m", "\033[0m"):
                        compact = compact.replace(code, "")
                    self.assertLessEqual(max(map(len, compact.splitlines())), width)

            with recovery.directory_lock(backup, fcntl.LOCK_EX):
                self.assertIn("\033[1;33mbusy\033[0m", self.cli(*args[:3], tty=True))
                with self.assertRaisesRegex(recovery.Failure, "1 of 1"):
                    self.cli(*args, tty=True)

    def test_compact_inventory_aligns_byte_counts_and_groups_status_on_small_terminals(self):
        row = {"set": "20261227-123000", "status": "verified", "source_index": 1,
               "archive_bytes": 987654321, "unpacked_bytes": 18766897130, "files": 22963,
               "created": "2026-12-27T11:22:33.111234+00:00", "freshness": "recent"}
        rows = [row, dict(row, set="20261226-123000", archive_bytes=1234, unpacked_bytes=56789)]
        for width in (24, 27, 28, 32, 40, 64):
            with self.subTest(width=width), mock.patch.dict(os.environ, TERM="xterm", COLUMNS=str(width)), \
                    mock.patch("sys.stdout", new_callable=io.StringIO) as output:
                output.isatty = lambda: True
                recovery.print_inventory(rows, deep=True, show_age=True)
                text = output.getvalue()
                for code in ("\033[1m", "\033[1;32m", "\033[0m"):
                    text = text.replace(code, "")
                lines = text.splitlines()
                self.assertLessEqual(max(map(len, lines)), width)
                self.assertEqual(text.count("verified  recent"), 2)
                self.assertEqual(text.count("11:22:33.111234Z"), 2)
                if width >= 27:
                    self.assertEqual(text.count("2026-12-27T11:22:33.111234Z"), 2)
                if width >= 32:
                    sizes = [line for line in lines if "bytes" in line]
                    self.assertEqual([line.split()[-1] for line in sizes],
                                     ["987,654,321", "18,766,897,130", "1,234", "56,789"])
                    self.assertEqual(len(set(map(len, sizes))), 1)

    def test_list_keeps_unreadable_sets_visible_and_rejects_wrong_root(self):
        self.configure()
        backup = self.backup().rename(self.sets / "20261220-160000")
        corrupt = shutil.copytree(backup, self.sets / "20261219-160000")
        (corrupt / "manifest.json").write_bytes(b"private-corruption")
        link = self.sets / "20261218-160000"
        link.symlink_to(backup)
        args = ("list", "--backup-dir", str(self.sets), "--app-dir", "/other", "--json")
        with recovery.directory_lock(backup, fcntl.LOCK_EX):
            self.assertEqual(json.loads(self.cli(*args)), [
                {"set": backup.name, "status": "busy"},
                {"set": corrupt.name, "status": "invalid"},
                {"set": link.name, "status": "invalid"},
            ])
        with self.assertRaisesRegex(recovery.Failure, "backup root"):
            self.cli("list", "--backup-dir", str(backup))
        with self.assertRaisesRegex(recovery.Failure, "absolute"):
            self.cli("list", "--backup-dir", str(self.sets), "--app-dir", "relative")

    def test_list_deep_audits_every_set_and_exits_nonzero_on_partial_failure(self):
        self.configure()
        good = self.backup().rename(self.sets / "20261217-160000")
        busy = shutil.copytree(good, self.sets / "20261218-160000")
        corrupt = shutil.copytree(good, self.sets / "20261219-160000")
        malformed = shutil.copytree(good, self.sets / "20261220-160000")
        (corrupt / "runtime.tar.gz").write_bytes(b"private-content")
        (malformed / "runtime.tar.gz").write_bytes(b"private-content")
        self.refresh_checksums(malformed)
        with tarfile.open(good / "runtime.tar.gz") as tar:
            sizes = [m.size for m in tar if m.isfile()]
        args = [sys.executable, "-B", HERE / "blue-mail-backup.py", "list", "--backup-dir", self.sets, "--json"]
        with recovery.directory_lock(busy, fcntl.LOCK_EX):
            result = subprocess.run([*args, "--deep"], text=True, capture_output=True, timeout=10, env={"PATH": ""})
        self.assertEqual(result.returncode, 1)
        self.assertIn("3 of 4", result.stderr)
        self.assertNotIn("private", result.stdout + result.stderr)
        rows = json.loads(result.stdout)
        self.assertEqual([r["status"] for r in rows], ["bad-archive", "bad-checksum", "busy", "verified"])
        self.assertEqual((rows[-1]["files"], rows[-1]["unpacked_bytes"]), (len(sizes), sum(sizes)))
        empty = subprocess.run([*args, "--app-dir", "/unknown", "--deep"],
                               text=True, capture_output=True, timeout=10)
        self.assertEqual(empty.returncode, 1)
        self.assertEqual(json.loads(empty.stdout), [])

    def test_list_deep_skips_other_payloads_and_holds_lock_through_final_check(self):
        self.configure()
        backup = self.backup().rename(self.sets / "20261220-160000")
        other = shutil.copytree(backup, self.sets / "20261219-160000")
        recovery.dump(other / "manifest.json", dict(recovery.verify(other), source_app_dir="/other"))
        self.refresh_checksums(other)
        (other / "runtime.tar.gz").write_bytes(b"broken")
        args = ("list", "--backup-dir", str(self.sets), "--app-dir", str(self.app), "--deep")
        with mock.patch.object(recovery, "sha", wraps=recovery.sha) as digest:
            self.assertIn("verified", self.cli(*args))
            self.assertNotIn(mock.call(other / "runtime.tar.gz"), digest.call_args_list)
        checked = recovery.checked_members

        def edit(*args):
            members = checked(*args)
            with self.assertRaises(recovery.Busy), recovery.directory_lock(backup, fcntl.LOCK_EX):
                self.fail("a deep scan must hold the set lock")
            with (backup / "compose.json").open("a") as stream:
                stream.write("\n")
            return members

        with mock.patch.object(recovery, "checked_members", edit), self.assertRaisesRegex(recovery.Failure, "1 of 1"):
            self.cli(*args)
        with mock.patch.object(recovery, "read_index_locked", side_effect=recovery.Interrupted) as read, \
                self.assertRaises(recovery.Interrupted):
            self.cli(*args)
        self.assertEqual(read.call_count, 1)

    def test_deep_audit_rechecks_earlier_sets_before_reporting_freshness(self):
        self.configure()
        first = self.backup().rename(self.sets / "20260201-000000")
        last = shutil.copytree(first, self.sets / "20260101-000000")
        added = self.sets / "20260301-000000"
        scan = recovery.archive_stats

        def rotate(path, *args):
            if path == last:
                # A writer can acquire the previous set while a slow scan continues.
                with recovery.directory_lock(first, fcntl.LOCK_EX):
                    first.rename(added)
            return scan(path, *args)

        with mock.patch.object(recovery, "archive_stats", rotate), \
                mock.patch("sys.stdout", new_callable=io.StringIO) as output:
            with self.assertRaisesRegex(recovery.Failure, "2 of 3"):
                recovery.list_sets(self.sets, None, as_json=True, deep=True, max_age_hours=24)
        rows = json.loads(output.getvalue())
        self.assertEqual(rows[:2], [{"set": p.name, "status": "changed"} for p in (added, first)])
        self.assertEqual(rows[-1]["freshness"], "recent")
        self.assertIn("verified", self.cli("list", "--deep", "--backup-dir", str(self.sets)))

    def test_list_rejects_replaced_root_even_if_timestamp_names_still_match(self):
        self.configure()
        backup = self.backup()
        lock = recovery.directory_lock
        for deep in (False, True):
            with self.subTest(deep=deep):
                retired = self.sets.with_name(f"retired-{deep}")
                checks = 0

                @recovery.contextmanager
                def swap_after_last_set_check(path, mode, *args):
                    nonlocal checks
                    with lock(path, mode, *args) as fd:
                        yield fd
                    if path == backup:
                        checks += 1
                        if checks == (2 if deep else 1):
                            self.sets.rename(retired)
                            self.sets.mkdir()
                            (retired / backup.name).rename(backup)

                with mock.patch.object(recovery, "directory_lock", swap_after_last_set_check), \
                        mock.patch("sys.stdout", new_callable=io.StringIO) as output:
                    with self.assertRaisesRegex(recovery.Failure, "backup root changed during inventory"):
                        recovery.list_sets(self.sets, None, as_json=True, deep=deep, max_age_hours=None)
                self.assertEqual(output.getvalue(), "")
                self.assertEqual(checks, 2 if deep else 1)
                self.assertTrue(backup.is_dir())

    def test_deep_audit_detects_in_place_changes_even_to_filtered_manifest(self):
        self.configure()
        last = self.backup().rename(self.sets / "20260101-000000")
        first = shutil.copytree(last, self.sets / "20260201-000000")
        recovery.dump(first / "manifest.json", dict(recovery.verify(first), source_app_dir="/private/other"))
        self.refresh_checksums(first)
        scan = recovery.archive_stats

        def modify(path, *args):
            if path == last:
                shutil.copyfile(last / "manifest.json", first / "manifest.json")
            return scan(path, *args)

        with mock.patch.object(recovery, "archive_stats", modify), \
                self.assertRaisesRegex(recovery.Failure, "1 of 2"):
            self.cli("list", "--backup-dir", str(self.sets), "--app-dir", str(self.app), "--deep")

    def test_list_age_checks_each_source_and_uses_creation_time_in_both_wrappers(self):
        self.configure()
        recent = self.backup().rename(self.sets / "20000101-000000")
        old = shutil.copytree(recent, self.sets / "20990101-000000")
        now = dt.datetime.now(dt.timezone.utc)
        manifest = recovery.verify(old)

        def update(hours, source):
            created = (now + dt.timedelta(hours=hours)).astimezone(dt.timezone(dt.timedelta(hours=8)))
            manifest.update(created=created.isoformat(), source_app_dir=source)
            recovery.dump(old / "manifest.json", manifest)
            self.refresh_checksums(old)

        def audit(wrapper, expected, *args):
            result = subprocess.run(["bash", wrapper, "list", "--backup-dir", self.sets, "--json", "--deep",
                                     "--max-age-hours", "24", *args], capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, expected, result.stderr)
            self.assertNotIn("/private", result.stdout + result.stderr)
            self.assertNotIn(str(self.app), result.stdout + result.stderr)
            return [row["freshness"] for row in json.loads(result.stdout)]

        installed = HERE / "blue-mail-backup.sh"
        embedded = recent / "blue-mail-backup.sh"
        update(-25, "/private/other")
        self.assertEqual(audit(installed, 1), ["old", "recent"])
        self.assertEqual(audit(embedded, 0, "--app-dir", self.app), ["recent"])
        self.assertEqual(audit(installed, 1, "--app-dir", "/private/missing"), [])
        update(-25, str(self.app))
        self.assertEqual(audit(embedded, 0), ["old", "recent"])
        update(2, str(self.app))
        self.assertEqual(audit(installed, 1), ["future", "recent"])

    def test_inventory_legacy_callers_and_source_spelling_match_verify_without_relaxing_retention(self):
        self.configure()
        backup = self.backup().rename(self.sets / "20000101-123456")
        for source in (None, str(self.app), self.app):
            (origin, row), = recovery.inventory(self.sets, source=source, deep=True)
            self.assertEqual((origin, row["status"]), (str(self.app), "verified"))
            self.assertNotIn("source_index", row)
        self.assertEqual(recovery.inventory(self.sets, "/absent", deep=False), [])

        manifest = dict(recovery.verify(backup), source_app_dir="/" + str(self.app) + "/")
        recovery.dump(backup / "manifest.json", manifest)
        self.refresh_checksums(backup)
        args = ("--app-dir", str(self.app), "--deep", "--json")
        row, = json.loads(self.cli("list", "--backup-dir", str(self.sets), *args))
        self.assertEqual(row["status"], "verified")
        self.assertEqual(json.loads(self.cli("verify", "--backup-dir", str(backup), *args))["status"], "verified")
        self.cli("restore", "--backup-dir", str(backup), "--app-dir", str(self.dest),
                 "--source-app-dir", str(self.app), "--dry-run")
        os.utime(backup, (1, 1))
        recovery.backup()
        self.assertTrue(backup.exists())

    def test_list_multiple_sources_one_scan_and_anonymous_indices(self):
        self.configure()
        first = self.backup().rename(self.sets / "20261201-010000")
        second = shutil.copytree(first, self.sets / "20261202-010000")
        ignored = shutil.copytree(first, self.sets / "20261203-010000")
        for path, source in ((second, "/private/second"), (ignored, "/private/other")):
            recovery.dump(path / "manifest.json", dict(recovery.verify(path), source_app_dir=source))
            self.refresh_checksums(path)
        (ignored / "runtime.tar.gz").write_bytes(b"unrelated")
        args = ("list", "--backup-dir", str(self.sets), "--app-dir", str(self.app),
                "--app-dir", str(self.app) + "/", "--app-dir", "//private/second/")
        with mock.patch.object(recovery, "read_index_locked", wraps=recovery.read_index_locked) as read, \
                mock.patch.object(recovery, "sha", wraps=recovery.sha) as digest:
            raw = self.cli(*args, "--deep", "--max-age-hours", "24", "--json")
            self.assertEqual(read.call_count, 3)
            self.assertNotIn(mock.call(ignored / "runtime.tar.gz"), digest.call_args_list)
        self.assertNotIn("private", raw)
        self.assertNotIn(str(self.app), raw)
        self.assertEqual([(r["set"], r["source_index"], r["freshness"]) for r in json.loads(raw)],
                         [(second.name, 3, "recent"), (first.name, 1, "recent")])
        self.assertIn("SOURCE #", self.cli(*args))
        with mock.patch.dict(os.environ, TERM="xterm", COLUMNS="32"):
            self.assertIn("Source #", self.cli(*args, tty=True))
        with recovery.directory_lock(ignored, fcntl.LOCK_EX):
            self.assertEqual(json.loads(self.cli(*args, "--json"))[0], {"set": ignored.name, "status": "busy"})
            with self.assertRaisesRegex(recovery.Failure, "1 of 3"):
                self.cli(*args, "--deep")

    def test_list_missing_requested_source_cannot_be_masked_by_last_filter(self):
        self.configure()
        backup = self.backup()
        for wrapper in (HERE / "blue-mail-backup.sh", backup / "blue-mail-backup.sh"):
            cmd = ["bash", wrapper, "list", "--backup-dir", self.sets, "--json", "--app-dir", "/private/missing",
                   "--app-dir", self.app]
            for extra in ([], ["--deep"], ["--deep", "--max-age-hours", "24"]):
                result = subprocess.run([*cmd, *extra], text=True, capture_output=True, timeout=10)
                self.assertEqual(result.returncode, int(bool(extra)), result.stderr)
                self.assertNotIn("private", result.stdout + result.stderr)
                self.assertNotIn(str(self.app), result.stdout + result.stderr)
                row, = json.loads(result.stdout)
                self.assertEqual((row["set"], row["source_index"]), (backup.name, 2))
                if extra:
                    self.assertIn("--app-dir #1", result.stderr)

    def test_list_validates_every_source_before_scanning_and_rejects_ambiguous_targets(self):
        args = ("--backup-dir", str(self.sets), "--app-dir", "/private/../other", "--app-dir", str(self.dest))
        with mock.patch.object(recovery, "inventory", side_effect=AssertionError), \
                self.assertRaisesRegex(recovery.Failure, "absolute"):
            self.cli("list", *args)
        for action in ("backup", "restore", "verify"):
            with mock.patch("sys.stderr", new_callable=io.StringIO) as errors, self.assertRaises(SystemExit) as ex:
                self.cli(action, *args)
            self.assertEqual(ex.exception.code, 2)
            self.assertIn("only list", errors.getvalue())
        self.assertFalse(self.dest.exists())

    def test_list_min_points_counts_unique_times_per_source_within_window(self):
        self.configure()
        first = self.backup().rename(self.sets / "20261201-010000")
        copy = shutil.copytree(first, self.sets / "20261202-010000")
        other = shutil.copytree(first, self.sets / "20261203-010000")
        manifest = recovery.verify(first)
        stamp = dt.datetime.fromisoformat(manifest["created"]).astimezone(dt.timezone(dt.timedelta(hours=8)))

        def update(path, hours, source):
            created = (stamp + dt.timedelta(hours=hours)).isoformat()
            recovery.dump(path / "manifest.json", dict(manifest, created=created, source_app_dir=str(source)))
            self.refresh_checksums(path)

        def audit(code, *extra):
            cmd = ["bash", first / "blue-mail-backup.sh", "list", "--backup-dir", self.sets, "--deep", "--json",
                   "--app-dir", self.app, "--app-dir", "/private/other", "--min-points", "2", *extra]
            result = subprocess.run(cmd, text=True, capture_output=True, timeout=10)
            self.assertEqual(result.returncode, code, result.stderr)
            self.assertNotIn("private", result.stdout + result.stderr)
            self.assertNotIn(str(self.app), result.stdout + result.stderr)
            rows = json.loads(result.stdout)
            self.assertEqual(len(rows), len(list(self.sets.glob("20*"))))
            return rows, result.stderr

        update(copy, 0, self.app)  # Same instant as first, expressed in a different timezone.
        update(other, 0, "/private/other")
        rows, error = audit(1)
        self.assertIn("2 backup source(s) below 2 distinct verified points", error)
        self.assertNotIn("freshness", rows[0])
        update(copy, -2, self.app)
        self.assertIn("--app-dir #2", audit(1)[1])
        older = shutil.copytree(other, self.sets / "20991201-010000")
        update(older, -25, "/private/other")
        audit(0)
        rows, error = audit(1, "--max-age-hours", "24")
        self.assertEqual(rows[0]["freshness"], "old")
        self.assertIn("within 24 hours (--app-dir #2)", error)
        audit(0, "--max-age-hours", "26")
        update(older, 1, "/private/other")
        self.assertIn("future", audit(1)[1])
        (older / "runtime.tar.gz").write_bytes(b"broken")
        self.assertIn("1 of 4 recovery sets could not be verified", audit(1)[1])

    def test_list_age_and_min_points_require_positive_values_and_deep_audit(self):
        for args in (("list", "1"), ("verify", "--deep", "1"), ("backup", "1"), ("restore", "1"),
                     ("list", "--deep", "0"), ("list", "--deep", "-1")):
            for option in ("--max-age-hours", "--min-points"):
                with self.subTest(args=args, option=option), mock.patch("sys.stderr", new_callable=io.StringIO) as errors:
                    with self.assertRaises(SystemExit) as exit_status:
                        self.cli(*args[:-1], option, args[-1])
                    self.assertEqual(exit_status.exception.code, 2)
                    self.assertIn(f"{option} requires", errors.getvalue())

    def test_deep_verify_offline_reports_unpacked_size_and_keeps_legacy_verification(self):
        self.configure()
        (self.app / "mail/cur/private-name").write_bytes(b"private content")
        backup = self.backup()
        with tarfile.open(backup / "runtime.tar.gz") as tar:
            sizes = [m.size for m in tar if m.isfile()]
        before = {p.name: recovery.sha(p) for p in backup.iterdir()}
        with mock.patch.object(recovery, "run", side_effect=AssertionError), \
                mock.patch.object(recovery, "worker", side_effect=AssertionError), \
                mock.patch.object(tempfile, "mkdtemp", side_effect=AssertionError), \
                mock.patch.object(tarfile.TarFile, "extractfile", side_effect=AssertionError):
            report = self.cli("verify", "--backup-dir", str(backup), "--deep")
            self.assertIn(f"{len(sizes)} files, {sum(sizes)} unpacked bytes", report)
            self.assertNotIn("private", report)
            self.assertEqual(self.cli("verify", "--backup-dir", str(backup)), "recovery set: all SHA256 verified\n")
        self.assertEqual({p.name: recovery.sha(p) for p in backup.iterdir()}, before)

    def test_deep_verify_and_list_read_each_archive_once(self):
        self.configure()
        payload = os.urandom(2 * 1024 * 1024)
        (self.app / "mail/cur/message").write_bytes(payload)
        backup = self.backup()
        archive = backup / "runtime.tar.gz"
        with tarfile.open(archive) as tar:
            sizes = [member.size for member in tar if member.isfile()]
        archive_bytes = archive.stat().st_size
        real_open = io.open

        for action, directory in (("verify", backup), ("list", self.sets)):
            with self.subTest(action=action):
                opened = []
                bytes_read = 0

                def open_file(path, *args, **kwargs):
                    stream = real_open(path, *args, **kwargs)
                    if path == archive or path == str(archive):
                        opened.append(path)
                        read = stream.read

                        def count(*args):
                            nonlocal bytes_read
                            chunk = read(*args)
                            bytes_read += len(chunk)
                            return chunk

                        stream.read = count
                    return stream

                with mock.patch("io.open", open_file), mock.patch("builtins.open", open_file):
                    result = json.loads(self.cli(action, "--backup-dir", str(directory), "--deep", "--json"))
                row = result[0] if action == "list" else result
                self.assertEqual(row["status"], "verified")
                self.assertEqual((row["files"], row["unpacked_bytes"]), (len(sizes), sum(sizes)))
                self.assertEqual((len(opened), bytes_read), (1, archive_bytes))

    def test_verify_both_wrappers_report_only_measured_json_and_fail_closed(self):
        self.configure()
        backup = self.backup().rename(self.sets / "private offsite copy")
        archive = backup / "runtime.tar.gz"
        with tarfile.open(archive) as tar:
            sizes = [member.size for member in tar if member.isfile()]
        before = {p: recovery.fingerprint(p.stat()) for p in backup.iterdir()}
        wrappers = [base / "blue-mail-backup.sh" for base in (HERE, backup)]

        def run(wrapper, *flags, code=0):
            result = subprocess.run(["bash", wrapper, "verify", "--backup-dir", backup, "--json", *flags],
                                    text=True, capture_output=True, timeout=10)
            self.assertEqual(result.returncode, code, result.stderr)
            self.assertNotIn("private", result.stdout + result.stderr)
            self.assertNotIn(str(self.app), result.stdout + result.stderr)
            if code:
                self.assertEqual(result.stdout, "")
                self.assertIn("operation failed closed", result.stderr)
            else:
                self.assertEqual(result.stderr, "")
                return json.loads(result.stdout)

        for wrapper in wrappers:
            self.assertEqual(run(wrapper), {"status": "checksum-only", "archive_bytes": archive.stat().st_size})
            self.assertEqual(run(wrapper, "--deep"), {"status": "verified", "archive_bytes": archive.stat().st_size,
                                                      "files": len(sizes), "unpacked_bytes": sum(sizes)})
            with recovery.directory_lock(backup, fcntl.LOCK_EX):
                run(wrapper, "--deep", code=1)
        self.assertEqual(before, {p: recovery.fingerprint(p.stat()) for p in backup.iterdir()})
        archive.write_bytes(b"private broken archive")
        run(wrappers[0], code=1)
        self.refresh_checksums(backup)
        self.assertEqual(run(wrappers[1])["status"], "checksum-only")
        run(wrappers[1], "--deep", code=1)

    def test_verify_read_access_does_not_grant_backup_or_restore(self):
        self.configure()
        backup = self.backup()
        args = ("--backup-dir", str(backup))
        with mock.patch.object(recovery, "run", side_effect=AssertionError), \
                mock.patch.dict(os.environ, TERM="xterm"):
            result = self.cli("verify", *args, "--deep", "--json", uid=1000, tty=True)
            self.assertEqual(json.loads(result)["status"], "verified")
            for action in ("backup", "restore"):
                with self.assertRaisesRegex(recovery.Failure, "run as root"):
                    self.cli(action, *args, "--app-dir", str(self.dest), uid=1000)
                with self.assertRaisesRegex(recovery.Failure, "run as root"):
                    self.cli(action, *args, "--app-dir", str(self.dest), "--dry-run", "--json", uid=1000)
                with mock.patch("sys.stderr", new_callable=io.StringIO), self.assertRaises(SystemExit) as error:
                    self.cli(action, *args, "--json")
                self.assertEqual(error.exception.code, 2)
        self.assertFalse(self.dest.exists())

    def test_expected_source_checked_before_payload_docker_or_staging(self):
        self.configure()
        backup = self.backup()
        args = ("--backup-dir", str(backup))
        dest = self.dest / "nested" / "new app"
        target = (*args, "--app-dir", str(dest))
        with mock.patch.object(recovery, "sha", side_effect=AssertionError), \
                mock.patch.object(recovery, "run", side_effect=AssertionError), \
                mock.patch.object(recovery, "staging_directory", side_effect=AssertionError):
            for wrong in ("/private/other", str(self.app) + "-old"):
                for command in (("verify", *args, "--app-dir", wrong, "--deep"),
                                ("restore", *target, "--source-app-dir", wrong),
                                ("restore", *target, "--source-app-dir", wrong, "--dry-run")):
                    with self.assertRaisesRegex(recovery.Failure, "^different backup source$"):
                        self.cli(*command)
            for invalid in ("", "relative", "/opt/../other"):
                with self.assertRaisesRegex(recovery.Failure, "absolute"):
                    self.cli("restore", *target, "--source-app-dir", invalid)
            with mock.patch("sys.stderr", new_callable=io.StringIO), self.assertRaises(SystemExit) as error:
                self.cli("restore", *target, "--source-app-dir", "/other", "--source-app-dir", str(self.app))
            self.assertEqual(error.exception.code, 2)
        self.assertFalse(self.dest.exists())

        # Rehearsal and publication can target a different host and path. A
        # matching source must still pass every payload check.
        source = "/" + str(self.app) + "/"
        result = self.cli("verify", *args, "--app-dir", source, "--deep", "--json", uid=1000)
        self.assertEqual(json.loads(result)["status"], "verified")
        self.cli("restore", *target, "--source-app-dir", source, "--dry-run")
        self.assertFalse(self.dest.exists())
        self.cli("restore", *target, "--source-app-dir", source)
        self.assertTrue((dest / "data/blue-mail.db").is_file())
        (backup / "runtime.tar.gz").write_bytes(b"changed")
        with self.assertRaisesRegex(recovery.Failure, "SHA256"):
            self.cli("restore", *target, "--source-app-dir", source)

    def test_deep_verify_checks_layout_even_with_valid_checksums(self):
        self.configure()
        backup = self.backup()
        manifest = recovery.verify(backup)
        manifest["mounts"][0]["path"] = ".env"
        recovery.dump(backup / "manifest.json", manifest)
        self.refresh_checksums(backup)
        recovery.verify(backup)
        with self.assertRaisesRegex(recovery.Failure, "bind paths differ"):
            recovery.verify_archive(backup)
        with self.assertRaisesRegex(recovery.Failure, "bind paths differ"):
            recovery.restore(backup, self.dest)
        self.assertFalse(self.dest.exists())

    def test_deep_verify_and_restore_reject_invalid_archive_before_staging(self):
        self.configure()
        backup = self.backup()
        archive = backup / "runtime.tar.gz"
        original = archive.read_bytes()
        for remove, extra, reason in (
                ("root/data/redis/dump.rdb", None, "missing database"),
                ("root/mail", None, "archive bind"),
                (None, "root/.env", "duplicate archive"),
                (None, "root/.env/file", "used as a directory"),
                (None, "root/data/redis/appendonly.aof", "unexpected Redis"),
                (None, "root/data/blue-mail.db-journal", "SQLite sidecar"),
                (None, "root/data/blue-mail.db-wal", "SQLite sidecar"),
                (None, "root/data/blue-mail.db-shm", "SQLite sidecar"),
                (None, "root/../outside", "unsafe recovery path")):
            with self.subTest(reason=reason):
                with tarfile.open(fileobj=io.BytesIO(original), mode="r:gz") as src, \
                        tarfile.open(archive, "w:gz") as dest:
                    for member in src:
                        if member.name != remove:
                            dest.addfile(member, src.extractfile(member) if member.isfile() else None)
                    if extra:
                        dest.addfile(tarfile.TarInfo(extra), io.BytesIO())
                self.refresh_checksums(backup)
                recovery.verify(backup)
                with mock.patch.object(tempfile, "mkdtemp", side_effect=AssertionError):
                    with self.assertRaisesRegex(recovery.Failure, reason):
                        recovery.verify_archive(backup)
                    with self.assertRaisesRegex(recovery.Failure, reason):
                        recovery.restore(backup, self.dest)
                self.assertFalse(self.dest.exists())

    def test_deep_verify_checks_gzip_trailer_and_takes_shared_lock(self):
        self.configure()
        backup = self.backup()
        with recovery.directory_lock(backup, fcntl.LOCK_EX):
            with self.assertRaisesRegex(recovery.Failure, "in use"):
                recovery.verify_archive(backup)
        archive = backup / "runtime.tar.gz"
        archive.write_bytes(archive.read_bytes()[:-4])
        with self.assertRaisesRegex(recovery.Failure, "SHA256"):
            recovery.verify_archive(backup)
        self.refresh_checksums(backup)
        with self.assertRaises((EOFError, tarfile.TarError)):
            recovery.verify_archive(backup)

    def test_deep_verify_and_restore_require_complete_tar_end_marker(self):
        self.configure()
        backup = self.backup()
        archive = backup / "runtime.tar.gz"
        original = gzip.decompress(archive.read_bytes())
        with tarfile.open(fileobj=io.BytesIO(original), mode="r:") as tar:
            tar.getmembers()
            end = tar.offset
        zero = bytes(tarfile.BLOCKSIZE)
        self.assertEqual(original[end:end + 2 * len(zero)], zero * 2)

        # Record padding beyond the two-block marker is optional.
        archive.write_bytes(gzip.compress(original[:end] + zero * 2))
        self.refresh_checksums(backup)
        recovery.verify_archive(backup)
        recovery.restore(backup, self.dest, dry_run=True)

        for case, suffix, reason in (
                ("missing", b"", "invalid or missing tar header"),
                ("partial header", b"invalid", "invalid or missing tar header"),
                ("invalid header", b"invalid".ljust(len(zero), b"\0") + zero * 2,
                 "invalid or missing tar header"),
                ("one block", zero, "incomplete tar end marker"),
                ("partial second block", zero + zero[:1], "incomplete tar end marker"),
                ("nonzero second block", zero + b"x" + zero[1:], "incomplete tar end marker")):
            with self.subTest(case=case):
                archive.write_bytes(gzip.compress(original[:end] + suffix))
                self.refresh_checksums(backup)
                recovery.verify(backup)  # The gzip stream and checksums are intact.
                with self.assertRaisesRegex(recovery.Failure, reason):
                    recovery.verify_archive(backup)
                (_, row), = recovery.inventory(self.sets, None, deep=True)
                self.assertEqual(row["status"], "bad-archive")
                with mock.patch.object(tempfile, "mkdtemp", side_effect=AssertionError):
                    with self.assertRaisesRegex(recovery.Failure, reason):
                        recovery.restore(backup, self.dest, dry_run=True)
                self.assertFalse(self.dest.exists())

    def test_corruption_before_verification_aborts_publication(self):
        self.configure()
        verify = recovery.verify_locked

        def corrupt(partial, fd):
            with (partial / 'runtime.tar.gz').open('ab') as stream:
                stream.write(b'corrupt')
            return verify(partial, fd)

        with mock.patch.object(recovery, 'verify_locked', corrupt), self.assertRaisesRegex(recovery.Failure, 'SHA256'):
            recovery.backup()
        self.assertTrue(self.running)
        self.assertFalse(any(path.is_dir() for path in self.sets.iterdir()))

    def test_backup_rechecks_the_verified_set_after_resuming(self):
        self.configure()
        for mode in ("edit", "swap", "swap-and-fail"):
            base = self.sets / mode
            moved = base / "moved"

            def change(args, **kwargs):
                if args[1] == "start" and not moved.exists():
                    partial, = base.glob(".incomplete-*")
                    if mode == "edit":
                        (partial / "runtime.tar.gz").write_bytes(b"incomplete")
                    else:
                        partial.rename(moved)
                        partial.mkdir()
                        (partial / "keep").touch()
                        if mode == "swap-and-fail":
                            raise recovery.Failure("start failed")
                return self.docker(args, **kwargs)

            with self.subTest(mode=mode), mock.patch.object(recovery, "run", change):
                with self.assertRaisesRegex(recovery.Failure, "changed|start failed"):
                    recovery.backup(backup_dir=base)
                self.assertTrue(self.running)
                self.assertFalse(list(base.glob("20*")))
                if mode == "edit":
                    self.assertFalse(list(base.glob(".incomplete-*")))
                else:
                    self.assertEqual(len(list(base.glob(".incomplete-*/keep"))), 1)
                    recovery.verify(moved)

    def test_backup_rejects_replaced_root_before_preflight_success_or_downtime(self):
        self.configure()
        lock = recovery.lock_destination
        for dry_run in (True, False):
            base = self.sets / str(dry_run)
            base.mkdir(parents=True)

            def replace_root(*args, **kwargs):
                result = lock(*args, **kwargs)
                base.rename(base.with_suffix(".original"))
                base.mkdir()
                return result

            with self.subTest(dry_run=dry_run), mock.patch.object(recovery, "lock_destination", replace_root), \
                    mock.patch.object(recovery, "run", wraps=self.docker) as run, \
                    mock.patch.object(recovery.tempfile, "mkdtemp", wraps=tempfile.mkdtemp) as stage:
                with self.assertRaisesRegex(recovery.Failure, "backup root changed"):
                    recovery.backup(backup_dir=base, dry_run=dry_run)
                self.assertFalse(any(call.args[0][1] == "stop" for call in run.call_args_list))
                stage.assert_not_called()
                self.assertEqual(list(base.iterdir()), [])
                self.assertTrue(self.running)

    def test_backup_rechecks_source_after_final_space_check(self):
        check = recovery.check_free_space
        for dry_run in (True, False):
            for component in (".", "mail"):
                self.configure()
                base = self.sets / f"{dry_run}-{component}"
                source = self.app / component

                def swap(path, minimum):
                    available = check(path, minimum)
                    if dry_run or isinstance(path, int):
                        moved = source.rename(source.with_name("displaced"))
                        source.mkdir()
                        # An administrator can move the original binds back into
                        # a fresh project directory without changing their inodes.
                        for child in moved.iterdir():
                            child.rename(source / child.name)
                        moved.rmdir()
                    return available

                with self.subTest(dry_run=dry_run, component=component),                         mock.patch.object(recovery, "check_free_space", swap),                         mock.patch.object(recovery, "run", wraps=self.docker) as run:
                    with self.assertRaisesRegex(recovery.Failure, "APP_DIR changed|bind inode differs"):
                        recovery.backup(backup_dir=base, dry_run=dry_run, min_free_mib=1)
                    self.assertFalse(any(c.args[0][1] in ("stop", "start") for c in run.call_args_list))
                    self.assertFalse(list(base.glob(".incomplete-*")))
                    self.assertFalse(list(base.glob("20*")))
                    self.assertTrue(self.running)

    def test_backup_rechecks_staging_after_final_space_check_before_stop(self):
        self.configure()
        check = recovery.check_free_space

        def swap(path, minimum):
            available = check(path, minimum)
            if isinstance(path, int):
                partial, = self.sets.glob(".incomplete-*")
                partial.rename(self.sets / "moved")
                partial.mkdir()
                (partial / "keep").touch()
            return available

        with mock.patch.object(recovery, "check_free_space", swap), \
                mock.patch.object(recovery, "run", wraps=self.docker) as run:
            with self.assertRaisesRegex(recovery.Failure, "staging directory changed before stop"):
                recovery.backup(min_free_mib=1)
            self.assertFalse(any(call.args[0][1] == "stop" for call in run.call_args_list))
            self.assertEqual(len(list(self.sets.glob(".incomplete-*/keep"))), 1)
            self.assertTrue(self.running)

    def test_backup_does_not_write_into_staging_replaced_during_archive_or_manifest(self):
        self.configure()
        entries = recovery.runtime_entries
        dump = recovery.dump
        for phase in ("archive", "manifest"):
            base = self.sets / phase

            def replace():
                partial, = base.glob(".incomplete-*")
                partial.rename(base / "moved")
                partial.mkdir()
                (partial / ".snapshot").mkdir()
                (partial / ".snapshot/keep").touch()

            def scan(*args):
                yield from entries(*args)
                if phase == "archive":
                    replace()

            def write(path, value):
                if phase == "manifest" and path.name == "manifest.json":
                    replace()
                dump(path, value)

            with self.subTest(phase=phase), mock.patch.object(recovery, "runtime_entries", scan), \
                    mock.patch.object(recovery, "dump", write), \
                    mock.patch.object(recovery, "worker", wraps=self.worker) as work:
                with self.assertRaisesRegex(recovery.Failure, "staging directory changed"):
                    recovery.backup(backup_dir=base)
                self.assertEqual(work.call_count, int(phase == "manifest"))
                partial, = base.glob(".incomplete-*")
                self.assertEqual({str(p.relative_to(partial)) for p in partial.rglob("*")},
                                 {".snapshot", ".snapshot/keep"})
                self.assertFalse(list(base.glob("20*")))
                self.assertTrue(self.running)

    def test_timestamp_claimed_during_resume_preserves_the_new_directory(self):
        self.configure()
        fixed = recovery.dt.datetime(2026, 1, 2, 3, 4, 5)
        target = self.sets / fixed.strftime("%Y%m%d-%H%M%S")
        created = []

        def reserve(args, **kwargs):
            if args[1] == "start":
                target.mkdir()
                created.append(target.stat())
            return self.docker(args, **kwargs)

        with mock.patch.object(recovery.dt, "datetime") as clock, mock.patch.object(recovery, "run", reserve):
            clock.now.return_value = fixed
            with self.assertRaisesRegex(recovery.Failure, "timestamp already exists"):
                recovery.backup()
        self.assertTrue(self.running)
        self.assertTrue(os.path.samestat(created[0], target.stat()))
        self.assertFalse(list(target.iterdir()))
        self.assertFalse(list(self.sets.glob(".incomplete-*")))

    def test_timestamp_claimed_at_rename_is_not_replaced(self):
        self.configure()
        rename = recovery.rename_noreplace
        created = []

        for kind in ("directory", "dangling-link"):
            base = self.sets / kind

            def reserve(fd, source, name):
                self.assertTrue(os.path.samefile(fd, base))
                target = base / name
                if kind == "directory":
                    target.mkdir()
                else:
                    target.symlink_to(base / "missing")
                created.append(target.lstat())
                return rename(fd, source, name)

            with self.subTest(kind=kind), mock.patch.object(recovery, "rename_noreplace", reserve):
                with self.assertRaisesRegex(recovery.Failure, "timestamp already exists"):
                    recovery.backup(backup_dir=base)
                self.assertTrue(self.running)
                target, = base.glob("20*")
                self.assertTrue(os.path.samestat(created[-1], target.lstat()))
                if kind == "directory":
                    self.assertFalse(list(target.iterdir()))
                else:
                    self.assertEqual(target.readlink(), base / "missing")
                self.assertFalse(list(base.glob(".incomplete-*")))

    def test_wrong_live_spool_still_fails(self):
        self.configure("mail-prod")
        spool = next(m for m in self.source["Mounts"] if m["Type"] == "volume")
        spool["Name"] = "other_postfix-spool"
        with self.assertRaisesRegex(recovery.Failure, "spool volume differ"):
            recovery.backup()
        self.assertTrue(self.running)

    def test_deleted_runtime_settings_fail_before_stop(self):
        env = self.app / ".env"
        for setting in ("BLUE_MAIL_NOTIFICATION_SECRET_KEY=fixture",
                        "BLUE_MAIL_RULE_TIMEZONE=Europe/Paris", "BLUE_MAIL_OPTION="):
            with self.subTest(key=setting.partition("=")[0]):
                env.write_text(setting + "\n")
                self.configure()
                defaults = ["BLUE_MAIL_RULE_TIMEZONE=Asia/Shanghai"] if "TIMEZONE=" in setting else []
                self.image["Config"] = {"Env": defaults}
                env.write_text("")
                with mock.patch.object(recovery, "run", wraps=self.docker) as run:
                    with self.assertRaisesRegex(recovery.Failure, "compose environment differs"):
                        recovery.backup(backup_dir=self.sets / setting.partition("=")[0])
                    self.assertNotIn("stop", [c.args[0][1] for c in run.call_args_list])

    def test_inherited_image_settings_are_not_drift(self):
        self.configure()
        defaults = ["BLUE_MAIL_RULE_TIMEZONE=Asia/Shanghai", "BLUE_MAIL_OPTION=$literal"]
        self.image["Config"] = {"Env": defaults}
        self.source["Config"]["Env"].extend(defaults)
        self.backup()

    def test_shadowed_snapshot_mounts_fail_before_stop(self):
        template = self.compose.read_text()
        other = self.app / "other"
        other.mkdir()
        shutil.copyfile(self.db, other / "db")
        for source, target in (("other/db", "/data/blue-mail.db"),
                               ("other/db", "/data/blue-mail.db-wal"),
                               ("other", "/data/redis"),
                               ("other", "/data/redis/appendonly")):
            self.compose.write_text(template.replace("      - ./logos:/app/logos",
                                                     f"      - ./{source}:{target}"))
            self.configure()
            for dry_run in (True, False):
                with self.subTest(target=target, dry_run=dry_run), \
                        mock.patch.object(recovery, "run", wraps=self.docker) as run:
                    with self.assertRaisesRegex(recovery.Failure, "snapshot mount"):
                        recovery.backup(dry_run=dry_run)
                    self.assertNotIn("stop", [call.args[0][1] for call in run.call_args_list])
                    self.assertFalse(self.sets.exists())

    def test_backup_rejects_binds_lost_to_archive_exclusions_before_stop(self):
        template = self.compose.read_text()
        for path in ("backups/work", "backups/work/mail", "data/redis", "data/blue-mail.db.old"):
            directory = self.app / path
            directory.mkdir(exist_ok=True, parents=True)
            (directory / "message").touch()
            self.compose.write_text(template.replace("./mail:/var/mail/vhosts", f"./{path}:/var/mail/vhosts"))
            self.configure()
            for dry_run in (True, False):
                with self.subTest(path=path, dry_run=dry_run), \
                        mock.patch.object(recovery, "run", wraps=self.docker) as run:
                    with self.assertRaisesRegex(recovery.Failure, "excluded from.*archive"):
                        recovery.backup(dry_run=dry_run)
                    self.assertNotIn("stop", [call.args[0][1] for call in run.call_args_list])
                    self.assertFalse(self.sets.exists())

    def test_recovery_rejects_mail_mapped_to_an_emptied_workspace(self):
        workspace = self.app / "backups/work"
        workspace.mkdir(parents=True)
        self.configure()
        backup = self.backup()
        manifest = recovery.verify(backup)
        config = json.loads((backup / "compose.json").read_text())
        for mounts, field, value in ((manifest["mounts"], "path", "backups/work"),
                                     (config["services"]["blue-mail"]["volumes"], "source", str(workspace))):
            next(m for m in mounts if m["target"] == "/var/mail/vhosts")[field] = value
        recovery.dump(backup / "compose.json", config)
        recovery.dump(backup / "manifest.json", manifest)
        self.refresh_checksums(backup)
        recovery.verify(backup)
        with self.assertRaisesRegex(recovery.Failure, "excluded from.*archive"):
            recovery.verify_archive(backup)
        with mock.patch.object(recovery, "worker", side_effect=AssertionError):
            with self.assertRaisesRegex(recovery.Failure, "excluded from.*archive"):
                recovery.restore(backup, self.dest)
        self.assertFalse(self.dest.exists())

    def test_standard_native_backup_binds_are_restored_empty(self):
        native = ("backups/work", "backups/artifacts", "backups/restore")
        for path in native:
            (self.app / path).mkdir(parents=True)
            (self.app / path / "excluded").touch()
        config = self.real_run(["docker", "compose", "-f", str(self.compose),
                                "-f", str(HERE.parent / "docker-compose.backup.yml"),
                                "config", "--format", "json"])
        self.compose.write_text(config)
        self.configure()
        backup = self.backup()
        recovery.verify_archive(backup)
        recovery.restore(backup, self.dest)
        for path in native:
            self.assertFalse(list((self.dest / path).iterdir()))

    def test_recovery_checks_what_compose_will_mount_over_snapshots(self):
        self.configure()
        backup = self.backup()
        manifest = recovery.verify(backup)
        config = json.loads((backup / "compose.json").read_text())
        service = config["services"]["blue-mail"]
        for mounts in (service["volumes"], manifest["mounts"]):
            next(m for m in mounts if m["target"] == "/app/logos")["target"] = "/data/redis"
        recovery.dump(backup / "manifest.json", manifest)
        recovery.dump(backup / "compose.json", config)
        self.refresh_checksums(backup)
        recovery.verify(backup)
        with self.assertRaisesRegex(recovery.Failure, "snapshot mount"):
            recovery.verify_archive(backup)
        with self.assertRaisesRegex(recovery.Failure, "snapshot mount"):
            recovery.restore(backup, self.dest)
        self.assertFalse(self.dest.exists())

    def test_tmpfs_cannot_hide_redis_but_unrelated_scratch_is_allowed(self):
        template = self.compose.read_text()
        for target in ("/data/redis:mode=0700", "/data/redis/appendonly", "/tmp"):
            self.compose.write_text(template.replace("    env_file:", f"    tmpfs: [{target}]\n    env_file:"))
            self.configure()
            if target == "/tmp":
                recovery.backup(dry_run=True)
            else:
                with self.assertRaisesRegex(recovery.Failure, "snapshot mount"):
                    recovery.backup(dry_run=True)

    def test_nested_binds_preserving_snapshot_locations_still_round_trip(self):
        self.compose.write_text(self.compose.read_text().replace("      - ./logos:/app/logos",
                                "      - ./data/redis:/data/redis\n      - ./logos:/data/icons"))
        self.configure()
        backup = self.backup()
        recovery.verify_archive(backup)
        recovery.restore(backup, self.dest)
        self.assertEqual((self.dest / "data/redis/dump.rdb").read_bytes(), b"fixture")

    def test_snapshot_must_match_active_database_and_redis(self):
        # The old SQLite file and a responding local Redis can both survive
        # a switch to other stores. Neither proves which store is in use.
        for key, value in (("BLUE_MAIL_DB_DRIVER", "postgres"),
                           ("BLUE_MAIL_DB_PATH", "/data/other.db"),
                           ("BLUE_MAIL_REDIS_ADDR", "private.example.test:6379"),
                           ("BLUE_MAIL_REDIS_ADDR", "127.0.0.1:6380")):
            (self.app / ".env").write_text(f"{key}={value}\n")
            self.configure()
            for dry_run in (True, False):
                with self.subTest(key=key, dry_run=dry_run), \
                        mock.patch.object(recovery, "run", wraps=self.docker) as run:
                    with self.assertRaisesRegex(recovery.Failure, key) as refused:
                        recovery.backup(dry_run=dry_run)
                    self.assertNotIn(value, str(refused.exception))
                    self.assertNotIn("stop", [call.args[0][1] for call in run.call_args_list])
                    self.assertFalse(self.sets.exists())

    def test_backup_rejects_unarchived_app_data_before_stop(self):
        template = self.compose.read_text()
        for root, tmpfs in (("/app/local-data", ""), ("/data/redis", ""),
                            ("/data", "    tmpfs: [/data/attachments:mode=0700]\n")):
            self.compose.write_text(template.replace("    env_file:", tmpfs + "    env_file:"))
            (self.app / ".env").write_text(f"BLUE_MAIL_DATA_DIR={root}\n")
            self.configure()
            for dry_run in (True, False):
                with self.subTest(root=root, tmpfs=tmpfs, dry_run=dry_run), \
                        mock.patch.object(recovery, "run", wraps=self.docker) as run:
                    with self.assertRaisesRegex(recovery.Failure, "BLUE_MAIL_DATA_DIR"):
                        recovery.backup(dry_run=dry_run)
                    self.assertNotIn("stop", [call.args[0][1] for call in run.call_args_list])
                    self.assertFalse(self.sets.exists())

    def test_backup_checks_unarchived_app_data_inherited_from_image(self):
        self.configure()
        defaults = ["BLUE_MAIL_DATA_DIR=/app/local-data"]
        self.image["Config"] = {"Env": defaults}
        self.source["Config"]["Env"].extend(defaults)
        with mock.patch.object(recovery, "run", wraps=self.docker) as run:
            with self.assertRaisesRegex(recovery.Failure, "BLUE_MAIL_DATA_DIR"):
                recovery.backup()
            self.assertNotIn("stop", [call.args[0][1] for call in run.call_args_list])
        self.assertFalse(self.sets.exists())

    def test_recovery_rejects_unarchived_app_data_from_resolved_compose(self):
        self.configure()
        backup = self.backup()
        (self.app / ".env").write_text("BLUE_MAIL_DATA_DIR=/app/local-data\n")
        config = self.real_run(["docker", "compose", "-p", "source", "-f", str(self.compose),
                                "config", "--format", "json"])
        (backup / "compose.json").write_text(config)
        self.refresh_checksums(backup)
        recovery.verify(backup)
        with mock.patch.object(recovery, "run", side_effect=AssertionError):
            with self.assertRaisesRegex(recovery.Failure, "BLUE_MAIL_DATA_DIR"):
                recovery.verify_archive(backup)
        with mock.patch.object(recovery, "worker", side_effect=AssertionError):
            with self.assertRaisesRegex(recovery.Failure, "BLUE_MAIL_DATA_DIR"):
                recovery.restore(backup, self.dest)
        self.assertFalse(self.dest.exists())

    def test_archived_nondefault_app_data_round_trips_with_attachments(self):
        # The embedded DB path is independent of the API's attachment root.
        attachment = "app-data/user/attachments/message/fixture.txt"
        path = self.app / attachment
        path.parent.mkdir(parents=True)
        path.write_text("attachment fixture")
        self.compose.write_text(self.compose.read_text().replace("      - ./logos:/app/logos",
                                "      - ./app-data:/srv/blue-mail\n      - ./logos:/app/logos"))
        self.configure()
        defaults = ["BLUE_MAIL_DATA_DIR=/srv/blue-mail/user"]
        self.image["Config"] = {"Env": defaults}
        self.source["Config"]["Env"].extend(defaults)
        recovery.backup(dry_run=True)
        backup = self.backup()
        recovery.verify_archive(backup)
        recovery.restore(backup, self.dest)
        self.assertEqual((self.dest / attachment).read_text(), "attachment fixture")
        restored = json.loads((self.dest / "docker-compose.restore.json").read_text())
        self.assertEqual(restored["services"]["blue-mail"]["environment"]["BLUE_MAIL_DATA_DIR"],
                         "/srv/blue-mail/user")

    def test_redis_layout_drift_is_rejected_before_stop(self):
        self.configure()
        for key in ("appendfilename", "appenddirname"):
            with self.subTest(key=key), mock.patch.dict(self.redis_config, {key: "other"}), \
                    mock.patch.object(recovery, "run", wraps=self.docker) as run:
                for dry_run in (True, False):
                    with self.assertRaisesRegex(recovery.Failure, "Redis"):
                        recovery.backup(dry_run=dry_run)
                self.assertNotIn("stop", [call.args[0][1] for call in run.call_args_list])
                self.assertFalse(self.sets.exists())

    def test_missing_or_empty_aof_manifest_cannot_become_an_empty_snapshot(self):
        self.configure()
        self.manifest.unlink()
        for missing in (True, False):
            if not missing:
                self.manifest.touch()
            with self.subTest(missing=missing), mock.patch.object(recovery, "run", wraps=self.docker) as run:
                for dry_run in (True, False):
                    with self.assertRaisesRegex(recovery.Failure, "AOF manifest"):
                        recovery.backup(dry_run=dry_run)
                self.assertNotIn("stop", [call.args[0][1] for call in run.call_args_list])
                self.assertFalse(self.sets.exists())

    def test_active_aof_segments_are_required_before_downtime(self):
        self.configure()
        history = "file appendonly.aof.9.incr.aof seq 9 type h\n"
        active = "file appendonly.aof.1.incr.aof seq 1 type i startoffset 0\n"
        missing = "file appendonly.aof.2.base.rdb seq 2 type b\n"
        for body in ("# only comments\n", history, missing + active,
                     "file appendonly.aof.2.incr.aof seq 2 type i\n"):
            self.manifest.write_text(body)
            with self.subTest(body=body), mock.patch.object(recovery, "run", wraps=self.docker) as run:
                for dry_run in (True, False):
                    with self.assertRaisesRegex(recovery.Failure, "Redis AOF"):
                        recovery.backup(dry_run=dry_run)
                self.assertNotIn("stop", [call.args[0][1] for call in run.call_args_list])
                self.assertFalse(self.sets.exists())
        # History may already have been removed after an AOF rewrite. Redis 8
        # adds metadata after the type and an empty incremental file is valid.
        self.manifest.write_text(history + active)
        recovery.backup(dry_run=True)
        recovery.verify(self.backup())

    def test_aof_manifest_lost_at_shutdown_aborts_and_resumes(self):
        self.configure()

        def lose_manifest(args, **kwargs):
            if args[1] == "stop":
                self.manifest.unlink()
            return self.docker(args, **kwargs)

        with mock.patch.object(recovery, "run", lose_manifest), \
                mock.patch.object(recovery, "worker", side_effect=AssertionError):
            with self.assertRaisesRegex(recovery.Failure, "AOF manifest"):
                recovery.backup()
        self.assertTrue(self.running)
        self.assertFalse(any(p.is_dir() for p in self.sets.iterdir()))

    def test_snapshot_checks_image_defaults_and_allows_embedded_aliases(self):
        self.configure()
        defaults = ["BLUE_MAIL_DB_PATH=/data/other.db"]
        self.image["Config"] = {"Env": defaults}
        self.source["Config"]["Env"].extend(defaults)
        with self.assertRaisesRegex(recovery.Failure, "BLUE_MAIL_DB_PATH"):
            recovery.backup(dry_run=True)
        (self.app / ".env").write_text("BLUE_MAIL_DB_DRIVER=SQLite3\nBLUE_MAIL_DB_PATH=/data/blue-mail.db\n"
                                       "BLUE_MAIL_REDIS_ADDR=localhost:6379\n")
        self.configure()
        recovery.verify_archive(self.backup())

    def test_recovery_rejects_mismatched_resolved_store_before_workers(self):
        self.configure()
        backup = self.backup()
        config = json.loads((backup / "compose.json").read_text())
        config["services"]["blue-mail"]["environment"]["BLUE_MAIL_DB_DRIVER"] = "mysql"
        recovery.dump(backup / "compose.json", config)
        self.refresh_checksums(backup)
        recovery.verify(backup)
        with mock.patch.object(recovery, "worker", side_effect=AssertionError):
            with self.assertRaisesRegex(recovery.Failure, "BLUE_MAIL_DB_DRIVER"):
                recovery.verify_archive(backup)
            with self.assertRaisesRegex(recovery.Failure, "BLUE_MAIL_DB_DRIVER"):
                recovery.restore(backup, self.dest)
        self.assertFalse(self.dest.exists())

    def test_restore_does_not_pull_over_the_verified_local_image(self):
        self.compose.write_text(self.compose.read_text().replace(
            "    env_file:", "    pull_policy: always\n    env_file:"))
        self.configure()
        backup = self.backup()
        recovery.restore(backup, self.dest)
        config = json.loads(self.real_run(["docker", "compose", "-f",
                                           str(self.dest / "docker-compose.restore.json"),
                                           "config", "--format", "json"]))
        service = config["services"]["blue-mail"]
        self.assertEqual(service["image"], self.source["Config"]["Image"])
        self.assertEqual(service["pull_policy"], "never")

    def test_image_retag_during_validation_aborts_restore_and_rehearsal(self):
        self.configure()
        backup = self.backup()

        def retag(image, mounts, script):
            self.assertEqual(image, "fixture")
            self.image["Id"] = "replacement"

        for dry_run in (False, True):
            self.image["Id"] = "fixture"
            with self.subTest(dry_run=dry_run), mock.patch.object(recovery, "worker", retag):
                with self.assertRaisesRegex(recovery.Failure, "image changed during restore"):
                    recovery.restore(backup, self.dest, dry_run=dry_run)
                self.assertFalse(self.dest.exists())
                self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

    def test_restore_does_not_reattach_source_spool(self):
        self.configure()
        backup = self.backup()
        names = set()
        for destination in (self.dest, self.dest.with_name("retry")):
            recovery.restore(backup, destination)
            for project in ("source", "other"):
                config = json.loads(self.real_run(["docker", "compose", "-p", project, "-f",
                                                   str(destination / "docker-compose.restore.json"),
                                                   "config", "--format", "json"]))
                name = config["volumes"]["postfix-spool"]["name"]
                self.assertNotEqual(name, "source_postfix-spool")
                self.assertEqual(config["networks"]["default"]["name"], project + "_default")
                names.add(name)
        self.assertEqual(len(names), 2)

    def test_restore_start_command_isolates_project_from_original_and_dotenv(self):
        dotenv = self.app / ".env"
        dotenv.write_text("COMPOSE_PROJECT_NAME=source\n")
        self.configure("source")
        # The target basename and the original environment both select
        # the source project unless the restored project is pinned.
        dest = self.dest / self.app.name
        backup = self.backup()
        with mock.patch.dict(os.environ, COMPOSE_PROJECT_NAME="source"):
            report = self.cli("restore", "--backup-dir", str(backup), "--app-dir", str(dest))
            self.assertEqual((dest / ".env").read_bytes(), dotenv.read_bytes())
            args = shlex.split(report.split("Start explicitly: ", 1)[1])
            config = json.loads(self.real_run([*args[:-3], "config", "--format", "json"]))
        self.assertNotEqual(config["name"], "source")
        self.assertEqual(config["networks"]["default"]["name"], config["name"] + "_default")
        resolved = json.loads((dest / "docker-compose.restore.json").read_text())
        self.assertEqual(config["name"], resolved["name"])

    def test_restore_dry_run_checks_staged_data_then_discards_it(self):
        self.configure()
        message = self.app / "mail/cur/private-message"
        message.write_bytes(b"body fixture")
        backup = self.backup()
        verified = recovery.verify(backup)
        calls = []

        def check_staging(image, mounts, script):
            directory = self.mount_source(mounts)
            if script == recovery.RESTORE_WORKER:
                calls.append("redis")
                self.assertEqual((directory / "dump.rdb").read_bytes(), b"fixture")
                (directory / "appendonlydir").mkdir()
            else:
                calls.append("sqlite")
                self.assertTrue((directory / "redis/appendonlydir").is_dir())
                database = sqlite3.connect((directory / "blue-mail.db").as_uri() + "?mode=ro", uri=True)
                try:
                    self.assertEqual(database.execute("PRAGMA integrity_check").fetchone(), ("ok",))
                    self.assertEqual(database.execute("SELECT count(*) FROM fixture").fetchone(), (0,))
                finally:
                    database.close()
                self.assertEqual((directory.parent / "mail/cur/private-message").read_bytes(), b"body fixture")
                self.assertTrue((directory.parent / "docker-compose.restore.json").is_file())

        with mock.patch.object(recovery, "worker", check_staging), \
                mock.patch.object(recovery, "publish_restore", side_effect=AssertionError):
            for _ in range(2):
                report = self.cli("restore", "--dry-run", "--backup-dir", str(backup),
                                  "--app-dir", str(self.dest / "nested/app"))
                self.assertIn("restore dry run passed", report)
                self.assertNotIn("private-message", report)
                self.assertNotIn("up -d", report)
                self.assertFalse(self.dest.exists())
                self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))
            self.dest.mkdir()
            before = self.dest.stat()
            recovery.restore(backup, self.dest, dry_run=True)
            self.assertTrue(os.path.samestat(before, self.dest.stat()))
            self.assertEqual(list(self.dest.iterdir()), [])
        self.assertEqual(calls, ["redis", "sqlite"] * 3)
        self.assertEqual(recovery.verify(backup), verified)
        recovery.restore(backup, self.dest)
        self.assertTrue((self.dest / "data/blue-mail.db").is_file())

    def test_rehearsal_rechecks_set_and_target_after_slow_cleanup(self):
        self.configure()
        backup = self.backup()
        self.dest.mkdir()
        marker = self.dest / "concurrent-write"
        cleanup = shutil.rmtree
        for phase, reason in (("target", "APP_DIR changed"), ("set", "recovery set changed")):
            def change_during_cleanup(path):
                cleanup(path)
                if phase == "target":
                    marker.touch()
                else:
                    (backup / "runtime.tar.gz").touch()

            with self.subTest(phase=phase), mock.patch.object(shutil, "rmtree", change_during_cleanup), \
                    mock.patch("sys.stdout", new_callable=io.StringIO) as out:
                with self.assertRaisesRegex(recovery.Failure, reason):
                    recovery.restore(backup, self.dest, dry_run=True, as_json=True)
                self.assertEqual(out.getvalue(), "")
                self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))
            if phase == "target":
                marker.unlink()

    def test_rehearsal_rechecks_image_and_mounts_after_slow_cleanup(self):
        self.configure()
        backup = self.backup()
        self.dest.mkdir()
        before = self.dest.stat()
        cleanup = shutil.rmtree
        for change, reason in (("image", "image changed during restore"),
                               ("mount", "a running container uses APP_DIR")):
            self.image["Id"] = "fixture"
            mounted = False

            def change_during_cleanup(path):
                nonlocal mounted
                cleanup(path)
                if change == "image":
                    self.image["Id"] = "replacement"
                else:
                    mounted = True

            def docker(args, **kwargs):
                if mounted and args[1] == "ps":
                    return "other"
                if mounted and args[1] == "inspect" and args[-1] == "other":
                    return "other " + json.dumps([{"Type": "bind", "Source": str(self.dest)}])
                return self.docker(args, **kwargs)

            with self.subTest(change=change), mock.patch.object(shutil, "rmtree", change_during_cleanup), \
                    mock.patch.object(recovery, "run", docker), \
                    mock.patch("sys.stdout", new_callable=io.StringIO) as out:
                with self.assertRaisesRegex(recovery.Failure, reason):
                    recovery.restore(backup, self.dest, dry_run=True, as_json=True)
                self.assertEqual(out.getvalue(), "")
                self.assertTrue(os.path.samestat(before, self.dest.stat()))
                self.assertEqual(list(self.dest.iterdir()), [])
                self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

    def test_restore_dry_run_does_not_publish_on_failure_or_target_change(self):
        self.configure()
        backup = self.backup()
        for worker in ("redis", "sqlite"):
            def fail(image, mounts, script):
                if (script == recovery.RESTORE_WORKER) == (worker == "redis"):
                    raise recovery.Failure("worker failed")

            with self.subTest(worker=worker), mock.patch.object(recovery, "worker", fail):
                with self.assertRaisesRegex(recovery.Failure, "worker failed"):
                    recovery.restore(backup, self.dest, dry_run=True)
                self.assertFalse(self.dest.exists())
                self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

        self.dest.mkdir()
        marker = self.dest / "concurrent-write"
        with mock.patch.object(recovery, "worker", lambda *args: marker.touch()):
            with self.assertRaisesRegex(recovery.Failure, "APP_DIR changed"):
                recovery.restore(backup, self.dest, dry_run=True)
        self.assertTrue(marker.exists())
        self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))
        with self.assertRaisesRegex(recovery.Failure, "absent or empty"):
            recovery.restore(backup, self.dest, dry_run=True)

    def test_config_label_preserves_commas_and_checks_each_override(self):
        self.compose = self.compose.rename(self.app / "mail,main.yml")
        extra = self.app / "local, override.yaml"
        extra.write_text('services:\n  blue-mail:\n    labels:\n      fixture: included\n')
        self.configure()
        self.source["Config"]["Labels"]["com.docker.compose.project.config_files"] = f"{self.compose},{extra}"
        backup = self.backup()
        config = json.loads((backup / "compose.json").read_text())
        self.assertEqual(config["services"]["blue-mail"]["labels"]["fixture"], "included")
        recovery.restore(backup, self.dest)
        self.assertEqual((self.dest / extra.name).read_bytes(), extra.read_bytes())
        extra.unlink()
        with self.assertRaisesRegex(recovery.Failure, "compose source files are missing"):
            recovery.backup(dry_run=True)

    def test_literal_dollars_in_restore_path_survive_compose_and_next_backup(self):
        self.configure()
        dest = self.dest.with_name("restored, $SLOT-$$pair")
        os.environ["SLOT"] = "expanded"
        recovery.restore(self.backup(), dest)
        self.compose = dest / "docker-compose.restore.json"
        config = json.loads(self.real_run(["docker", "compose", "-f", str(self.compose),
                                           "config", "--format", "json"]))
        mounts = config["services"]["blue-mail"]["volumes"]
        data = next(m for m in mounts if m["target"] == "/data")
        self.assertEqual(data["source"].replace("$$", "$"), str(dest / "data"))

        self.app, self.db = dest, dest / "data/blue-mail.db"
        self.configure("restored")
        self.source["Config"]["Labels"]["com.docker.compose.project.config_files"] = str(self.compose)
        other = self.sets.with_name("second")
        recovery.backup(app_dir=dest, backup_dir=other)
        second, = [p for p in other.iterdir() if p.is_dir()]
        retry = dest.with_name("retry")
        recovery.restore(second, retry)
        self.assertTrue((retry / "data/blue-mail.db").is_file())

    def test_worker_mounts_and_start_command_preserve_punctuation(self):
        self.configure()
        self.sets = self.sets.with_name('sets, "archive"')
        with mock.patch.dict(os.environ, BACKUP_DIR=str(self.sets)):
            recovery.backup(dry_run=True)
            backup = self.backup()
        dest = self.dest.with_name('restore, "mail"') / "team's $SLOT"
        report = self.cli("restore", "--backup-dir", str(backup), "--app-dir", str(dest))
        self.assertTrue((dest / "data/blue-mail.db").is_file())
        command = report.split("Start explicitly: ", 1)[1].strip()
        self.check_start_command(command, dest)

    def check_start_command(self, command, dest):
        # Let a real shell parse the copyable command. Intercept docker before it runs.
        script = "docker() { printf '%s\\n' \"$@\"; }\n" + command
        args = subprocess.check_output(["sh", "-c", script], text=True, env={"SLOT": "changed"}).splitlines()
        config = dest / "docker-compose.restore.json"
        project = json.loads(config.read_text())["name"]
        self.assertEqual(args, ["compose", "--project-directory", str(dest), "--project-name", project,
                                "-f", str(config), "up", "-d", "--no-build"])

    def test_restore_respects_install_lock_and_accepts_idle_empty_directory(self):
        self.configure()
        backup = self.backup()
        self.dest.mkdir()
        fd = os.open(self.dest, os.O_RDONLY | os.O_DIRECTORY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaisesRegex(recovery.Failure, "in use"):
                recovery.restore(backup, self.dest)
            self.assertTrue(os.path.samefile(fd, self.dest))
            self.assertFalse(list(self.dest.iterdir()))
        finally:
            os.close(fd)
        recovery.restore(backup, self.dest)
        self.assertTrue((self.dest / "docker-compose.restore.json").is_file())

    def test_restore_refuses_new_or_replaced_directory_during_staging(self):
        self.configure()
        backup = self.backup()
        for existing in (False, True):
            dest = self.dest.with_name("existing" if existing else "absent")
            if existing:
                dest.mkdir()

            def replace(image, mounts, script):
                if script == recovery.RESTORE_WORKER:
                    if existing:
                        dest.rename(dest.with_name("moved"))
                    dest.mkdir()

            with self.subTest(existing=existing), mock.patch.object(recovery, "worker", replace):
                with self.assertRaisesRegex(recovery.Failure, "APP_DIR changed"):
                    recovery.restore(backup, dest)
                self.assertFalse(list(dest.iterdir()))
                self.assertFalse(list(dest.parent.glob(".blue-mail-restore-*")))

    def test_restore_does_not_replace_a_directory_claimed_at_publication(self):
        self.configure()
        backup = self.backup()
        rename = recovery.rename_noreplace
        claimed = []

        def occupy(fd, staging, target):
            self.assertTrue(os.path.samefile(fd, self.dest.parent))
            self.dest.mkdir()
            claimed.append(self.dest.stat())
            return rename(fd, staging, target)

        with mock.patch.object(recovery, "rename_noreplace", occupy):
            with self.assertRaisesRegex(recovery.Failure, "APP_DIR changed"):
                recovery.restore(backup, self.dest)
        self.assertTrue(os.path.samestat(self.dest.stat(), claimed[0]))
        self.assertFalse(list(self.dest.iterdir()))
        self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

    def test_restore_does_not_remove_empty_target_when_rename_fails(self):
        self.configure()
        backup = self.backup()
        with mock.patch.object(recovery, "rename_noreplace", side_effect=OSError("publish failed")), \
                mock.patch.object(Path, "rename", side_effect=OSError("publish failed")):
            with self.assertRaisesRegex(OSError, "publish failed"):
                recovery.restore(backup, self.dest)
            self.assertFalse(self.dest.exists())
            self.dest.mkdir()
            before = self.dest.stat()
            with self.assertRaisesRegex(OSError, "publish failed"):
                recovery.restore(backup, self.dest)
        self.assertTrue(self.dest.is_dir())
        self.assertTrue(os.path.samestat(before, self.dest.stat()))
        self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

    def test_restore_never_extracts_into_a_replacement_staging_directory(self):
        self.configure()
        backup = self.backup()
        extract = tarfile.TarFile.extractfile
        for dry_run in (True, False):
            parent = self.dest.parent / str(dry_run)
            parent.mkdir()
            target = parent / "app"

            def swap(tar, member):
                stream = extract(tar, member)
                if member.name == "root/.env":
                    staging, = parent.glob(".blue-mail-restore-*")
                    staging.rename(parent / "moved")
                    staging.mkdir()
                    (staging / "keep").touch()
                return stream

            with self.subTest(dry_run=dry_run), mock.patch.object(tarfile.TarFile, "extractfile", swap), \
                    mock.patch.object(recovery, "worker", side_effect=AssertionError):
                with self.assertRaisesRegex(recovery.Failure, "staging directory changed"):
                    recovery.restore(backup, target, dry_run=dry_run)
                staging, = parent.glob(".blue-mail-restore-*")
                self.assertEqual([p.name for p in staging.iterdir()], ["keep"])
                self.assertFalse(target.exists())

    def test_restore_neither_publishes_nor_deletes_replaced_staging(self):
        self.configure()
        backup = self.backup()
        for dry_run in (True, False):
            parent = self.dest.parent / str(dry_run)
            parent.mkdir()
            target = parent / "app"

            def swap(app):
                for staging in parent.glob(".blue-mail-restore-*"):
                    staging.rename(parent / "moved")
                    staging.mkdir()
                    (staging / "keep").touch()

            with self.subTest(dry_run=dry_run), mock.patch.object(recovery, "require_unmounted", swap):
                with self.assertRaisesRegex(recovery.Failure, "staging directory changed"):
                    recovery.restore(backup, target, dry_run=dry_run)
                self.assertEqual(len(list(parent.glob(".blue-mail-restore-*/keep"))), 1)
                self.assertFalse(target.exists())

    def test_restore_cannot_write_inside_verified_set(self):
        self.configure()
        backup = self.backup()
        with self.assertRaisesRegex(recovery.Failure, "outside"):
            recovery.restore(backup, backup / "app")
        recovery.verify(backup)

    def test_restore_rechecks_live_mounts_before_publication(self):
        self.configure()
        backup = self.backup()
        self.dest.mkdir()
        alias = self.dest.with_name("mount-alias")
        alias.symlink_to(self.dest, target_is_directory=True)
        mounted = False

        def mount_during_check(*args):
            nonlocal mounted
            mounted = True

        def docker(args, **kwargs):
            if args[1] == "ps":
                return "other" if mounted else ""
            if args[1] == "inspect" and args[-1] == "other":
                return "other " + json.dumps([{"Type": "bind", "Source": str(alias)}])
            return self.docker(args, **kwargs)

        with mock.patch.object(recovery, "worker", mount_during_check), \
                mock.patch.object(recovery, "run", docker):
            with self.assertRaisesRegex(recovery.Failure, "running container"):
                recovery.restore(backup, self.dest)
        self.assertFalse(list(self.dest.iterdir()))
        self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

    def test_mount_checks_batch_all_containers_and_reject_incomplete_results(self):
        ids = [f'{i:064x}' for i in range(257)]
        sizes = []

        def docker(args):
            if args[1] == 'ps':
                return '\n'.join(ids)
            self.assertEqual(args[1], 'inspect')
            batch = args[args.index('--format') + 2:]
            sizes.append(len(batch))
            return '\n'.join(cid + ' [{"Type":"tmpfs"}]' for cid in reversed(batch))

        with mock.patch.object(recovery, 'run', docker):
            recovery.require_unmounted(self.dest)
        self.assertEqual(sizes, [128, 128, 1])

        for reply in ('', 'a []', 'a []\na []', 'a []\nc []', 'a []\nb {}'):
            with self.subTest(reply=reply), mock.patch.object(recovery, 'run', side_effect=['a\nb', reply]):
                with self.assertRaises(recovery.Failure):
                    recovery.require_unmounted(self.dest)

    def test_spool_must_be_recreatable_on_new_host(self):
        mount = {"type": "volume", "source": "queue", "target": "/var/spool/postfix"}
        config = {"services": {"blue-mail": {"volumes": [mount]}}}
        for volume in ({"external": True}, {"driver": "custom"}, {"driver_opts": {"type": "none"}}):
            with self.subTest(volume=volume), self.assertRaisesRegex(recovery.Failure, "local spool"):
                recovery.check_config(dict(config, volumes={"queue": volume}))

    def test_concurrent_backup_to_other_root_cannot_stop_same_source(self):
        self.configure()
        other = self.sets.with_name("other")
        stops = []

        def compete(args, **kwargs):
            if args[1] == "stop":
                stops.append(args[-1])
                if len(stops) == 1:
                    with mock.patch.dict(os.environ, BACKUP_DIR=str(other)):
                        with self.assertRaisesRegex(recovery.Failure, "another backup"):
                            recovery.backup()
            return self.docker(args, **kwargs)

        with mock.patch.object(recovery, "run", compete):
            self.backup()
        self.assertEqual(len(stops), 1)
        # The lock must also be released immediately once the first backup exits.
        with mock.patch.dict(os.environ, BACKUP_DIR=str(other)):
            recovery.backup()
        self.assertTrue(self.running)

    def test_backup_refuses_other_writers_before_preflight_success_or_stop(self):
        self.configure()
        alias = self.app.with_name("data-alias")
        alias.symlink_to(self.app / "data", target_is_directory=True)
        queue = next(m for m in self.source["Mounts"] if m["Type"] == "volume")
        other = "other-container"
        for mount in (
                {"Type": "bind", "Source": str(alias / "redis"), "RW": True},
                {"Type": "bind", "Source": str(self.app.parent), "RW": True},
                {"Type": "volume", "Name": queue["Name"], "Source": "/fixture/queue", "RW": True}):
            def docker(args, **kwargs):
                if args[1] == "ps":
                    return self.source["Id"] + "\n" + other
                if args[1:3] == ["inspect", "--type"]:
                    self.assertEqual(args[6:], [other])
                    return other + " " + json.dumps([mount])
                self.assertNotEqual(args[1], "stop")
                return self.docker(args, **kwargs)

            for dry_run in (True, False):
                with self.subTest(mount=mount["Type"], dry_run=dry_run), \
                        mock.patch.object(recovery, "run", docker):
                    with self.assertRaisesRegex(recovery.Failure, "another running container can write"):
                        recovery.backup(dry_run=dry_run)
                    self.assertTrue(self.running)
                    self.assertFalse(list(self.sets.glob("20*")))

    def test_backup_rechecks_other_writers_after_source_stops(self):
        self.configure()
        events = []
        mount = {"Type": "bind", "Source": str(self.app / "data"), "RW": True}
        active = False

        def docker(args, **kwargs):
            if args[1] == "ps":
                return "other" if active else (self.source["Id"] if self.running else "")
            if args[1:3] == ["inspect", "--type"]:
                return "other " + json.dumps([mount])
            if args[1] in ("stop", "start", "cp"):
                events.append(args[1])
                if args[1] == "stop" and when == "stop":
                    activate()
            return self.docker(args, **kwargs)

        def activate():
            nonlocal active
            active = True

        verify = recovery.verify_locked

        def check_set(*args, **kwargs):
            result = verify(*args, **kwargs)
            if when == "verify":
                activate()
            return result

        for when, expected in (("stop", ["stop", "start"]), ("verify", ["stop", "cp", "start"])):
            active = False
            events.clear()
            with self.subTest(when=when), mock.patch.object(recovery, "run", docker), \
                    mock.patch.object(recovery, "verify_locked", check_set):
                with self.assertRaisesRegex(recovery.Failure, "another running container can write"):
                    recovery.backup()
                self.assertEqual(events, expected)
                self.assertTrue(self.running)
                self.assertFalse(any(path.is_dir() for path in self.sets.iterdir()))

    def test_backup_allows_unrelated_writes_and_read_only_consumers(self):
        self.configure()
        queue = next(m for m in self.source["Mounts"] if m["Type"] == "volume")
        mounts = [{"Type": "bind", "Source": str(self.app.parent / "unrelated"), "RW": True},
                  {"Type": "bind", "Source": str(self.app / "data"), "RW": False},
                  {"Type": "volume", "Name": queue["Name"], "Source": "/fixture/queue", "RW": False},
                  {"Type": "tmpfs", "RW": True}]

        def docker(args, **kwargs):
            if args[1] == "ps":
                return "observer"
            if args[1:3] == ["inspect", "--type"]:
                return "observer " + json.dumps(mounts)
            return self.docker(args, **kwargs)

        with mock.patch.object(recovery, "run", docker):
            recovery.backup(dry_run=True)
            recovery.verify(self.backup())

    def test_backup_pins_inspected_container_id(self):
        self.configure()
        with mock.patch.object(recovery, "run", wraps=self.docker) as run:
            self.backup()
        commands = [c.args[0] for c in run.call_args_list]
        for args in commands[1:]:
            if args[1] in ("stop", "start", "exec", "inspect", "cp"):
                self.assertEqual(args[-1 if args[1] == "stop" else 2].split(":")[0], self.source["Id"])

    def test_replaced_directory_bind_fails_before_stop_or_resumes_after_stop(self):
        mail = self.app / "mail"
        for phase in ("preflight", "stop"):
            self.configure()
            stops = []

            def swap():
                mail.rename(mail.with_name("old-" + phase))
                mail.mkdir()

            def run(args, **kwargs):
                if args[1] == "stop":
                    stops.append(args[-1])
                    if phase == "stop":
                        swap()
                return self.docker(args, **kwargs)

            if phase == "preflight":
                swap()
            base = self.sets / phase
            with self.subTest(phase=phase), mock.patch.object(recovery, "run", run):
                with self.assertRaisesRegex(recovery.Failure, "directory bind inode differs"):
                    recovery.backup(backup_dir=base)
                self.assertEqual(len(stops), int(phase == "stop"))
                self.assertTrue(self.running)
                if phase == "preflight":
                    self.assertFalse(base.exists())
                else:
                    self.assertFalse(any(p.is_dir() for p in base.iterdir()))

    def test_retention_skips_restore_until_publication(self):
        self.configure()
        expired = self.backup().rename(self.sets / "20000101-000000")
        os.utime(expired, (1, 1))

        identify = recovery.recovery_image

        def run_cron(manifest):
            # SHA256 already checked, archive still needed.
            recovery.backup()
            self.assertTrue(expired.is_dir())
            return identify(manifest)

        with mock.patch.object(recovery, "recovery_image", run_cron):
            recovery.restore(expired, self.dest)
        self.assertTrue((self.dest / "data/blue-mail.db").is_file())
        recent, = [p for p in self.sets.iterdir() if p.is_dir() and p != expired]
        recent.rename(self.sets / "20000102-000000")
        recovery.backup()
        self.assertFalse(expired.exists())

    def test_shared_root_retention_obeys_source_ownership(self):
        self.configure()
        first = self.backup().rename(self.sets / "20000101-000000")
        os.utime(first, (1, 1))
        # A second deployment runs a shorter retention policy in the same root.
        other = self.app.with_name("other")
        shutil.copytree(self.app, other)
        self.app = other
        self.compose = other / "docker-compose.yml"
        self.db = other / "data/blue-mail.db"
        self.configure("other")
        with mock.patch.dict(os.environ, APP_DIR=str(other), KEEP_DAYS="1"), \
                mock.patch.object(recovery, 'sha', wraps=recovery.sha) as digest:
            recovery.backup()
        self.assertNotIn(mock.call(first / 'runtime.tar.gz'), digest.call_args_list)
        self.assertTrue(first.exists())
        self.assertEqual(recovery.verify(first)["source_app_dir"], os.environ["APP_DIR"])

    def test_retention_never_removes_a_directory_swapped_during_hashing(self):
        self.configure()
        expired = self.backup().rename(self.sets / "20000101-000000")
        os.utime(expired, (1, 1))
        original = self.sets / "moved"
        digest = recovery.sha

        def swap(path):
            result = digest(path)
            if path == expired / "runtime.tar.gz":
                expired.rename(original)
                expired.mkdir()
                (expired / "keep").touch()
            return result

        with mock.patch.object(recovery, "sha", swap):
            recovery.backup()
        self.assertTrue((expired / "keep").exists())
        recovery.verify(original)

    def test_retention_preserves_replacement_after_last_check(self):
        self.configure()
        expired = self.backup().rename(self.sets / "20000101-000000")
        os.utime(expired, (1, 1))
        original = self.sets / "moved"
        verify = recovery.verify_locked

        def swap_after_check(path, fd, **options):
            manifest, check = verify(path, fd, **options)
            if path != expired:
                return manifest, check

            def checked(**kwargs):
                check(**kwargs)
                if not original.exists():
                    expired.rename(original)
                    expired.mkdir()
                    (expired / "keep").touch()

            return manifest, checked

        with mock.patch.object(recovery, "verify_locked", swap_after_check):
            with self.assertRaisesRegex(recovery.Failure, "recovery set changed"):
                recovery.backup()
        self.assertTrue(self.running)
        self.assertTrue((expired / "keep").is_file())
        recovery.verify(original)
        self.assertFalse(list(self.sets.glob(".pruning-*")))

    def test_retention_rollback_never_replaces_a_new_timestamp_owner(self):
        self.configure()
        expired = self.backup().rename(self.sets / "20000101-000000")
        os.utime(expired, (1, 1))
        rename = recovery.rename_noreplace
        claimed = []

        def occupy(fd, source, target):
            rename(fd, source, target)
            if source == expired.name:
                expired.mkdir()
                claimed.append(expired.stat())
                new, = [p for p in self.sets.glob("20*") if p != expired]
                new.rename(self.sets / "moved")

        with mock.patch.object(recovery, "rename_noreplace", occupy):
            with self.assertRaisesRegex(recovery.Failure, "preserved .pruning-"):
                recovery.backup()
        self.assertTrue(self.running)
        self.assertTrue(os.path.samestat(expired.stat(), claimed[0]))
        self.assertFalse(list(expired.iterdir()))
        retired, = self.sets.glob(".pruning-*")
        recovery.verify(retired)
        recovery.verify(self.sets / "moved")

    def test_verify_detects_in_place_edit_to_already_hashed_file(self):
        self.configure()
        backup = self.backup()
        digest = recovery.sha
        config = backup / "compose.json"

        def change(path):
            result = digest(path)
            if path == backup / "runtime.tar.gz":
                with config.open("r+b") as stream:
                    stream.write(b"!")
            return result

        with mock.patch.object(recovery, "sha", change):
            with self.assertRaisesRegex(recovery.Failure, "recovery set changed"):
                recovery.verify(backup)

    def test_set_changes_during_deep_scan_or_restore_workers_invalidate_success(self):
        self.configure()
        backup = self.backup()
        checked = recovery.checked_members
        for phase in ("deep", "rehearsal", "restore"):
            copy = shutil.copytree(backup, self.sets / phase)

            def edit():
                with (copy / "compose.json").open("a") as stream:
                    stream.write("\n")

            def scan(*args):
                members = checked(*args)
                edit()
                return members

            def worker(*args):
                self.worker(*args)
                edit()

            with self.subTest(phase=phase):
                if phase == "deep":
                    with mock.patch.object(recovery, "checked_members", scan), \
                            self.assertRaisesRegex(recovery.Failure, "recovery set changed"):
                        recovery.verify_archive(copy)
                else:
                    with mock.patch.object(recovery, "worker", worker), \
                            self.assertRaisesRegex(recovery.Failure, "recovery set changed"):
                        recovery.restore(copy, self.dest, dry_run=phase == "rehearsal")
                self.assertFalse(self.dest.exists())
                self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

    def test_restore_rejects_another_valid_archive_after_verification(self):
        self.configure()
        backup = self.backup()
        (self.app / "mail/cur/other").write_bytes(b"different generation")
        other = self.sets.with_name("other")
        recovery.backup(backup_dir=other)
        replacement, = other.glob("*/runtime.tar.gz")
        identify = recovery.recovery_image
        for dry_run in (True, False):
            copy = shutil.copytree(backup, other / str(dry_run))

            def swap(manifest):
                shutil.copyfile(replacement, copy / "new.tar.gz")
                (copy / "new.tar.gz").replace(copy / "runtime.tar.gz")
                return identify(manifest)

            with self.subTest(dry_run=dry_run), mock.patch.object(recovery, "recovery_image", swap), \
                    mock.patch.object(recovery, "worker", wraps=self.worker) as worker:
                with self.assertRaisesRegex(recovery.Failure, "recovery set changed"):
                    recovery.restore(copy, self.dest, dry_run=dry_run)
                worker.assert_not_called()
                self.assertFalse(self.dest.exists())
                self.assertFalse(list(self.dest.parent.glob(".blue-mail-restore-*")))

    def test_retention_requires_the_published_generation_through_old_set_verification(self):
        self.configure()
        template = self.backup()
        digest = recovery.sha
        for mode in ("edit", "remove", "replace"):
            base = self.sets / mode
            expired = shutil.copytree(template, base / "20000101-000000")
            os.utime(expired, (1, 1))

            def disturb(path):
                if path == expired / "runtime.tar.gz":
                    new, = [p for p in base.glob("20*") if p != expired]
                    if mode == "edit":
                        (new / "runtime.tar.gz").write_bytes(b"incomplete")
                    elif mode == "remove":
                        shutil.rmtree(new)
                    else:
                        new.rename(base / "moved")
                        shutil.copytree(template, new)
                return digest(path)

            with self.subTest(mode=mode):
                with mock.patch.object(recovery, "sha", disturb), \
                        self.assertRaisesRegex(recovery.Failure, "recovery set changed"):
                    recovery.backup(backup_dir=base)
                self.assertTrue(self.running)
                recovery.verify(expired)

    def test_retention_still_checks_own_expired_archive(self):
        self.configure()
        expired = self.backup().rename(self.sets / '20000101-000000')
        (expired / 'runtime.tar.gz').write_bytes(b'corrupt')
        os.utime(expired, (1, 1))
        recovery.backup()
        self.assertTrue(expired.exists())
        with self.assertRaisesRegex(recovery.Failure, 'SHA256'):
            recovery.verify(expired)

    def test_backup_no_prune_keeps_expired_set_and_leaves_default_retention_unchanged(self):
        self.configure()
        expired = self.backup().rename(self.sets / "20000101-000000")
        os.utime(expired, (1, 1))
        original = recovery.verify(expired)

        with mock.patch.dict(os.environ, KEEP_DAYS="unused"), \
                mock.patch.object(recovery, "sha", wraps=recovery.sha) as digest:
            report = self.cli("backup", "--dry-run", "--no-prune", "--json")
            self.assertEqual(json.loads(report)["status"], "preflight-passed")
            self.assertEqual(list(self.sets.glob("20*")), [expired])
            self.assertIn("backup done", self.cli("backup", "--no-prune"))
            digest.assert_any_call(mock.ANY)
            self.assertFalse(any(call.args[0].parent == expired for call in digest.call_args_list))

        new, = [p for p in self.sets.glob("20*") if p != expired]
        recovery.verify_archive(new)
        self.assertEqual(recovery.verify(expired), original)
        # Free the current timestamp for another backup even on a fast host.
        recent = new.rename(self.sets / "20991231-235959")
        self.cli("backup")
        self.assertFalse(expired.exists())
        recovery.verify(recent)

    def test_no_prune_is_only_available_for_backup(self):
        for action in ("restore", "verify", "list"):
            result = subprocess.run([sys.executable, "-B", HERE / "blue-mail-backup.py", action, "--no-prune"],
                                    capture_output=True, text=True, timeout=10)
            with self.subTest(action=action):
                self.assertEqual(result.returncode, 2)
                self.assertIn("--no-prune requires backup", result.stderr)
                self.assertEqual(result.stdout, "")

    def test_verify_and_restore_refuse_set_under_retention(self):
        self.configure()
        backup = self.backup()
        fd = os.open(backup, os.O_RDONLY | os.O_DIRECTORY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            with self.assertRaisesRegex(recovery.Failure, "in use"):
                recovery.verify(backup)
            with self.assertRaisesRegex(recovery.Failure, "in use"):
                recovery.restore(backup, self.dest)
            self.assertFalse(self.dest.exists())
        finally:
            os.close(fd)
        recovery.verify(backup)

    def test_source_stopped_by_operator_during_discovery_is_left_stopped(self):
        self.configure()
        lock_destination = recovery.lock_destination

        def operator_stop(*args, **kwargs):
            self.running = False
            return lock_destination(*args, **kwargs)

        with mock.patch.object(recovery, "lock_destination", operator_stop), \
                mock.patch.object(recovery, "run", wraps=self.docker) as run:
            with self.assertRaisesRegex(recovery.Failure, "source changed"):
                recovery.backup()
        self.assertFalse(self.running)
        self.assertFalse(any(c.args[0][1] in ("stop", "start") for c in run.call_args_list))
        self.assertFalse(any(p.is_dir() for p in self.sets.iterdir()))

    def test_backup_leaves_operator_stop_during_final_space_check_alone(self):
        self.configure()
        check = recovery.check_free_space
        for dry_run in (True, False):
            self.running = True

            def operator_stop(path, minimum):
                available = check(path, minimum)
                if dry_run or isinstance(path, int):
                    self.running = False
                return available

            with self.subTest(dry_run=dry_run), mock.patch.object(recovery, "check_free_space", operator_stop), \
                    mock.patch.object(recovery, "run", wraps=self.docker) as run:
                with self.assertRaisesRegex(recovery.Failure, "source changed"):
                    recovery.backup(dry_run=dry_run, min_free_mib=1)
                self.assertFalse(self.running)
                self.assertFalse(any(c.args[0][1] in ("stop", "start") for c in run.call_args_list))
                self.assertFalse(list(self.sets.glob(".incomplete-*")))
                self.assertFalse(list(self.sets.glob("20*")))

    def test_restart_during_stop_or_checksum_verification_prevents_publication(self):
        self.configure()
        verify = recovery.verify_locked
        for phase in ("stop", "verify"):
            self.started_at = "initial"
            base = self.sets / phase

            def stop(args, **kwargs):
                if phase == "stop" and args[1] == "stop":
                    self.started_at = "restarted"
                return self.docker(args, **kwargs)

            def check(path, fd):
                result = verify(path, fd)
                if phase == "verify":
                    self.started_at = "restarted"
                return result

            with self.subTest(phase=phase), mock.patch.object(recovery, "run", stop), \
                    mock.patch.object(recovery, "verify_locked", check):
                with self.assertRaisesRegex(recovery.Failure, "restarted"):
                    recovery.backup(backup_dir=base)
                self.assertTrue(self.running)
                self.assertFalse(any(p.is_dir() for p in base.iterdir()))

    def test_short_lived_restart_invalidates_snapshot(self):
        self.configure()

        def restart(*args):
            self.worker(*args)
            # Another start and exit before the next docker inspect.
            self.started_at = "later"

        with mock.patch.object(recovery, "worker", restart):
            with self.assertRaisesRegex(recovery.Failure, "restarted"):
                recovery.backup()
        self.assertTrue(self.running)
        self.assertFalse(any(p.is_dir() for p in self.sets.iterdir()))

    def test_failed_resume_retries_and_cleans_unpublished_set(self):
        self.configure()
        for mode in ("early-exit", "unavailable"):
            self.running = True
            attempts = []

            def fail_start(args, **kwargs):
                if args[1] == "start":
                    attempts.append(args[-1])
                    if mode == "unavailable":
                        raise recovery.Failure("Docker unavailable")
                    if len(attempts) == 1:
                        return ""
                return self.docker(args, **kwargs)

            with self.subTest(mode=mode), mock.patch.object(recovery, "run", fail_start):
                with self.assertRaisesRegex(recovery.Failure, "did not resume|Docker unavailable"):
                    recovery.backup()
                self.assertEqual(len(attempts), 2)
                self.assertEqual(self.running, mode == "early-exit")
                self.assertFalse(any(p.is_dir() for p in self.sets.iterdir()))

    @unittest.skipUnless(shutil.which("sqlite3"), "sqlite3 CLI required for the real snapshot worker")
    def test_snapshot_recovers_hot_journal_in_private_copy_only(self):
        self.configure()
        conn = sqlite3.connect(self.db)
        with conn:
            conn.execute("CREATE TABLE state(v INTEGER, body BLOB)")
            conn.executemany("INSERT INTO state VALUES (1, zeroblob(3500))", [()] * 50)
        conn.close()
        # Spill dirty pages, then simulate an interrupted writer. The main file
        # alone still passes quick_check despite containing uncommitted rows.
        subprocess.run([sys.executable, "-c", """
import os, sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute('PRAGMA journal_mode=DELETE')
db.execute('PRAGMA cache_size=5')
db.execute('PRAGMA cache_spill=ON')
db.execute('BEGIN IMMEDIATE')
db.execute('UPDATE state SET v=0')
os._exit(0)
""", str(self.db)], check=True, timeout=10)
        journal = self.db.with_name("blue-mail.db-journal")
        before = [recovery.sha(path) for path in (self.db, journal)]
        query = "PRAGMA quick_check; SELECT sum(v) FROM state;"
        naive = self.app.parent / "naive.db"
        shutil.copyfile(self.db, naive)
        check, total = self.real_run(["sqlite3", str(naive), query]).splitlines()
        self.assertEqual(check, "ok")
        self.assertLess(int(total), 50)

        def snapshot(image, mounts, script):
            self.worker(image, mounts, script)
            output = self.mount_source(mounts)
            (output / "blue-mail.db").unlink()
            self.real_run(["sh", "-eu", "-c", recovery.SQLITE_SNAPSHOT, "sh", str(self.db.parent), str(output)])

        with mock.patch.object(recovery, "worker", snapshot):
            backup = self.backup()
        self.assertEqual([recovery.sha(path) for path in (self.db, journal)], before)
        recovery.verify_archive(backup)
        recovery.restore(backup, self.dest)
        self.assertFalse((self.dest / "data" / journal.name).exists())
        self.assertEqual(self.real_run(["sqlite3", str(self.dest / "data" / self.db.name), query]), "ok\n50")

    @unittest.skipUnless(shutil.which("sqlite3"), "sqlite3 CLI required for the real snapshot worker")
    def test_sqlite_snapshot_keeps_committed_wal_rows_without_copying_shm(self):
        output = self.app.parent / "sqlite output"
        output.mkdir()
        conn = sqlite3.connect(self.db)
        try:
            conn.execute("PRAGMA journal_mode=WAL")
            conn.execute("PRAGMA wal_autocheckpoint=0")
            conn.execute("INSERT INTO fixture VALUES (17)")
            conn.commit()
            self.assertTrue(self.db.with_name("blue-mail.db-wal").stat().st_size)
            self.real_run(["sh", "-eu", "-c", recovery.SQLITE_SNAPSHOT, "sh", str(self.db.parent), str(output)])
        finally:
            conn.close()
        self.assertEqual(list(output.iterdir()), [output / self.db.name])
        self.assertEqual(self.real_run(["sqlite3", "-readonly", str(output / self.db.name),
                                        "PRAGMA journal_mode; SELECT id FROM fixture;"]), "delete\n17")

    def test_snapshot_refuses_invalid_journal_inputs(self):
        journal = self.db.with_name("blue-mail.db-journal")
        for make in (lambda: journal.symlink_to(self.db), lambda: os.mkfifo(journal)):
            make()
            with self.assertRaisesRegex(recovery.Failure, "SQLite snapshot input type"):
                recovery.snapshot_inputs(self.db.parent)
            journal.unlink()

    def test_snapshot_input_changes_abort_publication(self):
        self.configure()
        wal = self.db.with_name("blue-mail.db-wal")
        journal = self.db.with_name("blue-mail.db-journal")
        journal.write_bytes(b"first")
        aof = self.manifest.parent / "appendonly.aof.1.incr.aof"
        aof.write_bytes(b"first")
        for target in (self.db, wal, journal, aof):
            self.sets = self.app.parent / ("sets-" + target.name)
            os.environ["BACKUP_DIR"] = str(self.sets)
            def update(*args):
                self.worker(*args)
                if target == self.db:
                    conn = sqlite3.connect(self.db)
                    with conn:
                        conn.execute("INSERT INTO fixture VALUES(1)")
                    conn.close()
                else:
                    target.write_bytes(b"later")

            with self.subTest(target=target.name), mock.patch.object(recovery, "worker", update):
                with self.assertRaisesRegex(recovery.Failure, "changed"):
                    recovery.backup()
                self.assertTrue(self.running)
                self.assertFalse(any(p.is_dir() for p in self.sets.iterdir()))

    def test_maildir_and_attachment_changes_during_database_snapshot_abort(self):
        self.configure()
        message = self.app / "mail/cur/delivery:2,S"
        attachment = self.app / "data/attachments/part"
        attachment.parent.mkdir()
        for target in (message, attachment):
            target.write_bytes(b"original")

            def update(*args):
                self.worker(*args)
                replacement = target.with_suffix(".new")
                replacement.write_bytes(b"modified")
                replacement.replace(target)

            base = self.sets / target.parent.name
            with self.subTest(name=target.name), mock.patch.object(recovery, "worker", update):
                with self.assertRaisesRegex(recovery.Failure, "changed"):
                    recovery.backup(backup_dir=base)
                self.assertTrue(self.running)
                self.assertFalse(any(p.is_dir() for p in base.iterdir()))

    def test_explicit_backup_directories_override_cron_environment(self):
        self.configure()
        wrong = self.app.with_name("wrong")
        args = ["backup.py", "backup", "--app-dir", str(self.app), "--backup-dir", str(self.sets)]
        with mock.patch.dict(os.environ, APP_DIR=str(wrong), BACKUP_DIR=str(wrong)), \
                mock.patch("sys.argv", args), mock.patch("signal.signal"), \
                mock.patch("os.geteuid", return_value=0), mock.patch("os.umask"):
            recovery.main()
        self.assertFalse(wrong.exists())
        result, = [p for p in self.sets.iterdir() if p.is_dir()]
        self.assertEqual(recovery.verify(result)["source_app_dir"], str(self.app))

    def test_backup_root_aliases_detected_before_creating_output(self):
        self.configure()
        alias = self.app.with_name("other")
        alias.mkdir()
        for base in (str(alias / ".." / self.app.name / "sets"), "/" + str(self.app / "sets")):
            with self.subTest(base=base):
                with self.assertRaisesRegex(recovery.Failure, "outside APP_DIR|parent components"):
                    recovery.backup(backup_dir=base)
                self.assertFalse((self.app / "sets").exists())

    def test_backup_root_cannot_modify_external_runtime_mounts(self):
        mail = self.app.with_name("mail-storage")
        (self.app / "mail").rename(mail)
        mail.chmod(0o750)
        # Use one explicit Compose file in both discovery and the live fixture.
        config = json.loads(self.real_run(["docker", "compose", "-f", str(self.compose),
                                           "config", "--format", "json"]))
        for bind in config["services"]["blue-mail"]["volumes"]:
            if bind["target"] == "/var/mail/vhosts":
                bind["source"] = str(mail)
        self.compose.write_text(json.dumps(config))
        self.configure()
        for base in (mail / "sets", mail):
            with self.subTest(base=base):
                with self.assertRaisesRegex(recovery.Failure, "runtime bind"):
                    recovery.backup(backup_dir=base)
                self.assertEqual(mail.stat().st_mode & 0o777, 0o750)
                self.assertEqual(list(mail.iterdir()), [mail / "cur"])

    def test_busy_destination_is_not_chmodded_before_lock(self):
        self.configure()
        self.sets.mkdir()
        self.sets.chmod(0o750)
        with (self.sets / ".backup.lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            with self.assertRaisesRegex(recovery.Failure, "another backup"):
                recovery.backup()
        self.assertEqual(self.sets.stat().st_mode & 0o777, 0o750)

    def test_individual_set_cannot_be_reused_as_output_root(self):
        self.configure()
        backup = self.backup()
        with self.assertRaisesRegex(recovery.Failure, "individual recovery set"):
            recovery.backup(backup_dir=backup)
        recovery.verify(backup)

    def test_legacy_archive_dates(self):
        member = tarfile.TarInfo("root/mail/cur/fixture")
        member.mtime = 1600000000
        self.assertEqual(recovery.file_mtime_ns(member), 1600000000000000000)
        member.pax_headers["mtime"] = "1600000000.1234567"
        self.assertEqual(recovery.file_mtime_ns(member), 1600000000123456700)
        member.pax_headers["mtime"] = "NaN"
        with self.assertRaises(recovery.Failure):
            recovery.file_mtime_ns(member)

    def test_maildir_internal_date_survives_restore(self):
        self.configure()
        message = self.app / "mail/cur/message:2,S"
        message.write_bytes(b"Subject: fixture\r\n\r\nbody")
        stamp = 1600000000123456789
        os.utime(message, ns=(stamp, stamp))
        recovery.restore(self.backup(), self.dest)
        restored = self.dest / message.relative_to(self.app)
        self.assertEqual(restored.read_bytes(), message.read_bytes())
        self.assertEqual(restored.stat().st_mtime_ns, message.stat().st_mtime_ns)


if __name__ == "__main__":
    unittest.main(buffer=True)
