#!/usr/bin/env python3
"""Exercise the installed healthcheck's observable failure semantics."""
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
import shutil
import threading
from pathlib import Path
import subprocess
import tempfile
import termios
import time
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
        self.stub("postfix", """#!/bin/sh
[ "$1" = status ] || exit 2
exit "${TEST_POSTFIX_EXIT:-0}"
""")
        for cmd in ("doveadm", "rspamadm"):
            self.stub(cmd, f'#!/bin/sh\nexit "${{TEST_{cmd.upper()}_EXIT:-0}}"\n')
        self.stub("redis-cli", r"""#!/bin/sh
printf '%s\n' "${TEST_REDIS_REPLY:-PONG}"
exit "${TEST_REDIS_EXIT:-0}"
""")
        self.stub("blue-mail-dns-check", "#!/bin/sh\nexit \"${TEST_DNS_EXIT:-0}\"\n")

    def stub(self, name, content):
        p = self.bin / name
        p.write_text(content)
        p.chmod(0o755)

    def check(self, *args, stdout=subprocess.PIPE, **overrides):
        env = {**os.environ, "PATH": f"{self.bin}:/usr/bin:/bin", **overrides}
        return subprocess.run(["/bin/sh", str(SCRIPT), *args], env=env, stdout=stdout,
                              stderr=subprocess.PIPE, text=True, timeout=15)

    def check_terminal(self, *args, columns=None, **overrides):
        master, slave = os.openpty()
        try:
            if columns is not None:
                termios.tcsetwinsize(slave, (24, columns))
            result = self.check(*args, stdout=slave, TERM="xterm", **overrides)
            os.set_blocking(master, False)
            return result, os.read(master, 4096).decode().replace("\r\n", "\n")
        finally:
            os.close(slave)
            os.close(master)

    def test_terminal_keeps_elapsed_aligned_and_reason_codes_intact(self):
        flags = ("--verbose", "--service", "api", "--service", "dovecot")
        for width in (37, 36, 26, 25, 19):
            for timed in (False, True):
                with self.subTest(columns=width, timing=timed):
                    args = (*flags, "--timing") if timed else flags
                    result, output = self.check_terminal(*args, columns=width, NO_COLOR="1", TEST_API_EXIT="7")
                    self.assertEqual((result.returncode, result.stderr), (1, ""))
                    lines = output.splitlines()
                    self.assertLessEqual(max(map(len, lines)), width)
                    self.assertIn("connection_failed", output)
                    self.assertIn("One or more checks failed.", " ".join(output.split()))
                    if width < (37 if timed else 26):
                        self.assertEqual(lines[1::2][:3], ["  Result", "  connection_failed", "  ok"])
                    else:
                        self.assertEqual(lines[1].index("connection_failed"), lines[0].index("Result"))
                    if timed:
                        durations = [line for line in lines if line.endswith(" ms")]
                        self.assertEqual([len(line) for line in durations], [len(lines[0])] * 2)

    def test_terminal_sizing_skips_automated_probes_and_falls_back_if_unavailable(self):
        self.stub("stty", '#!/bin/sh\ntouch "$0.called"\nexit 1\n')
        marker = self.bin / "stty.called"
        for flags in ((), ("--json", "--timing"), ("--verbose", "--timing")):
            result = self.check("--api-only", *flags)
            self.assertEqual((result.returncode, result.stderr), (0, ""))
            self.assertFalse(marker.exists())
        result, output = self.check_terminal("--api-only", "--verbose", NO_COLOR="1")
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        self.assertTrue(marker.exists())
        self.assertEqual(output, "Service  Result\napi      ok\n\nAll selected checks passed.\n")

    def test_verbose_terminal_highlights_results_without_exposing_probe_output(self):
        options = dict(TEST_API_STATUS="503", TEST_REDIS_REPLY="private-value")
        result, output = self.check_terminal("--verbose", NO_COLOR="", **options)
        self.assertEqual((result.returncode, result.stderr), (1, ""))
        self.assertEqual(output.splitlines()[0], "\033[1mService  Result\033[0m")
        self.assertIn("api      \033[1;33mhttp_503\033[0m\n", output)
        self.assertIn("nginx    \033[1;32mok\033[0m\n", output)
        self.assertIn("redis    \033[1;33munexpected_reply\033[0m\n", output)
        self.assertTrue(output.endswith("\nOne or more checks failed.\n"))
        self.assertNotIn("private-value", output)

        result, output = self.check_terminal("--api-only", "--verbose", NO_COLOR="1")
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        self.assertEqual(output, "Service  Result\napi      ok\n\nAll selected checks passed.\n")

        result, output = self.check_terminal("--api-only", "--json", NO_COLOR="")
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        self.assertEqual(output, '{"ok":true,"checks":{"api":"ok"}}\n')

    @unittest.skipUnless(shutil.which("curl"), "curl unavailable")
    def test_local_probes_ignore_proxy_and_curlrc(self):
        paths = []
        status = 200
        delay = 0

        class Probe(BaseHTTPRequestHandler):
            def do_GET(self):
                paths.append(self.path)
                time.sleep(delay)
                self.send_response(status if self.path == "/readyz" else 301)
                self.end_headers()
                self.wfile.write(b"private body")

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

        paths.clear()
        status = 503
        result = self.check("--json")
        self.assertEqual(result.returncode, 1)
        self.assertEqual(paths, ["/readyz", "/livez"])
        self.assertNotIn("private", result.stdout + result.stderr)
        self.assertEqual(json.loads(result.stdout)["checks"]["api"], "http_503")
        self.assertEqual(json.loads(result.stdout)["checks"]["nginx"], "ok")

        paths.clear()
        delay = 0.15
        result = self.check("--json", "--timing", "--service", "api")
        self.assertEqual((result.returncode, result.stderr), (1, ""))
        self.assertEqual(paths, ["/readyz"])
        report = json.loads(result.stdout)
        self.assertEqual(report["checks"], {"api": "http_503"})
        self.assertEqual(set(report["duration_ms"]), {"api"})
        self.assertGreaterEqual(report["duration_ms"]["api"], 120)

    def test_summary_modes_report_every_failure_without_raw_output(self):
        self.stub("blue-mail-dns-check", "#!/bin/sh\necho private-output\necho private-error >&2\nexit 1\n")
        options = dict(TEST_API_EXIT="28", TEST_PROXY_STATUS="502", TEST_POSTFIX_EXIT="1",
                       TEST_REDIS_REPLY='private "redis" response')
        expected = {"api": "timeout", "nginx": "http_502", "postfix": "failed",
                    "dovecot": "ok", "rspamd": "ok", "redis": "unexpected_reply", "dns": "failed"}
        for mode in ("--json", "--verbose"):
            result = self.check(mode, **options)
            self.assertEqual(result.returncode, 1)
            self.assertEqual(result.stderr, "")
            if mode == "--json":
                self.assertEqual(json.loads(result.stdout), {"ok": False, "checks": expected})
            else:
                self.assertEqual([line.split() for line in result.stdout.splitlines()],
                                 [[key, value] for key, value in expected.items()])

    def test_json_success_and_api_only_scope(self):
        result = self.check("--json", TEST_PROXY_STATUS="308")
        self.assertEqual(result.returncode, 0)
        services = ("api", "nginx", "postfix", "dovecot", "rspamd", "redis", "dns")
        self.assertEqual(json.loads(result.stdout), {"ok": True, "checks": dict.fromkeys(services, "ok")})
        self.stub("postfix", '#!/bin/sh\ntouch "$0.called"\n')
        for flags in (("--api-only", "--json"), ("--json", "--api-only")):
            result = self.check(*flags, TEST_PROXY_EXIT="7", TEST_DNS_EXIT="1")
            self.assertEqual(result.returncode, 0)
            self.assertEqual(json.loads(result.stdout), {"ok": True, "checks": {"api": "ok"}})
        self.assertFalse((self.bin / "postfix.called").exists())

    def test_selected_services_run_once_in_stack_order_and_skip_other_probes(self):
        trace = self.bin / "probes"
        for cmd in ("curl", "postfix", "doveadm", "rspamadm", "redis-cli", "blue-mail-dns-check"):
            self.stub(cmd, f'#!/bin/sh\necho {cmd} >> "$TRACE"\nexit 1\n')
        flags = ("--service", "dns", "--service", "postfix", "--service", "dns")
        result = self.check(*flags, "--json", TRACE=str(trace))
        self.assertEqual((result.returncode, result.stderr), (1, ""))
        self.assertEqual(json.loads(result.stdout),
                         {"ok": False, "checks": {"postfix": "failed", "dns": "failed"}})
        self.assertEqual(trace.read_text().splitlines(), ["postfix", "blue-mail-dns-check"])
        trace.unlink()
        result = self.check(*flags, TRACE=str(trace))
        self.assertEqual((result.returncode, result.stdout, result.stderr),
                         (1, "", "blue-mail-healthcheck: postfix failed\n"))
        self.assertEqual(trace.read_text().splitlines(), ["postfix"])

    def test_single_service_results_are_scoped_to_that_probe(self):
        for name in ("api", "nginx", "postfix", "dovecot", "rspamd", "redis", "dns"):
            with self.subTest(service=name):
                result = self.check("--json", "--service", name,
                                    TEST_API_STATUS="200" if name == "api" else "503",
                                    TEST_DNS_EXIT="0" if name == "dns" else "1")
                self.assertEqual((result.returncode, result.stderr), (0, ""))
                self.assertEqual(json.loads(result.stdout), {"ok": True, "checks": {name: "ok"}})
        result = self.check("--service", "redis", "--verbose", "--service", "dovecot",
                            TEST_REDIS_REPLY="private-value", TEST_API_EXIT="7")
        self.assertEqual((result.returncode, result.stderr), (1, ""))
        self.assertEqual(result.stdout, "dovecot  ok\nredis    unexpected_reply\n")

    def test_timing_reports_success_and_timeout_without_probe_output(self):
        self.stub("doveadm", "#!/bin/sh\necho private-output\nexec sleep 30\n")
        result = self.check("--timing", "--json", "--service", "dovecot", "--service", "redis")
        self.assertEqual((result.returncode, result.stderr), (1, ""))
        report = json.loads(result.stdout)
        self.assertEqual(report["checks"], {"dovecot": "timeout", "redis": "ok"})
        self.assertEqual(set(report["duration_ms"]), set(report["checks"]))
        self.assertGreaterEqual(report["duration_ms"]["dovecot"], 1900)
        self.assertGreaterEqual(report["duration_ms"]["redis"], 0)
        self.assertNotIn("private-output", result.stdout)

        result, output = self.check_terminal("--verbose", "--timing", "--service", "redis", NO_COLOR="1")
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        header, row, _, summary = output.splitlines()
        self.assertEqual(header.split(), ["Service", "Result", "Elapsed"])
        self.assertEqual(row.split()[:2], ["redis", "ok"])
        self.assertEqual(row.index("ok"), header.index("Result"))
        self.assertGreaterEqual(int(row.strip().removesuffix(" ms").split()[-1]), 0)
        self.assertEqual(summary, "All selected checks passed.")

        result = self.check("--verbose", "--timing", "--service", "redis")
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        self.assertEqual(result.stdout.split()[:2], ["redis", "ok"])
        self.assertNotIn("Elapsed", result.stdout)
        self.assertTrue(result.stdout.endswith(" ms\n"))

    def test_help_and_invalid_arguments_do_not_probe(self):
        self.stub("curl", '#!/bin/sh\ntouch "$0.called"\n')
        for flag in ("-h", "--help"):
            result = self.check(flag)
            self.assertEqual(result.returncode, 0)
            self.assertIn("--json", result.stdout)
        for flags in (("--verbose", "--json"), ("--unknown",), ("--service",), ("--service", ""),
                      ("--service", "api dns"), ("--service", "*"), ("--service", "--json"),
                      ("--service", "api", "--service", "unknown"), ("--timing",),
                      ("--api-only", "--service", "redis"), ("--service", "api", "--api-only")):
            result = self.check(*flags)
            self.assertEqual(result.returncode, 2)
            self.assertEqual(result.stdout, "")
            self.assertIn("Usage", result.stderr)
        self.assertFalse((self.bin / "curl.called").exists())

    def test_bootstrap_requires_only_a_completed_local_200(self):
        for code, rc, ready in [(200, 0, True), (302, 0, False), (503, 0, False), (200, 28, False)]:
            with self.subTest(code=code, rc=rc):
                result = self.check("--api-only", TEST_API_STATUS=str(code), TEST_API_EXIT=str(rc),
                                    TEST_PROXY_EXIT="7", TEST_DNS_EXIT="1")
                self.assertEqual(result.returncode == 0, ready, result.stderr)

    def test_healthy_api_and_http_redirect(self):
        result = self.check(TEST_PROXY_STATUS="301")
        self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))

    def test_default_reports_first_failure_without_command_output(self):
        for env, reason in [
            ({"TEST_API_STATUS": "503", "TEST_PROXY_EXIT": "7"}, "api http_503"),
            ({"TEST_API_EXIT": "28"}, "api timeout"),
            ({"TEST_PROXY_STATUS": "502"}, "nginx http_502"),
            ({"TEST_PROXY_EXIT": "7"}, "nginx connection_failed"),
            ({"TEST_POSTFIX_EXIT": "1"}, "postfix failed"),
            ({"TEST_DOVEADM_EXIT": "2"}, "dovecot failed"),
            ({"TEST_RSPAMADM_EXIT": "3"}, "rspamd failed"),
            ({"TEST_REDIS_REPLY": "private response"}, "redis unexpected_reply"),
            ({"TEST_REDIS_EXIT": "1"}, "redis failed"),
            ({"TEST_DNS_EXIT": "1"}, "dns failed"),
        ]:
            with self.subTest(reason=reason):
                result = self.check(**env)
                self.assertEqual(result.returncode, 1)
                self.assertEqual(result.stdout, "")
                self.assertEqual(result.stderr, f"blue-mail-healthcheck: {reason}\n")

        self.stub("curl", "#!/bin/sh\necho unexpected-body\necho private-error >&2\n")
        self.stub("postfix", '#!/bin/sh\ntouch "$0.called"\n')
        result = self.check()
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stderr, "blue-mail-healthcheck: api unexpected_reply\n")
        self.assertFalse((self.bin / "postfix.called").exists())

    def test_stalled_service_command_is_bounded(self):
        self.stub("doveadm", "#!/bin/sh\necho private-error >&2\nexec sleep 30\n")
        result = self.check()
        self.assertEqual(result.returncode, 1)
        self.assertEqual(result.stderr, "blue-mail-healthcheck: dovecot timeout\n")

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
        self.assertNotEqual(self.check(TEST_REDIS_EXIT="1").returncode, 0)

    def test_postfix_must_be_running_even_when_stale_pid_is_alive(self):
        self.stub("cat", f"#!/bin/sh\necho {os.getpid()}\n")
        self.assertNotEqual(self.check(TEST_POSTFIX_EXIT="1").returncode, 0)
        self.assertEqual(self.check("--api-only", TEST_POSTFIX_EXIT="1").returncode, 0)

    def test_dns_failure_is_unhealthy_even_when_mail_services_are_running(self):
        self.assertNotEqual(self.check(TEST_DNS_EXIT="1").returncode, 0)


if __name__ == "__main__":
    unittest.main()
