#!/usr/bin/env python3
"""Exercise the installer's read-only CLI in an isolated project."""
import fcntl
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import shutil
import threading
import subprocess
import tempfile
import termios
import unicodedata
import unittest


SCRIPT = Path(__file__).resolve().parents[3] / "install.sh"


class InstallerCliTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="installer-cli-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.project = self.root / "mail project"
        self.calls = self.root / "calls"
        self.stub("docker", 'echo called >> "$HOME/calls"; exit 1')
        self.stub("systemctl", 'echo called >> "$HOME/calls"; exit 1')
        self.stub("sudo", 'echo called >> "$HOME/calls"; exit 1')

    def stub(self, name, body):
        path = self.root / name
        path.write_text("#!/bin/sh\nset -eu\n" + body + "\n")
        path.chmod(0o700)

    def cli(self, *args, piped=False, stdout=subprocess.PIPE, stderr=subprocess.PIPE, **variables):
        env = {"HOME": str(self.root), "PATH": f"{self.root}:/usr/bin:/bin",
               "BLUE_MAIL_DIR": self.project.name, "BLUE_MAIL_IMAGE": "private-image",
               **variables}
        command = ["bash", "-s", "--"] if piped else ["bash", str(SCRIPT)]
        result = subprocess.run([*command, *args], cwd=self.root, env=env, timeout=10,
                                input=SCRIPT.read_text() if piped else "", stdout=stdout, stderr=stderr,
                                text=True, start_new_session=True)
        self.assertNotIn("private-", (result.stdout or "") + (result.stderr or ""))
        return result

    def terminal_cli(self, *args, columns=80, stream="stdout", **options):
        master, slave = os.openpty()
        try:
            termios.tcsetwinsize(slave, (24, columns))
            result = self.cli(*args, **{stream: slave, "TERM": "xterm", **options})
            os.set_blocking(master, False)
            # A PTY may split even a short help page across several reads.
            with os.fdopen(master, "rb", buffering=0, closefd=False) as terminal:
                output = terminal.read().decode().replace("\r\n", "\n")
            self.assertNotIn("private-", output)
            return result, output
        finally:
            os.close(slave)
            os.close(master)

    def assert_fits(self, output, columns):
        for line in output.splitlines():
            width = sum(2 if unicodedata.east_asian_width(c) in "WF" else 1 for c in line)
            self.assertLessEqual(width, columns, line)

    def test_help_layout_follows_output_width_including_usage_errors(self):
        plain = self.cli("--help", TERM="xterm").stdout
        self.assertNotIn("\033", plain)
        for columns in (80, 76, 75, 52, 51, 40, 32):
            with self.subTest(columns=columns):
                result, output = self.terminal_cli("--help", columns=columns, piped=True, NO_COLOR="1")
                self.assertEqual((result.returncode, result.stderr), (0, ""))
                self.assert_fits(output, columns)
                self.assertEqual("".join(output.split()), "".join(plain.split()))
                if columns >= 76:
                    self.assertEqual(output, plain)
                else:
                    self.assertIn("BLUE_MAIL_PUBLIC_BASE_URL\n  访问地址", output)
        result, help_text = self.terminal_cli("--help", columns=40)
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        self.assertIn("\033[1mstatus\033[0m\n  只读检查", help_text)
        result, error = self.terminal_cli("private-action", columns=40, stream="stderr")
        self.assertEqual((result.returncode, result.stdout, error), (2, "", help_text))
        self.assertFalse(self.calls.exists())

    def project_fixture(self):
        self.project.mkdir()
        (self.project / ".env").write_text("BLUE_MAIL_HTTP_PORT=9180\nNOTE='private-setting'\n")
        (self.project / "docker-compose.yml").write_text("services: {}\n")
        self.stub("docker", r"""
echo "$*" >> "$HOME/calls"
if [ -n "${REAL_DOCKER:-}" ]; then
  case "$1" in inspect|port) exec "$REAL_DOCKER" "$@" ;; esac
  if [ "${REAL_COMPOSE:-}" = 1 ]; then
    case "$*" in
      'compose ps '*|'compose version'|'compose config') exec "$REAL_DOCKER" "$@" ;;
      'compose pull') exit 0 ;;
      'compose up -d') exit 17 ;;
    esac
  fi
fi
case "$*" in
  info) exit "${INFO_EXIT:-0}" ;;
  'compose version') exit "${VERSION_EXIT:-0}" ;;
  'compose ps --all --quiet blue-mail')
    [ "${PS_EXIT:-0}" = 0 ] || exit 1
    [ "$PWD" = "$HOME/mail project" ] || exit 1
    [ -z "${COMPOSE_PROJECT_NAME:-}${COMPOSE_FILE:-}${COMPOSE_ENV_FILES:-}${COMPOSE_DISABLE_ENV_FILE:-}${BLUE_MAIL_HTTP_PORT:-}" ] || exit 1
    echo "${CONTAINERS-test-container}" ;;
  'inspect --format '*' test-container')
    case "$3" in
      *'.Log'*) echo "${PROBE:-private-log}" ;;
      *) echo "${HEALTH:-healthy}"; echo started; echo "${BINDINGS-0.0.0.0:8081}" ;;
    esac ;;
  *) echo private-unexpected-command >&2; exit 1 ;;
esac""")
        self.stub("sleep", 'echo sleep >> "$HOME/calls"; exit 1')
        self.stub("curl", r"""
echo "$*" >> "$HOME/calls"
echo "${HTTP:-200}"
exit "${CURL_EXIT:-0}"
""")

    @unittest.skipUnless(shutil.which("docker") and shutil.which("curl"), "Docker CLI and curl required")
    def test_real_inspect_and_http_do_not_mix_container_generations(self):
        self.project_fixture()
        (self.root / "curl").unlink()
        requests = []
        start = "2026-12-28T01:02:03Z"
        state = {"Status": "running", "StartedAt": start, "Health": {"Status": "healthy"}}
        binding = {"HostIp": "127.0.0.1"}

        class Endpoint(BaseHTTPRequestHandler):
            def do_HEAD(self):
                self.send_response(200)
                self.send_header("API-Version", "1.44")
                self.end_headers()

            def do_GET(self):
                if self.path == "/readyz":
                    requests.append("readyz")
                    change()
                    self.send_response(200)
                    self.end_headers()
                elif self.path.endswith("/containers/test-container/json"):
                    requests.append("inspect")
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.end_headers()
                    ports = {"80/tcp": [binding]}
                    self.wfile.write(json.dumps({"Id": "test-container", "State": state,
                                                 "NetworkSettings": {"Ports": ports}}).encode())
                else:
                    self.send_error(404)

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), Endpoint)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        env = dict(REAL_DOCKER=shutil.which("docker"), DOCKER_HOST=f"tcp://127.0.0.1:{server.server_port}")
        for event, change in (
            ("stable", lambda: None),
            ("restart", lambda: state.update(StartedAt="2026-12-28T01:02:04Z")),
            ("unhealthy", lambda: state["Health"].update(Status="unhealthy")),
            ("port changed", lambda: binding.update(HostPort=str(server.server_port + 1))),
            ("json restart", lambda: state.update(StartedAt="2026-12-28T01:02:04Z")),
            ("directory moved", lambda: self.project.rename(self.root / "displaced")),
        ):
            with self.subTest(event=event):
                requests.clear()
                state.update(StartedAt=start, Health={"Status": "healthy"})
                binding.update(HostPort=str(server.server_port))
                args = ["--json"] if event == "json restart" else []
                result = self.cli("status", *args, **env)
                self.assertEqual(result.returncode, 0 if event == "stable" else 1, result.stderr)
                self.assertEqual(requests, ["inspect", "readyz", "inspect"])
                if event == "json restart":
                    self.assert_status_json(result, "state_changed", container="healthy", port=server.server_port, code=200)
                elif event != "stable":
                    self.assertNotIn("已就绪", result.stdout)
                    self.assertIn("变化", result.stderr)

    def compose_fixture(self):
        docker = shutil.which("docker")
        if not docker or subprocess.run([docker, "compose", "version"], capture_output=True, timeout=10).returncode:
            self.skipTest("Docker Compose v2 required")
        self.project_fixture()
        (self.project / ".env").write_text("COMPOSE_PROJECT_NAME=mail\n")
        (self.project / "docker-compose.yml").write_text("services:\n  blue-mail:\n    image: example.invalid/mail:1\n")
        labels = {"com.docker.compose.project": "mail", "com.docker.compose.service": "blue-mail",
                  "com.docker.compose.project.working_dir": str(self.project),
                  "com.docker.compose.container-number": "1", "com.docker.compose.oneoff": "False",
                  "com.docker.compose.config-hash": "fixture"}
        item = {"Id": "abc123", "Names": ["/mail-blue-mail-1"], "State": "running", "Labels": labels}
        state = {"Status": "running", "Running": True, "StartedAt": "2026-12-28T01:02:03Z",
                 "Health": {"Status": "healthy"}}
        ports = {"80/tcp": [{"HostIp": "127.0.0.1", "HostPort": "8081"}]}
        network = {"Ports": ports}

        class Engine(BaseHTTPRequestHandler):
            def do_HEAD(self):
                self.send_response(200)
                self.send_header("API-Version", "1.47")
                self.end_headers()

            def do_GET(self):
                if self.path.split("?")[0].endswith("/containers/json"):
                    data = [item]
                elif self.path.endswith("/containers/abc123/json"):
                    data = {"Id": item["Id"], "Name": item["Names"][0], "State": state,
                            "Config": {"Labels": labels}, "NetworkSettings": network,
                            "HostConfig": {}, "Created": "2026-12-27T02:00:00Z"}
                else:
                    self.send_error(404)
                    return
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(json.dumps(data).encode())

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), Engine)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        env = dict(REAL_DOCKER=docker, REAL_COMPOSE="1", DOCKER_HOST=f"tcp://127.0.0.1:{server.server_port}")
        return env, labels, state, network

    def test_real_inspect_preserves_health_when_ports_are_null(self):
        env, _, state, network = self.compose_fixture()
        network["Ports"] = None
        state.update(Status="exited", Running=False)
        self.assert_status_json(self.cli("status", "--json", **env), "container_not_ready", container="exited")
        state.update(Status="running", Running=True)
        self.assert_status_json(self.cli("status", "--json", "--container-only", **env),
                                "container_only", ok=True, container="healthy")
        self.assert_status_json(self.cli("status", "--json", "--require-http", **env),
                                "port_unavailable", container="healthy")
        self.assertNotIn("/readyz", self.calls.read_text())

    def test_real_compose_ps_cannot_select_a_different_directory_with_the_same_project_name(self):
        env, labels, _, _ = self.compose_fixture()
        other = self.root / "private-copy" / self.project.name
        other.mkdir(parents=True)
        alias = self.root / "alias"
        alias.symlink_to(self.project, target_is_directory=True)
        for directory in (self.project, alias, other):
            with self.subTest(directory=directory):
                labels["com.docker.compose.project.working_dir"] = str(directory)
                result = self.cli("status", "--json", **env)
                if directory == other:
                    self.assert_status_json(result, "project_mismatch")
                    result = self.cli("status", "--container-only", **env)
                    self.assertEqual(result.returncode, 1)
                    self.assertIn("项目目录", result.stderr)
                    self.assertNotIn("/readyz", self.calls.read_text())
                else:
                    self.assert_status_json(result, "ready", ok=True, container="healthy", port=8081, code=200)
                self.calls.unlink()

        # Catch the collision while rollback is still possible, before Compose up.
        labels["com.docker.compose.project.working_dir"] = str(other)
        before = {p.name: p.read_bytes() for p in self.project.iterdir()}
        result = self.cli("upgrade", BLUE_MAIL_IMAGE="example.invalid/mail:1", **env)
        self.assertEqual(result.returncode, 1)
        self.assertIn("项目目录与当前安装目录不符", result.stderr)
        calls = self.calls.read_text()
        self.assertIn("compose ps --all --quiet blue-mail", calls)
        self.assertNotIn("compose up", calls)
        self.assertTrue({p.name: p.read_bytes() for p in self.project.iterdir()} == before)
        labels["com.docker.compose.project.working_dir"] = str(alias)
        result = self.cli("upgrade", BLUE_MAIL_IMAGE="example.invalid/mail:1", **env)
        self.assertEqual(result.returncode, 17)  # Reached the stubbed up command.
        self.assertIn("compose up -d", self.calls.read_text())

    def test_status_reads_actual_port_once_and_leaves_project_untouched(self):
        self.project_fixture()

        def snapshot():
            return {p: (p.stat().st_ino, p.stat().st_mtime_ns, p.read_bytes())
                    for p in self.project.iterdir()}

        before = snapshot()
        for action in ("status", "--status"):
            result = self.cli(action, piped=action == "status", COMPOSE_PROJECT_NAME="other",
                              COMPOSE_FILE="unrelated", COMPOSE_ENV_FILES="external", COMPOSE_DISABLE_ENV_FILE="1",
                              BLUE_MAIL_HTTP_PORT="8888", BINDINGS="0.0.0.0:8081\n[::]:8081")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("已就绪", result.stdout)
            self.assertIn("8081", result.stdout)
            self.assertEqual(result.stderr, "")
            self.assertEqual(snapshot(), before)
            self.assertFalse(list(self.root.glob("blue-mail-backup-*")))
            calls = self.calls.read_text().splitlines()
            self.assertEqual([line.split()[0] for line in calls], ["info", "compose", "inspect", "-q", "inspect"])
            self.assertEqual(calls[-2], "-q --noproxy * -s -m 3 -o /dev/null -w %{http_code} http://127.0.0.1:8081/readyz")
            self.calls.unlink()

    def assert_status_json(self, result, reason, *, ok=False, container=None, port=None, code=None, probe=None):
        self.assertEqual((result.returncode, result.stderr), (0 if ok else 1, ""))
        self.assertEqual(len(result.stdout.splitlines()), 1)
        self.assertEqual(json.loads(result.stdout), {
            "ok": ok, "reason": reason, "container": container,
            "http_port": port, "http_status": code, "probe": probe,
        })

    def test_status_json_handles_project_and_docker_failures(self):
        self.stub("id", "echo 0")
        self.assert_status_json(self.cli("status", "--json"), "docker_unavailable")
        self.assertFalse(self.project.exists())
        self.stub("docker", 'test "$1" = info')
        self.assert_status_json(self.cli("status", "--json"), "project_invalid")
        self.project_fixture()
        fd = os.open(self.project, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            self.assert_status_json(self.cli("status", "--json"), "project_busy")
        finally:
            os.close(fd)
        for options, reason in (({"PS_EXIT": "1", "VERSION_EXIT": "1"}, "compose_unavailable"),
                                ({"PS_EXIT": "1"}, "query_failed"),
                                ({"CONTAINERS": ""}, "container_missing"),
                                ({"CONTAINERS": "private-first\nprivate-second"}, "container_ambiguous"),
                                ({"CONTAINERS": "private-missing"}, "inspect_failed")):
            with self.subTest(reason=reason):
                self.assert_status_json(self.cli("--status", "--json", **options), reason)
        (self.project / ".env").write_text("COMPOSE_FILE=private-target\n")
        self.assert_status_json(self.cli("status", "--json"), "project_invalid")

    def test_status_json_reports_only_validated_measurements(self):
        self.project_fixture()
        for options, reason, port, code in (
            ({}, "ready", 8081, 200),
            ({"BINDINGS": "::1:65535", "HTTP": "503"}, "http_status", 65535, 503),
            ({"BINDINGS": "127.0.0.1:private-port"}, "port_unavailable", None, None),
            ({"HTTP": '200"private-body'}, "unexpected_reply", 8081, None),
            ({"CURL_EXIT": "28"}, "timeout", 8081, None),
            ({"CURL_EXIT": "7"}, "connection_failed", 8081, None),
        ):
            with self.subTest(reason=reason):
                result = self.cli("status", "--json", piped=True, BLUE_MAIL_HTTP_PORT="private-port",
                                  probe_detail="private-log", health="private-state", **options)
                self.assert_status_json(result, reason, ok=reason == "ready", container="healthy", port=port, code=code)
        result, output = self.terminal_cli("status", "--json", columns=32)
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        self.assertEqual(output, self.cli("status", "--json").stdout)

    def test_status_json_filters_container_state_and_diagnostic_output(self):
        self.project_fixture()
        for health, diagnostic, probe in (
            ("starting", "", None), ("no_healthcheck", "", None),
            ('private-"state', "", None), ("unhealthy", "blue-mail-healthcheck: redis timeout\nprivate-log", None),
            ("unhealthy", "blue-mail-healthcheck: api http_503", {"service": "api", "result": "http_503"}),
        ):
            with self.subTest(health=health):
                result = self.cli("status", "--json", HEALTH=health, PROBE=diagnostic)
                self.assert_status_json(result, "container_not_ready", probe=probe,
                                        container="unknown" if health.startswith("private-") else health)
        self.assertNotIn("/readyz", self.calls.read_text())

    def test_simultaneous_status_checks_share_the_directory_but_exclude_writers(self):
        self.project_fixture()
        # Start the second reader while the first one is waiting on HTTP.
        self.stub("curl", '''test ! -e "$HOME/second"
exec 8<.
if flock -n 8; then exit 7; fi
BLUE_MAIL_DIR="$PWD" bash "$INSTALLER" status --container-only --json > "$HOME/second"
echo 200''')
        result = self.cli("status", "--json", INSTALLER=str(SCRIPT))
        self.assert_status_json(result, "ready", ok=True, container="healthy", port=8081, code=200)
        second = json.loads((self.root / "second").read_text())
        self.assertEqual((second["ok"], second["reason"]), (True, "container_only"))
        fd = os.open(self.project, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        finally:
            os.close(fd)

    def test_http_policy_is_explicit_when_curl_is_unavailable(self):
        self.project_fixture()
        (self.root / "curl").unlink()
        for tool in ("bash", "dirname", "flock", "awk"):
            (self.root / tool).symlink_to(shutil.which(tool))
        env = dict(PATH=str(self.root), http_policy="container-only")
        result = self.cli("status", "--json", **env)
        self.assert_status_json(result, "curl_missing", ok=True, container="healthy")
        result = self.cli("status", "--require-http", "--json", piped=True, **env)
        self.assert_status_json(result, "curl_missing", container="healthy")
        result = self.cli("status", "--require-http", **env)
        self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.assertIn("请安装 curl", result.stderr)
        self.assertNotIn("/readyz", self.calls.read_text())

    def test_container_only_still_checks_health_and_reports_safe_probe_details(self):
        self.project_fixture()
        result = self.cli("status", "--container-only", BINDINGS="", HTTP="503")
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        self.assertIn("已跳过宿主 HTTP 检查", result.stdout)
        result = self.cli("--status", "--json", "--container-only", BINDINGS="", piped=True)
        self.assert_status_json(result, "container_only", ok=True, container="healthy")
        result = self.cli("status", "--container-only", "--json", HEALTH="unhealthy",
                          PROBE="blue-mail-healthcheck: dns timeout")
        self.assert_status_json(result, "container_not_ready", container="unhealthy",
                                probe={"service": "dns", "result": "timeout"})
        self.assertNotIn("/readyz", self.calls.read_text())
        result = self.cli("status", "--json", "--require-http", HTTP="503")
        self.assert_status_json(result, "http_status", container="healthy", port=8081, code=503)
        result = self.cli("status", "--require-http", "--json")
        self.assert_status_json(result, "ready", ok=True, container="healthy", port=8081, code=200)

    def test_status_groups_results_on_the_reporting_terminal_only(self):
        self.project_fixture()
        result, output = self.terminal_cli("status", piped=True)
        self.assertEqual((result.returncode, result.stderr), (0, ""))
        self.assertEqual(output, "\033[1;32m服务已就绪。\033[0m\n  容器健康，宿主 HTTP 端口 8081 的 /readyz 返回 HTTP 200。\n")
        failure = dict(HEALTH="unhealthy", PROBE="blue-mail-healthcheck: dovecot connection_failed")
        result, output = self.terminal_cli("status", stream="stderr", **failure)
        self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.assertEqual(output, "\033[1;33m服务未就绪。\033[0m\n  容器状态为 unhealthy。\n\n"
                                 "\033[1m最近一次容器健康检查\033[0m\n  dovecot connection_failed\n")
        for override in ({"TERM": "dumb"}, {"NO_COLOR": "1"}):
            result, output = self.terminal_cli("status", stream="stderr", **override, **failure)
            self.assertEqual(output, self.cli("status", **failure).stderr)
        self.assertNotIn("\033", self.cli("status", TERM="xterm", **failure).stderr)

    def test_narrow_status_preserves_port_http_and_probe_details(self):
        self.project_fixture()
        for options in ({}, {"HEALTH": "private-state"}, {"HEALTH": "no_healthcheck"},
                        {"BINDINGS": ""}, {"CURL_EXIT": "28"},
                        {"HTTP": "503"}, {"HTTP": "invalid"}, {"CURL_EXIT": "7"},
                        {"HEALTH": "unhealthy", "PROBE": "blue-mail-healthcheck: dovecot connection_failed"}):
            with self.subTest(options=options):
                env = {"BINDINGS": "127.0.0.1:65535", **options}
                stream = "stderr" if options else "stdout"
                result, output = self.terminal_cli("status", columns=32, stream=stream, NO_COLOR="1", **env)
                self.assertEqual(result.returncode, 1 if options else 0)
                self.assert_fits(output, 32)
                plain = getattr(self.cli("status", **env), stream)
                self.assertEqual("".join(output.split()), "".join(plain.replace("：", "").split()))

    def test_status_refuses_missing_or_ambiguous_projects(self):
        self.assertEqual(self.cli("status").returncode, 1)
        self.assertFalse(self.project.exists())
        self.project_fixture()
        for name in ("docker-compose.restore.json", "compose.yaml", "docker-compose.override.yaml"):
            file = self.project / name
            file.touch()
            if "override" in name:
                (self.project / "compose.override.yaml").touch()
            self.assertEqual(self.cli("status").returncode, 1)
            file.unlink()
        (self.project / ".env").write_text("export COMPOSE_FILE: private-target\n")
        self.assertEqual(self.cli("status").returncode, 1)
        self.assertNotIn("compose ps", self.calls.read_text())
        self.assertFalse(list(self.root.glob("blue-mail-backup-*")))

    def test_status_reports_only_known_failures_without_retry_or_logs(self):
        self.project_fixture()
        for options, message in (({"HEALTH": "starting"}, "starting"),
                                 ({"HEALTH": "unhealthy", "PROBE": "blue-mail-healthcheck: redis timeout"}, "redis timeout"),
                                 ({"HEALTH": "unhealthy"}, "unhealthy"),
                                 ({"HEALTH": "private-state"}, "无法识别"),
                                 ({"CONTAINERS": ""}, "找不到"),
                                 ({"CONTAINERS": "test-container\nsecond"}, "多个"),
                                 ({"BINDINGS": "192.0.2.10:8081"}, "端口"),
                                 ({"BINDINGS": "0.0.0.0:88888"}, "端口"),
                                 ({"BINDINGS": "127.0.0.1:8081\n0.0.0.0:9081"}, "端口"),
                                 ({"HTTP": "302"}, "HTTP 302"),
                                 ({"CURL_EXIT": "28"}, "超时")):
            with self.subTest(options=options):
                result = self.cli("status", **options)
                self.assertEqual(result.returncode, 1)
                self.assertIn(message, result.stderr)
                calls = self.calls.read_text()
                self.assertNotIn("sleep", calls)
                self.assertNotIn("compose logs", calls)
                self.assertLessEqual(calls.count("inspect --format"), 2 if options.get("HEALTH") == "unhealthy" else 1)
                self.assertEqual("/readyz" in calls, "HTTP" in options or "CURL_EXIT" in options)
                self.calls.unlink()

    def test_status_only_queries_plugin_version_when_compose_fails(self):
        self.project_fixture()
        for version_exit, message in (("1", "Compose v2"), ("0", "无法查询")):
            result = self.cli("status", PS_EXIT="1", VERSION_EXIT=version_exit)
            self.assertEqual(result.returncode, 1)
            self.assertIn(message, result.stderr)
            self.assertEqual(self.calls.read_text().splitlines(), [
                "info", "compose ps --all --quiet blue-mail", "compose version"])
            self.calls.unlink()

    def test_status_does_not_start_an_unavailable_daemon(self):
        self.project_fixture()
        self.stub("id", "echo 0")
        self.assertEqual(self.cli("status", INFO_EXIT="1").returncode, 1)
        self.assertEqual(self.calls.read_text().splitlines(), ["info"])

    def test_help_never_starts_installation_or_uses_environment_values(self):
        for args in (("--help",), ("-h",), ("help",), ("install", "--help"), ("--upgrade", "-h")):
            with self.subTest(args=args):
                result = self.cli(*args, piped=args[0] == "install")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("upgrade", result.stdout)
                self.assertIn("BLUE_MAIL_DIR", result.stdout)
                self.assertEqual(result.stderr, "")
                self.assertFalse(self.calls.exists())
                self.assertFalse(self.project.exists())

    def test_invalid_arguments_are_rejected_before_docker(self):
        for args in (("private-action",), ("install", "--dry-run"), ("upgrade", "--dry-run"),
                     ("--upgrade", "v1.0.0", "private-extra"), ("install", "--json"), ("upgrade", "--json"),
                     ("status", "--json", "--json"), ("status", "--json", "private-extra"),
                     ("status", "--require-http", "--container-only"), ("status", "--container-only", "--require-http"),
                     ("status", "--require-http", "--require-http"), ("install", "--container-only"),
                     ("upgrade", "--require-http")):
            with self.subTest(args=args):
                result = self.cli(*args)
                self.assertEqual(result.returncode, 2)
                self.assertIn("用法", result.stderr)
                self.assertEqual(result.stdout, "")
                self.assertFalse(self.calls.exists())
                self.assertFalse(self.project.exists())


if __name__ == "__main__":
    unittest.main()
