#!/usr/bin/env python3
"""Render the Dovecot config used by both container entrypoints."""
from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

DOVECOT = Path(__file__).resolve().parents[2] / "dovecot"


class AuthPolicyTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.conf = Path(tmp.name) / "dovecot.conf"
        shutil.copyfile(DOVECOT / self.conf.name, self.conf)
        self.data = self.conf.parent / "data"
        self.nonce = self.data / "dovecot-auth-policy-nonce"
        self.secret = self.data / "auth-policy-secret"

    def initialize(self, **overrides):
        return subprocess.run(
            ["sh", "-eu", "-c", '''
                . "$1"
                test -n "$AUTH_POLICY_HASH_NONCE"
                test -n "$BLUE_MAIL_AUTH_POLICY_SECRET"
                if [ -z "${EXPLICIT:-}" ]; then
                    test "$BLUE_MAIL_AUTH_POLICY_SECRET" = "$(cat "$BLUE_MAIL_DATA_DIR/auth-policy-secret")"
                fi
            ''', "init", DOVECOT / "auth-policy-credentials.sh"],
            env={"PATH": f"{self.conf.parent}:/usr/bin:/bin", "BLUE_MAIL_DATA_DIR": str(self.data), **overrides},
            text=True, capture_output=True, timeout=10,
        )

    def test_concurrent_first_boot_shares_one_complete_pair(self):
        od = self.conf.parent / "od"
        od.write_text('''#!/bin/sh
echo read >> "$BLUE_MAIL_DATA_DIR/reads"
sleep 0.1
exec /usr/bin/od "$@"
''')
        od.chmod(0o700)
        with ThreadPoolExecutor(max_workers=6) as pool:
            results = list(pool.map(lambda _: self.initialize(), range(6)))
        for result in results:
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertFalse(result.stdout)
        self.assertEqual((self.data / "reads").read_text().splitlines(), ["read", "read"])
        for path in (self.nonce, self.secret):
            self.assertEqual(len(bytes.fromhex(path.read_text())), 32)
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertFalse(list(self.data.glob(".auth-policy.*")))

    def test_failed_entropy_read_never_publishes_partial_secret(self):
        self.data.mkdir()
        self.nonce.write_text("existing")
        od = self.conf.parent / "od"
        for command in ("echo ab", "echo ab; exit 1", "/usr/bin/od \"$@\"; exit 1"):
            with self.subTest(command=command):
                od.write_text("#!/bin/sh\n" + command + "\n")
                od.chmod(0o700)
                self.assertNotEqual(self.initialize().returncode, 0)
                self.assertFalse(self.secret.exists())
                self.assertEqual(self.nonce.read_text(), "existing")
        self.assertEqual(self.initialize(BLUE_MAIL_AUTH_POLICY_SECRET="fixture", EXPLICIT="yes").returncode, 0)
        self.assertFalse(self.secret.exists())

    def test_provisioned_secret_wins_during_first_boot(self):
        self.data.mkdir()
        self.nonce.write_text("existing")
        od = self.conf.parent / "od"
        od.write_text('''#!/bin/sh
printf provisioned > "$BLUE_MAIL_DATA_DIR/auth-policy-secret"
exec /usr/bin/od "$@"
''')
        od.chmod(0o700)
        for initially_empty in (False, True):
            with self.subTest(initially_empty=initially_empty):
                self.secret.unlink(missing_ok=True)
                if initially_empty:
                    self.secret.touch()
                result = self.initialize()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertTrue(self.secret.read_bytes() == b"provisioned")
                self.assertFalse(list(self.data.glob(".auth-policy.*")))

    def test_secret_created_at_rename_is_not_overwritten(self):
        self.data.mkdir()
        self.nonce.write_text("existing")
        move = self.conf.parent / "mv"
        move.write_text('''#!/bin/sh
printf provisioned > "$BLUE_MAIL_DATA_DIR/auth-policy-secret"
exec /usr/bin/mv "$@"
''')
        move.chmod(0o700)
        result = self.initialize()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.secret.read_bytes() == b"provisioned")
        self.assertFalse(list(self.data.glob(".auth-policy.*")))

    def test_managed_files_are_private_without_following_shared_inodes(self):
        self.data.mkdir()
        outside = self.conf.parent / "external"
        outside.write_text("fixture")
        outside.chmod(0o644)
        for path in (self.nonce, self.secret):
            for link in (path.symlink_to, path.hardlink_to):
                with self.subTest(path=path.name, link=link.__name__):
                    path.unlink(missing_ok=True)
                    link(outside)
                    result = self.initialize()
                    self.assertNotEqual(result.returncode, 0)
                    self.assertNotIn("fixture", result.stdout + result.stderr)
                    self.assertEqual(outside.stat().st_mode & 0o777, 0o644)
                    self.assertEqual(outside.read_text(), "fixture")
            path.unlink()
            path.write_text("existing")
            path.chmod(0o644)
        result = self.initialize()
        self.assertEqual(result.returncode, 0, result.stderr)
        for path in (self.nonce, self.secret):
            self.assertEqual(path.read_text(), "existing")
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)

    def test_explicit_file_accepts_mounted_link_without_changing_it(self):
        mounted = self.conf.parent / "external"
        mounted.write_text("fixture\n")
        mounted.chmod(0o440)
        link = self.conf.parent / "mounted"
        link.symlink_to(mounted)
        result = self.initialize(BLUE_MAIL_AUTH_POLICY_SECRET_FILE=str(link), EXPLICIT="yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(mounted.stat().st_mode & 0o777, 0o440)
        self.assertFalse(self.secret.exists())

    def test_corrupt_files_never_become_silently_truncated_values(self):
        self.data.mkdir()
        for path in (self.nonce, self.secret):
            for data in (b"\n", b"prefix\0suffix", b"first\nsecond"):
                with self.subTest(path=path.name, data=data):
                    path.write_bytes(data)
                    result = self.initialize()
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse(result.stdout)
                    self.assertEqual(path.read_bytes(), data)
            path.unlink()

    def test_failed_publication_keeps_empty_file_and_cleans_up(self):
        self.data.mkdir()
        self.nonce.touch()
        move = self.conf.parent / "mv"
        move.write_text("#!/bin/sh\nexit 1\n")
        move.chmod(0o700)
        self.assertNotEqual(self.initialize().returncode, 0)
        self.assertEqual(list(self.data.iterdir()), [self.nonce])
        self.assertEqual(self.nonce.stat().st_size, 0)
        move.unlink()
        self.assertEqual(self.initialize().returncode, 0)
        self.assertEqual(self.nonce.stat().st_size, 64)

    def render(self, url="", key="example._~-4"):
        return subprocess.run(
            ["sh", DOVECOT / "configure-auth-policy.sh", self.conf],
            env={**os.environ, "BLUE_MAIL_AUTH_POLICY_URL": url,
                 "BLUE_MAIL_AUTH_POLICY_SECRET": key, "AUTH_POLICY_HASH_NONCE": "nonce"},
            text=True, capture_output=True, timeout=5,
        )

    def test_restarts_preserve_query_and_replace_old_key(self):
        for url, prefix in [
            ("", "http://127.0.0.1:8080/auth-policy?"),
            ("http://api/p?site=a&lang=b", "http://api/p?site=a&lang=b&"),
            ("http://api/p?site=c&", "http://api/p?site=c&"),
            ("http://api/p?", "http://api/p?"),
        ]:
            result = self.render(url)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertNotIn("example._~-4", result.stdout + result.stderr)
            self.assertEqual(self.conf.stat().st_mode & 0o077, 0)
            lines = self.conf.read_text().splitlines()
            self.assertIn(f"auth_policy_server_url = {prefix}key=example._~-4", lines)
            self.assertIn("auth_policy_hash_nonce = nonce", lines)
            self.assertIn("auth_policy_reject_on_fail = yes", lines)

    def test_rejected_config_does_not_replace_active_file(self):
        original = self.conf.read_bytes()
        for url, key in [("", ""), ("", "bad&value"), ("http://api/p#fragment", "ok")]:
            self.assertNotEqual(self.render(url, key).returncode, 0)
            self.assertEqual(self.conf.read_bytes(), original)
        self.conf.write_text("incomplete config\n")
        self.assertNotEqual(self.render().returncode, 0)
        self.assertEqual(self.conf.read_text(), "incomplete config\n")


if __name__ == "__main__":
    unittest.main()
