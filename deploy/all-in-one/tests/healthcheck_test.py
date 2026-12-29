#!/usr/bin/env python3
"""Exercise the installed healthcheck's observable failure semantics."""
from http.server import BaseHTTPRequestHandler, HTTPServer
import os
import shutil
import threading
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / "healthcheck.sh"


class HealthcheckTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="blue-mail-health-test-")
        self.addCleanup(self.tmp.cleanup)
        self.bin = Path(self.tmp.name)
        self.stub("curl", """#!/bin/sh
is_api=0
write_code=0
for arg in "$@"; do
  case "$arg" in *:8080/*) is_api=1;; esac
  case "$arg" in *http_code*) write_code=1;; esac
done
if [ "$is_api" = 1 ]; then
  code=${TEST_API_STATUS:-200}
  rc=${TEST_API_EXIT:-0}
else
  code=${TEST_PROXY_STATUS:-200}
  rc=${TEST_PROXY_EXIT:-0}
fi
[ "$write_code" = 0 ] || printf '%s' "$code"
exit "$rc"
""")
        self.stub("cat", "#!/bin/sh\nprintf '%s\\n' \"$TEST_LIVE_PID\"\n")
        for cmd in ("doveadm", "rspamadm"):
            self.stub(cmd, "#!/bin/sh\nexit 0\n")
        self.stub("redis-cli", "#!/bin/sh\nprintf '%s\\n' \"${TEST_REDIS_REPLY:-PONG}\"\n")
        self.stub("blue-mail-dns-check", "#!/bin/sh\nexit \"${TEST_DNS_EXIT:-0}\"\n")

    def stub(self, name, content):
        p = self.bin / name
        p.write_text(content)
        p.chmod(0o755)

    def check(self, *args, **overrides):
        env = {**os.environ, "PATH": f"{self.bin}:/usr/bin:/bin", "TEST_LIVE_PID": str(os.getpid()), **overrides}
        return subprocess.run(["/bin/sh", str(SCRIPT), *args], env=env, capture_output=True, text=True, timeout=15)

    @unittest.skipUnless(shutil.which("curl"), "curl unavailable")
    def test_local_probes_ignore_proxy_and_curlrc(self):
        paths = []

        class Probe(BaseHTTPRequestHandler):
            def do_GET(self):
                paths.append(self.path)
                self.send_response(200)
                self.end_headers()

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), Probe)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        # Forward both local URLs to an ephemeral port, retaining all curl options.
        curl = shutil.which("curl")
        self.stub("curl", f"""#!/bin/sh
exec "{curl}" "$@" --connect-to ::127.0.0.1:{server.server_port}
""")
        (self.bin / ".curlrc").write_text('url = "http://127.0.0.1/extra"\n')
        result = self.check(CURL_HOME=str(self.bin), http_proxy="http://127.0.0.1:1",
                            no_proxy="", NO_PROXY="")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(paths, ["/readyz", "/livez"])

        paths.clear()
        result = self.check("--api-only", CURL_HOME=str(self.bin), http_proxy="http://127.0.0.1:1",
                            no_proxy="", NO_PROXY="")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(paths, ["/readyz"])

    def test_bootstrap_requires_only_a_completed_local_200(self):
        for code, rc, ready in [(200, 0, True), (302, 0, False), (503, 0, False), (200, 28, False)]:
            with self.subTest(code=code, rc=rc):
                result = self.check("--api-only", TEST_API_STATUS=str(code), TEST_API_EXIT=str(rc),
                                    TEST_PROXY_EXIT="7", TEST_DNS_EXIT="1")
                self.assertEqual(result.returncode == 0, ready, result.stderr)

    def test_healthy_api_and_http_redirect(self):
        result = self.check(TEST_PROXY_STATUS="301")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "LapisMail ready\n")
        self.assertEqual(self.check("--api-only").stdout, "LapisMail API ready\n")

    def test_failure_identifies_component_and_reason(self):
        for overrides, reason in [({"TEST_API_STATUS": "503"}, "api http_503"),
                                  ({"TEST_PROXY_EXIT": "28"}, "nginx timeout"),
                                  ({"TEST_API_EXIT": "7"}, "api connection_failed"),
                                  ({"TEST_REDIS_REPLY": "LOADING"}, "redis unexpected_reply")]:
            with self.subTest(reason=reason):
                result = self.check(**overrides)
                self.assertEqual(result.returncode, 1)
                self.assertEqual(result.stderr, f"LapisMail healthcheck: {reason}\n")

    def test_proxy_redirect_must_not_hide_unready_api(self):
        self.assertNotEqual(self.check(TEST_API_STATUS="503", TEST_PROXY_STATUS="301").returncode, 0)

    def test_proxy_redirect_must_not_hide_dead_api(self):
        self.assertNotEqual(self.check(TEST_API_EXIT="7", TEST_PROXY_STATUS="301").returncode, 0)

    def test_api_redirect_is_not_readiness(self):
        self.assertNotEqual(self.check(TEST_API_STATUS="301").returncode, 0)

    def test_dead_proxy_is_unhealthy(self):
        self.assertNotEqual(self.check(TEST_PROXY_EXIT="7").returncode, 0)

    def test_redis_error_is_unhealthy(self):
        self.assertNotEqual(self.check(TEST_REDIS_REPLY="LOADING").returncode, 0)

    def test_dns_failure_is_unhealthy_even_when_mail_services_are_running(self):
        self.assertNotEqual(self.check(TEST_DNS_EXIT="1").returncode, 0)


if __name__ == "__main__":
    unittest.main()
