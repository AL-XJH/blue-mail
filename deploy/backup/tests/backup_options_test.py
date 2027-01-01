#!/usr/bin/env python3
"""Exercise cold-backup directory selection up to its first Docker command."""

import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


TOOLS = Path(__file__).resolve().parents[1]


class BackupOptionsTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.docker_log = self.root / "docker.log"
        # Run the same entry points for ordinary test users. Docker is always a
        # local stub and stops execution before any container work can begin.
        python = self.bin / "python3"
        python.write_text(
            f"#!{sys.executable}\n"
            "import os, runpy, sys\n"
            "os.geteuid = lambda: 0\n"
            "script = sys.argv.pop(1)\n"
            "sys.argv[0] = script\n"
            "runpy.run_path(script, run_name='__main__')\n"
        )
        python.chmod(0o755)
        docker = self.bin / "docker"
        docker.write_text(
            """#!/bin/sh
printf '%s\n' "$@" > "$BACKUP_TEST_DOCKER_LOG"
exit 37
"""
        )
        docker.chmod(0o755)

    def app(self, name):
        directory = self.root / name
        directory.mkdir()
        (directory / ".env").touch()
        return directory

    def run_backup(self, entry, app, output, options):
        if entry == "python":
            command = [str(self.bin / "python3"), str(TOOLS / "blue-mail-backup.py"), "backup"]
        else:
            command = ["bash", str(TOOLS / "blue-mail-backup.sh")]
        return subprocess.run(
            command + [str(value) for value in options],
            env={
                "PATH": f"{self.bin}:{os.defpath}",
                "PYTHONDONTWRITEBYTECODE": "1",
                "APP_DIR": str(app),
                "BACKUP_DIR": str(output),
                "KEEP_DAYS": "14",
                "CONTAINER": "backup-options-test",
                "BACKUP_TEST_DOCKER_LOG": str(self.docker_log),
            },
            text=True, capture_output=True, check=False, timeout=10,
        )

    def test_directory_options_override_only_their_environment_values(self):
        for entry in ("python", "shell"):
            for app_option, output_option in ((True, True), (True, False), (False, True), (False, False)):
                with self.subTest(entry=entry, app_option=app_option, output_option=output_option):
                    name = f"{entry}-{app_option}-{output_option}"
                    app = self.app(name + "-app")
                    output = self.root / (name + "-output")
                    env_app = self.root / (name + "-unused-app") if app_option else app
                    env_output = self.root / (name + "-unused-output") if output_option else output
                    options = []
                    if app_option:
                        options += ["--app-dir", app]
                    if output_option:
                        options += ["--backup-dir", output]
                    self.docker_log.unlink(missing_ok=True)
                    result = self.run_backup(entry, env_app, env_output, options)
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertIn("docker failed (exit 37)", result.stderr)
                    self.assertEqual(self.docker_log.read_text().splitlines(), ["inspect", "backup-options-test"])
                    self.assertTrue((output / ".backup.lock").is_file())
                    if output_option:
                        self.assertFalse(env_output.exists())

    def test_missing_explicit_app_does_not_fall_back_to_environment(self):
        for entry in ("python", "shell"):
            with self.subTest(entry=entry):
                app = self.app(entry + "-env-app")
                output = self.root / (entry + "-output")
                result = self.run_backup(entry, app, output, ["--app-dir", self.root / "missing-app"])
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("APP_DIR/.env is required", result.stderr)
                self.assertFalse(output.exists())
                self.assertFalse(self.docker_log.exists())

    def test_explicit_output_file_does_not_fall_back_to_environment(self):
        for entry in ("python", "shell"):
            with self.subTest(entry=entry):
                app = self.app(entry + "-env-app")
                output = self.root / (entry + "-env-output")
                blocked = self.root / (entry + "-output-file")
                blocked.write_bytes(b"existing-output")
                result = self.run_backup(entry, app, output, ["--backup-dir", blocked])
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("FileExistsError", result.stderr)
                self.assertEqual(blocked.read_bytes(), b"existing-output")
                self.assertFalse(output.exists())
                self.assertFalse(self.docker_log.exists())


if __name__ == "__main__":
    unittest.main()
