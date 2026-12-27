#!/usr/bin/env python3
"""Render the Dovecot config used by both container entrypoints."""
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
