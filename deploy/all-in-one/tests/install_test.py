#!/usr/bin/env python3
"""Run the installer in an isolated directory without starting Docker."""
import base64
import fcntl
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile
import termios
import threading
import unittest

SCRIPT = Path(__file__).resolve().parents[3] / "install.sh"


class InstallTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="blue-mail-install-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.install = self.root / "instance"
        self.stub("docker", """case "$1 $2" in
  'compose pull') rm -f "$HOME/started" ;;
  'compose up') : > "$HOME/started" ;;
  'compose ps')
    if [ ! -e "$HOME/started" ]; then
      echo "${TEST_EXISTING_ID:-}"; exit "${TEST_EXISTING_PS_EXIT:-0}"
    fi
    [ "${TEST_PS_EXIT:-0}" = 0 ] || { echo private-error >&2; exit 1; }
    echo "${TEST_CONTAINER_ID-container-id}" ;;
  'compose logs') touch "$HOME/logs-called"; echo private-application-log ;;
  "inspect --format") if [ -n "${TEST_DOCKER_CLI:-}" ]; then exec "$TEST_DOCKER_CLI" "$@"; fi
    [ "$4" = container-id ] || exit 1
    [ "${TEST_INSPECT_EXIT:-0}" = 0 ] || { echo private-error >&2; exit 1; }
    case "$3" in
      *'.Log'*) printf '%s\n' "${TEST_PROBE:-}" ;;
      *'.StartedAt'*)
        echo "${TEST_HEALTH:-healthy}"
        if [ -e "$HOME/restart" ]; then echo restarted; else echo started; fi
        port=$(awk -F= '/^BLUE_MAIL_HTTP_PORT=/ {print $2; exit}' .env)
        echo "${TEST_BINDINGS-0.0.0.0:$port}" ;;
      *) echo "${TEST_PROJECT-checked}" ;;
    esac ;;
esac""")
        self.stub("curl", 'echo "${TEST_HTTP:-200}"; exit "${TEST_CURL_EXIT:-0}"')
        self.stub("sleep", "exit 0")

    def stub(self, name, body):
        path = self.root / name
        path.write_text("#!/bin/sh\n" + body + "\n")
        path.chmod(0o755)

    def run_script(self, action="install", script=SCRIPT, *, stdout=subprocess.PIPE,
                   stderr=subprocess.PIPE, **overrides):
        env = {
            "HOME": str(self.root),
            "PATH": f"{self.root}:/usr/bin:/bin",
            "BLUE_MAIL_DIR": self.install.name,
            "BLUE_MAIL_ADMIN_EMAIL": "admin@example.test",
            **overrides,
        }
        return subprocess.run(
            ["bash", str(script), action], cwd=self.root, env=env,
            stdout=stdout, stderr=stderr, text=True, timeout=10, start_new_session=True,
        )

    def open_terminal(self):
        # Attach one output stream at a time, without a controlling tty or input.
        master, slave = os.openpty()
        os.set_blocking(master, False)
        terminal = os.fdopen(master, "rb", buffering=0)
        self.addCleanup(terminal.close)
        self.addCleanup(os.close, slave)
        return terminal, slave

    def test_terminal_steps_and_summary_respect_redirects(self):
        terminal, slave = self.open_terminal()
        self.stub("curl", 'if [ -f ready ]; then echo 200; else touch ready; echo 503; fi')
        env = dict(TERM="xterm", BLUE_MAIL_ADMIN_PASSWORD="fixture-only",
                   BLUE_MAIL_PUBLIC_BASE_URL="https://mail.example.test")
        for action, title in (("install", "安装完成。"), ("upgrade", "升级完成。")):
            result = self.run_script(action, stdout=slave, **env)
            self.assertEqual(result.returncode, 0, result.stderr)
            output = terminal.read().decode()
            for number in range(1, 7):
                self.assertIn(f"[{number}/6]", output)
            self.assertIn(f"\033[1;32m{title}\033[0m", output)
            self.assertNotIn("fixture-only", output)
            self.assertIn("\033[4mhttps://mail.example.test\033[0m", output)
            if action == "install":
                self.assertIn("管理后台\033[0m    \033[4mhttps://mail.example.test/admin\033[0m\r\n", output)
                self.assertIn("\033[1;33m未配置\033[0m", output)
                self.assertIn("HTTP-01、DNS-01", output)
                self.assertIn("# 日志\033[0m\r\n  docker compose logs -f blue-mail\r\n", output)
                self.assertIn("\r\n  docker compose pull && docker compose up -d\r\n", output)
                self.assertIn("就绪检查   1 / 40\r\033[K", output)
            else:
                self.assertNotIn("就绪检查", output)
                self.assertIn("原镜像\033[0m      ghcr.io/", output)
                self.assertIn("新镜像\033[0m      ghcr.io/", output)
                self.assertIn("\033[1;33m回滚\033[0m\r\n", output)
                self.assertIn("BLUE_MAIL_IMAGE 改回原镜像", output)
                self.assertTrue(output.endswith("\r\n  docker compose up -d\r\n"))

        for option in ({"NO_COLOR": "1"}, {"TERM": "dumb"}):
            result = self.run_script("upgrade", stdout=slave, **(env | option))
            self.assertEqual(result.returncode, 0, result.stderr)
            output = terminal.read().decode()
            self.assertIn("==> 检查 Docker", output)
            self.assertIn("  版本        ghcr.io/", output)
            self.assertIn(f"回滚：把 {self.install.resolve()}/.env 里的 BLUE_MAIL_IMAGE 改回", output)
            self.assertNotIn("\033", output)

        result = self.run_script(BLUE_MAIL_HTTP_PORT="invalid", stderr=slave, **env)
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("\033", result.stdout)
        self.assertIn("\033[1;31m错误：\033[0m", terminal.read().decode())

    def test_readiness_diagnostics_follow_stderr_only(self):
        terminal, slave = self.open_terminal()
        env = dict(TERM="xterm", TEST_HEALTH="unhealthy",
                   TEST_PROBE="blue-mail-healthcheck: redis unexpected_reply")
        result = self.run_script(stdout=slave, **env)
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue("\033" in terminal.read().decode())
        self.assertNotIn("\033", result.stderr)
        self.assertIn("服务未就绪。容器状态为 unhealthy。\n最近一次容器健康检查：redis unexpected_reply\n",
                      result.stderr)

        result = self.run_script(stderr=slave, **env)
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("\033", result.stdout)
        output = terminal.read().decode()
        self.assertIn("\033[1;33m服务未就绪。\033[0m\r\n  容器状态为 unhealthy。\r\n", output)
        self.assertIn("\033[1m最近一次容器健康检查\033[0m\r\n  redis unexpected_reply\r\n", output)
        self.assertIn("\033[1m查看容器状态和日志\033[0m\r\n  安装目录：", output)
        self.assertIn("\r\n  docker compose ps --all blue-mail\r\n  docker compose logs --tail 40 blue-mail\r\n", output)

        for option in ({"NO_COLOR": "1"}, {"TERM": "dumb"}):
            result = self.run_script(stderr=slave, **(env | option))
            self.assertNotEqual(result.returncode, 0)
            output = terminal.read().decode()
            self.assertNotIn("\033", output)
            self.assertIn("最近一次容器健康检查：redis unexpected_reply", output)
        self.assertFalse((self.root / "logs-called").exists())

    def test_narrow_terminal_keeps_values_and_rollback_commands_on_separate_lines(self):
        terminal, slave = self.open_terminal()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 48, 0, 0))
        env = dict(TERM="xterm", BLUE_MAIL_PUBLIC_BASE_URL="https://mail.example.test:8443")
        result = self.run_script(stdout=slave, **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        output = terminal.read().decode()
        password = self.config()["BLUE_MAIL_ADMIN_PASSWORD"]
        self.assertEqual(output.count(password), 1)
        self.assertTrue(f"管理员密码\033[0m\r\n  {password}\r\n  \033[1;33m已写入" in output)
        self.assertTrue("管理后台\033[0m\r\n  \033[4mhttps://mail.example.test:8443/admin\033[0m\r\n" in output)
        self.assertTrue("邮件服务\r\n  （25/465/587/993/995）" in output)
        self.assertTrue("\r\n  docker compose pull && docker compose up -d\r\n" in output)

        result = self.run_script("upgrade", stdout=slave, **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        output = terminal.read().decode()
        self.assertFalse(password in output)
        for label in ("原镜像", "新镜像"):
            self.assertIn(f"{label}\033[0m\r\n  ghcr.io/", output)
        self.assertIn(".env\r\n     将 BLUE_MAIL_IMAGE 改回原镜像。", output)
        self.assertTrue(output.endswith("\r\n  docker compose up -d\r\n"))

    def test_terminal_domain_and_first_login_details(self):
        terminal, slave = self.open_terminal()
        env = dict(TERM="xterm", BLUE_MAIL_HOSTNAME="mail.example.test",
                   BLUE_MAIL_PUBLIC_BASE_URL="https://mail.example.test:8443")
        result = self.run_script(stdout=slave, **env)
        self.assertEqual(result.returncode, 0, result.stderr)
        output = terminal.read().decode()
        password = self.config()["BLUE_MAIL_ADMIN_PASSWORD"]
        # Keep the generated value out of assertion diagnostics, even on failure.
        self.assertEqual(output.count(password), 1)
        self.assertTrue(f"{password}\r\n              \033[1;33m已写入 .env" in output)
        self.assertTrue("https://mail.example.test:8443/admin\033[0m\r\n" in output)
        self.assertTrue("邮件域名\033[0m    mail.example.test\r\n" in output)
        self.assertTrue("MX / SPF / DKIM / DMARC" in output)
        self.assertFalse("未配置" in output)

        result = self.run_script(**env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(password in result.stdout)
        self.assertFalse("\033" in result.stdout)
        self.assertTrue("证书在后台 https://mail.example.test:8443/admin 的「域名证书」里配置" in result.stdout)

    def config(self):
        return dict(line.split("=", 1) for line in (self.install / ".env").read_text().splitlines()
                    if line.startswith("BLUE_MAIL_"))

    def test_readiness_requires_healthy_container_and_http_200(self):
        for env, detail in (
            ({"TEST_HTTP": "301", "BLUE_MAIL_HTTP_PORT": "8081"}, "端口 8081 的 /readyz 返回 HTTP 301"),
            ({"TEST_CURL_EXIT": "28"}, "/readyz 响应超时"),
            ({"TEST_CURL_EXIT": "7"}, "无法访问宿主 HTTP 端口"),
            ({"TEST_HEALTH": "starting"}, "容器状态为 starting"),
            ({"TEST_HEALTH": "unhealthy"}, "容器状态为 unhealthy"),
            ({"TEST_HEALTH": "exited"}, "容器状态为 exited"),
            ({"TEST_HEALTH": "no_healthcheck"}, "容器未配置健康检查"),
            ({"TEST_INSPECT_EXIT": "1"}, "无法读取容器状态"),
            ({"TEST_HTTP": "private-html"}, "/readyz 响应无法识别"),
        ):
            with self.subTest(env=env):
                result = self.run_script(**env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("启动失败", result.stderr)
                self.assertIn(detail, result.stderr)
                self.assertIn("docker compose logs --tail 40 blue-mail", result.stderr)
                self.assertNotIn("private-", result.stdout + result.stderr)
                self.assertFalse((self.root / "logs-called").exists())

    def test_install_never_probes_an_unpublished_port(self):
        self.stub("curl", 'touch "$HOME/probed"; echo 200')
        for bindings in ("", "127.0.0.1:8081", "192.0.2.1:80"):
            with self.subTest(bindings=bindings):
                result = self.run_script(TEST_BINDINGS=bindings)
                self.assertEqual(result.returncode, 1)
                self.assertIn("端口 80", result.stderr)
                self.assertFalse((self.root / "probed").exists())

    def test_upgrade_rechecks_after_http_and_retries_with_the_configured_port(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.stub("curl", '''for url do :; done
echo "$url" >> "$HOME/probes"
touch "$HOME/restart"
echo 200''')
        result = self.run_script("upgrade", TEST_BINDINGS="0.0.0.0:8080\n[::]:8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / "probes").read_text().splitlines(), ["http://[::1]:8180/readyz"] * 2)
        self.assertEqual(self.config()["BLUE_MAIL_HTTP_PORT"], "8180")

    def test_install_reports_only_known_health_probe_output(self):
        valid = "blue-mail-healthcheck: redis unexpected_reply"
        for probe, expected in ((valid, True), ("", False), ("private-old-healthcheck", False),
                                (valid + "\nprivate-log-line", False),
                                ("blue-mail-healthcheck: api private-value", False)):
            with self.subTest(probe=probe):
                result = self.run_script(TEST_HEALTH="unhealthy", TEST_PROBE=probe)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual("最近一次容器健康检查：redis unexpected_reply" in result.stderr, expected)
                self.assertNotIn("private-", result.stdout + result.stderr)
                self.assertFalse((self.root / "logs-called").exists())

    @unittest.skipUnless(shutil.which("docker"), "Docker CLI unavailable")
    def test_real_docker_inspect_renders_container_state_and_last_health_log(self):
        state = {}

        class InspectAPI(BaseHTTPRequestHandler):
            def do_HEAD(self):
                if self.path != "/_ping":
                    self.send_error(404)
                    return
                self.send_response(200)
                self.send_header("API-Version", "1.44")
                self.end_headers()

            def do_GET(self):
                if not self.path.endswith("/containers/container-id/json"):
                    self.send_error(404)
                    return
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                ports = {"80/tcp": [{"HostIp": "::", "HostPort": "80"}]}
                self.wfile.write(json.dumps({"Id": "container-id", "State": state,
                                             "NetworkSettings": {"Ports": ports}}).encode())

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), InspectAPI)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        env = dict(TEST_DOCKER_CLI=shutil.which("docker"), DOCKER_HOST=f"tcp://127.0.0.1:{server.server_port}")
        self.stub("curl", 'for url do :; done; echo "$url" >> "$HOME/probes"; echo 200')
        for state_fixture, detail in (
            ({"Status": "running", "Health": {"Status": "healthy"}}, None),
            ({"Status": "exited", "Health": {"Status": "healthy"}}, "容器状态为 exited"),
            ({"Status": "running"}, "容器未配置健康检查"),
            ({"Status": "running", "Health": {"Status": "unhealthy", "Log": [
                {"Output": "blue-mail-healthcheck: api http_503\n"},
                {"Output": "blue-mail-healthcheck: dns failed\n"},
            ]}}, "最近一次容器健康检查：dns failed"),
        ):
            with self.subTest(detail=detail):
                state.clear()
                state.update(state_fixture, StartedAt="2026-12-28T01:02:03Z")
                result = self.run_script(**env)
                self.assertEqual(result.returncode == 0, detail is None, result.stderr)
                if detail is not None:
                    self.assertIn(detail, result.stderr)
                self.assertNotIn("http_503", result.stderr)
        self.assertEqual((self.root / "probes").read_text().splitlines(), ["http://[::1]:80/readyz"])

    def test_existing_container_requires_a_successful_project_check_before_up(self):
        self.install.mkdir()
        env = self.install / ".env"
        env.write_text("BLUE_MAIL_HTTP_PORT=8180\n")
        for options in ({"TEST_EXISTING_PS_EXIT": "1"}, {"TEST_EXISTING_ID": "first\nsecond"},
                        {"TEST_INSPECT_EXIT": "1"}, {"TEST_PROJECT": ""},
                        {"TEST_PROJECT": "checked\nproject=/private-other/"}):
            with self.subTest(options=options):
                result = self.run_script("upgrade", **{"TEST_EXISTING_ID": "container-id", **options})
                self.assertEqual(result.returncode, 1)
                self.assertNotIn("private-", result.stderr)
                self.assertFalse((self.root / "started").exists())
                self.assertEqual(list(self.install.iterdir()), [env])
                self.assertTrue(env.read_text() == "BLUE_MAIL_HTTP_PORT=8180\n")
        # Older Compose containers might have no working directory label.
        result = self.run_script("upgrade", TEST_EXISTING_ID="container-id")
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_install_distinguishes_missing_container_from_docker_query_failure(self):
        for env, detail in (({"TEST_CONTAINER_ID": ""}, "找不到启动后的 blue-mail 容器"),
                            ({"TEST_PS_EXIT": "1"}, "无法查询启动后的 blue-mail 容器")):
            with self.subTest(env=env):
                result = self.run_script(**env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(detail, result.stderr)
                self.assertNotIn("private-", result.stdout + result.stderr)

    def test_install_refuses_directory_replaced_before_lock(self):
        self.stub("flock", '''set -eu
mv "$HOME/instance" "$HOME/displaced"
mkdir "$HOME/instance"
exec /usr/bin/flock "$@"''')
        result = self.run_script()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("安装目录已被替换", result.stderr)
        self.assertFalse(list(self.install.iterdir()))
        self.assertFalse(list((self.root / "displaced").iterdir()))

    def test_no_docker_without_terminal_does_not_download_installer(self):
        (self.root / "docker").unlink()
        (self.root / "bash").symlink_to("/bin/bash")
        (self.root / "sh").symlink_to("/bin/sh")
        self.stub("curl", 'echo attempted > "$HOME/download"')
        result = self.run_script(PATH=str(self.root))
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.root / "download").exists())
        self.assertIn("请先安装 Docker", result.stderr)

    def test_without_host_curl(self):
        (self.root / "curl").unlink()
        for cmd in ("bash", "dirname", "mkdir", "flock", "mktemp", "cp", "cmp", "hostname", "awk",
                    "openssl", "grep", "mv", "head", "sed", "tr", "chmod", "seq", "cat", "rm"):
            (self.root / cmd).symlink_to("/usr/bin/" + cmd)
        result = self.run_script(PATH=str(self.root))
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_default_url_uses_route_source_with_or_without_gateway(self):
        self.stub("hostname", "echo '2001:db8::5 192.0.2.12'")
        for route, expected in (
            ("1.1.1.1 via 192.0.2.1 dev eth0 src 192.0.2.10 uid 0", "192.0.2.10"),
            ("1.1.1.1 dev eth0 src 192.0.2.11 uid 0", "192.0.2.11"),
            ("unreachable 1.1.1.1 dev lo table 10 uid 0", "192.0.2.12"),
        ):
            with self.subTest(route=route):
                self.stub("ip", f"echo '{route}'")
                result = self.run_script(BLUE_MAIL_HTTP_PORT="8080")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.config()["BLUE_MAIL_PUBLIC_BASE_URL"], f"http://{expected}:8080")
                (self.install / ".env").unlink()

    def test_port_change_updates_default_origin_only(self):
        self.stub("ip", "echo '1.1.1.1 dev eth0 src 192.0.2.11'")
        for port, expected in (("80", ""), ("8080", ":8080"), ("8080", ":8080"), ("80", "")):
            action = "upgrade" if self.install.exists() else "install"
            result = self.run_script(action, BLUE_MAIL_HTTP_PORT=port)
            self.assertEqual(result.returncode, 0, result.stderr)
            origin = "http://192.0.2.11" + expected
            self.assertEqual(self.config()["BLUE_MAIL_PUBLIC_BASE_URL"], origin)
            self.assertIn(origin, result.stdout)

        for origin in ("https://mail.example.test", "http://192.0.2.11:9999"):
            result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="8180",
                                     BLUE_MAIL_PUBLIC_BASE_URL=origin)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(self.config()["BLUE_MAIL_PUBLIC_BASE_URL"], origin)
            result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="80")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(self.config()["BLUE_MAIL_PUBLIC_BASE_URL"], origin)

    def test_upgrade_protects_edited_generated_override(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        override = self.install / "docker-compose.override.yml"
        edited = override.read_text() + "    volumes:\n      - ./archives:/archives\n"
        override.write_text(edited)
        original = (self.install / ".env").read_bytes()
        for port in ("8280", "80"):
            with self.subTest(port=port):
                result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT=port)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("docker-compose.override.yml", result.stderr)
                self.assertEqual(override.read_text(), edited)
                self.assertEqual((self.install / ".env").read_bytes(), original)

    def test_relative_directory_ignores_cdpath(self):
        other = self.root / "other" / self.install.name
        other.mkdir(parents=True)
        sentinel = other / ".env"
        sentinel.write_text("BLUE_MAIL_HTTP_PORT=8190\n")
        for action in ("install", "upgrade"):
            with self.subTest(action=action):
                result = self.run_script(action, CDPATH=str(other.parent), BLUE_MAIL_HTTP_PORT="8180")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(sentinel.read_text(), "BLUE_MAIL_HTTP_PORT=8190\n")
                self.assertEqual(list(other.iterdir()), [sentinel])
                self.assertEqual(self.config()["BLUE_MAIL_HTTP_PORT"], "8180")

    def test_relative_upgrade_preserves_ports_and_timezone(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180", BLUE_MAIL_HTTPS_PORT="8443",
                                 BLUE_MAIL_RULE_TIMEZONE="America/New_York")
        self.assertEqual(result.returncode, 0, result.stderr)
        before = self.config()
        result = self.run_script("upgrade", BLUE_MAIL_HTTPS_PORT="9443")
        self.assertEqual(result.returncode, 0, result.stderr)
        after = self.config()
        self.assertEqual(after["BLUE_MAIL_HTTP_PORT"], "8180")
        self.assertEqual(after["BLUE_MAIL_HTTPS_PORT"], "9443")
        self.assertEqual(after["BLUE_MAIL_RULE_TIMEZONE"], "America/New_York")
        self.assertEqual(after["BLUE_MAIL_BACKUP_SECRET_KEY"], before["BLUE_MAIL_BACKUP_SECRET_KEY"])

    def test_upgrade_handles_crlf_and_missing_final_newline(self):
        self.install.mkdir()
        env = self.install / ".env"
        for newline in ("\n", "\r\n"):
            with self.subTest(newline=newline):
                env.write_bytes(newline.join(("BLUE_MAIL_HTTP_PORT=8180",
                                             "BLUE_MAIL_RULE_TIMEZONE=Europe/Paris",
                                             "BLUE_MAIL_AUTH_POLICY_SECRET=keep-me")).encode())
                result = self.run_script("upgrade", BLUE_MAIL_IMAGE="example.test/mail:1")
                self.assertEqual(result.returncode, 0, result.stderr)
                config = self.config()
                self.assertEqual(config["BLUE_MAIL_HTTP_PORT"], "8180")
                self.assertEqual(config["BLUE_MAIL_RULE_TIMEZONE"], "Europe/Paris")
                self.assertEqual(config["BLUE_MAIL_AUTH_POLICY_SECRET"], "keep-me")
                self.assertEqual(config["BLUE_MAIL_IMAGE"], "example.test/mail:1")

    def test_upgrade_preserves_values_appended_after_template_defaults(self):
        self.install.mkdir()
        env = self.install / ".env"
        env.write_bytes((SCRIPT.parent / "deploy/.env.example").read_bytes())
        key = base64.b64encode(bytes(range(32))).decode()
        expected = {
            "BLUE_MAIL_BACKUP_SECRET_KEY": key,
            "BLUE_MAIL_NOTIFICATION_SECRET_KEY": "ab" * 32,
            "BLUE_MAIL_HTTP_PORT": "8888",
            "BLUE_MAIL_RULE_TIMEZONE": "Europe/Paris",
        }
        with env.open("a") as out:
            for name, value in expected.items():
                out.write(f"\n{name}={value}")
        result = self.run_script("upgrade")
        self.assertEqual(result.returncode, 0, result.stderr)
        config = self.config()
        self.assertEqual({name: config[name] for name in expected}, expected)
        self.assertNotIn(key, result.stdout + result.stderr)

    def test_upgrade_replaces_effectively_empty_secret(self):
        self.install.mkdir()
        env = self.install / ".env"
        env.write_text("BLUE_MAIL_AUTH_POLICY_SECRET=obsolete\nBLUE_MAIL_AUTH_POLICY_SECRET=\n")
        result = self.run_script("upgrade")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(bytes.fromhex(self.config()["BLUE_MAIL_AUTH_POLICY_SECRET"])), 32)

    def test_upgrade_accepts_commented_ports_and_quoted_defaults(self):
        self.install.mkdir()
        env = self.install / ".env"
        env.write_text('export BLUE_MAIL_HTTP_PORT = "8180"  # web\n'
                       "BLUE_MAIL_HTTPS_PORT='8443'\n"
                       'BLUE_MAIL_ADMIN_PASSWORD="keep # $$value"\n'
                       'BLUE_MAIL_BACKUP_SECRET_KEY="" # generate once\n'
                       "BLUE_MAIL_AUTH_POLICY_SECRET=''\n")
        result = self.run_script("upgrade")
        self.assertEqual(result.returncode, 0, result.stderr)
        config = self.config()
        self.assertEqual(config["BLUE_MAIL_HTTP_PORT"], "8180")
        self.assertEqual(config["BLUE_MAIL_HTTPS_PORT"], "8443")
        self.assertEqual(config["BLUE_MAIL_ADMIN_PASSWORD"], '"keep # $$value"')
        self.assertEqual(len(base64.b64decode(config["BLUE_MAIL_BACKUP_SECRET_KEY"], validate=True)), 32)
        self.assertEqual(len(bytes.fromhex(config["BLUE_MAIL_AUTH_POLICY_SECRET"])), 32)
        env.write_text(env.read_text() + "BLUE_MAIL_HTTP_PORT=8180  # keep\n")
        result = self.run_script("upgrade")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.config(), config)

    def test_env_updates_use_one_rewrite_and_repeat_byte_for_byte(self):
        self.stub("mv", """case "$1" in
  */.env.tmp) echo rewrite >> "$HOME/rewrites" ;;
esac
exec /usr/bin/mv "$@"
""")
        options = dict(BLUE_MAIL_PUBLIC_BASE_URL="https://mail.example.test/path?a=b&c=d",
                       BLUE_MAIL_ADMIN_PASSWORD='fixture $value="a=b" # literal')
        env = self.install / ".env"
        rewrites = self.root / "rewrites"
        for action in ("install", "upgrade", "upgrade"):
            result = self.run_script(action, **options)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(rewrites.read_text().splitlines(), ["rewrite"])
            rewrites.unlink()
            if action == "install":
                self.assertEqual(self.config()["BLUE_MAIL_PUBLIC_BASE_URL"], options["BLUE_MAIL_PUBLIC_BASE_URL"])
                with env.open("a") as stream:
                    stream.write("EXTRA='first\nBLUE_MAIL_IMAGE=inside\nlast'\n")
                original = env.read_bytes()
            else:
                self.assertTrue(env.read_bytes() == original, "upgrade altered the generated environment")

    def test_incomplete_env_rewrite_is_never_published(self):
        self.install.mkdir()
        env = self.install / ".env"
        original = "BLUE_MAIL_HTTP_PORT=8000\n"
        env.write_text(original)
        self.stub("mv", """case "$1" in
  */.env.tmp) exit 1 ;;
esac
exec /usr/bin/mv "$@"
""")
        result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="8081")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(env.read_text(), original)
        self.assertEqual(list(self.install.iterdir()), [env])

    def test_failed_setting_read_cannot_regenerate_keys_or_reopen_http(self):
        self.install.mkdir()
        env = self.install / ".env"
        original = ("BLUE_MAIL_PUBLIC_BASE_URL=http://192.0.2.12\n"
                    "BLUE_MAIL_ALLOW_INSECURE_HTTP=false\n"
                    "BLUE_MAIL_NOTIFICATION_SECRET_KEY=fixture\n"
                    "BLUE_MAIL_BACKUP_SECRET_KEY=fixture\n")
        env.write_text(original)
        self.stub("awk", '''if [ "$1" = -v ] && [ "$2" = "key=$FAIL_KEY" ]; then exit 2; fi
exec /usr/bin/awk "$@"''')
        for key in ("BLUE_MAIL_NOTIFICATION_SECRET_KEY", "BLUE_MAIL_BACKUP_SECRET_KEY",
                    "BLUE_MAIL_ALLOW_INSECURE_HTTP"):
            with self.subTest(key=key):
                result = self.run_script("upgrade", FAIL_KEY=key)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(key, result.stderr)
                self.assertEqual(env.read_text(), original)
                self.assertFalse((self.install / "docker-compose.yml").exists())

    def test_bad_ports_leave_configuration_intact(self):
        self.install.mkdir()
        env = self.install / ".env"
        env.write_text("BLUE_MAIL_HTTP_PORT=8180\n")
        for port in ("0", "65536", "8180", "993", "invalid", '"8443"', "8443 # comment"):
            with self.subTest(port=port):
                result = self.run_script("upgrade", BLUE_MAIL_HTTPS_PORT=port)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(env.read_text(), "BLUE_MAIL_HTTP_PORT=8180\n")

    def test_password_summary_ignores_inherited_generation_flag(self):
        password = "Example-pass1234"
        for options in ({"BLUE_MAIL_ADMIN_PASSWORD": password}, {}):
            result = self.run_script(PW_GENERATED="1", **options)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(self.config()["BLUE_MAIL_ADMIN_PASSWORD"], password)
            self.assertNotIn(password, result.stdout + result.stderr)

    def test_without_openssl(self):
        self.stub("openssl", "exit 127")
        result = self.run_script()
        self.assertEqual(result.returncode, 0, result.stderr)
        config = self.config()
        self.assertGreaterEqual(len(config["BLUE_MAIL_ADMIN_PASSWORD"]), 20)
        self.assertIn(config["BLUE_MAIL_ADMIN_PASSWORD"], result.stdout)
        secrets = [config["BLUE_MAIL_" + name] for name in (
            "NOTIFICATION_SECRET_KEY", "EXTERNAL_IMAP_SECRET_KEY", "AUTH_POLICY_SECRET",
            "DELIVERY_WEBHOOK_SECRET", "STATUS_WEBHOOK_SECRET",
        )]
        self.assertEqual(len(set(secrets)), len(secrets))
        for secret in secrets:
            self.assertEqual(len(bytes.fromhex(secret)), 32)
        self.assertEqual(len(base64.b64decode(config["BLUE_MAIL_BACKUP_SECRET_KEY"], validate=True)), 32)

    def test_repeated_install_backs_up_existing_project_before_replacement(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(list(self.root.glob("blue-mail-backup-*")))
        (self.install / "docker-compose.yml").write_text("previous compose")
        files = (".env", "docker-compose.yml", "docker-compose.override.yml")
        previous = {name: (self.install / name).read_bytes() for name in files}
        original = self.config()
        result = self.run_script(BLUE_MAIL_IMAGE="example.test/mail:2")
        self.assertEqual(result.returncode, 0, result.stderr)
        backup, = self.root.glob("blue-mail-backup-*")
        self.assertIn(str(backup), result.stdout)
        self.assertEqual(backup.stat().st_mode & 0o077, 0)
        for name in files:
            self.assertEqual((backup / name).read_bytes(), previous[name])
        self.assertEqual(self.config(), {**original, "BLUE_MAIL_IMAGE": "example.test/mail:2"})
        self.assertNotIn(original["BLUE_MAIL_ADMIN_PASSWORD"], result.stdout)

    def test_backup_failure_stops_before_replacing_compose(self):
        self.install.mkdir()
        (self.install / ".env").write_text("BLUE_MAIL_HTTP_PORT=8180\n")
        compose = self.install / "docker-compose.yml"
        compose.write_text("old config")
        self.stub("cp", 'if [ "$1" = -aL ]; then exit 1; fi; exec /bin/cp "$@"')
        for action in ("upgrade", "install"):
            with self.subTest(action=action):
                result = self.run_script(action)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(compose.read_text(), "old config")

    @unittest.skipUnless(shutil.which("curl"), "curl unavailable")
    def test_template_download_ignores_user_curl_configuration(self):
        standalone = self.root / "install.sh"
        standalone.write_bytes(SCRIPT.read_bytes())
        (self.root / ".curlrc").write_text("max-filesize = 1\n")
        self.stub("curl", '''for arg do
    case "$arg" in file://*) exec "$REAL_CURL" "$@" ;; esac
done
echo 200''')
        result = self.run_script(script=standalone, BLUE_MAIL_RAW_BASE=SCRIPT.parent.as_uri(),
                                 CURL_HOME=str(self.root), REAL_CURL=shutil.which("curl"))
        self.assertEqual(result.returncode, 0, result.stderr)
        for name in ("docker-compose.yml", ".env.example"):
            self.assertTrue((self.install / name).read_bytes() == (SCRIPT.parent / "deploy" / name).read_bytes())

    def test_partial_download_preserves_running_configuration(self):
        self.install.mkdir()
        (self.install / ".env").write_text("BLUE_MAIL_HTTP_PORT=8180\n")
        compose = self.install / "docker-compose.yml"
        compose.write_text("old config")
        standalone = self.root / "install.sh"
        standalone.write_bytes(SCRIPT.read_bytes())
        self.stub("curl", 'echo partial > "$5"; case "$3" in *.example) exit 1;; esac')
        result = self.run_script("upgrade", script=standalone)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(compose.read_text(), "old config")
        self.assertFalse((self.install / ".env.example").exists())

    def test_upgrade_requires_existing_env_after_lock(self):
        self.install.mkdir()
        (self.install / ".env").write_text("BLUE_MAIL_HTTP_PORT=8180\n")
        self.stub("flock", '''mv .env .env.moved
exec /usr/bin/flock "$@"''')
        result = self.run_script("upgrade")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(".env", result.stderr)
        self.assertEqual([p.name for p in self.install.iterdir()], [".env.moved"])

    def test_port_edit_during_initial_read_is_not_overwritten(self):
        self.install.mkdir()
        env = self.install / ".env"
        env.write_text("BLUE_MAIL_HTTP_PORT=8180\n")
        self.stub("awk", '''set -e
/usr/bin/awk "$@"
if [ "$1" = -v ] && [ "$2" = key=BLUE_MAIL_HTTP_PORT ]; then
    echo BLUE_MAIL_HTTP_PORT=9190 > .env
fi''')
        result = self.run_script("upgrade")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(".env", result.stderr)
        self.assertEqual(env.read_text(), "BLUE_MAIL_HTTP_PORT=9190\n")
        self.assertFalse((self.install / "docker-compose.yml").exists())

    def test_upgrade_does_not_overwrite_edits_during_template_download(self):
        self.install.mkdir()
        (self.install / ".env").write_text("BLUE_MAIL_HTTP_PORT=8180\n")
        compose = self.install / "docker-compose.yml"
        compose.write_text("original")
        standalone = self.root / "install.sh"
        standalone.write_bytes(SCRIPT.read_bytes())
        self.stub("curl", '''case "$3" in
  *.example) printf 'local edit' > docker-compose.yml; echo '# template' > "$5" ;;
  *.yml) echo 'services: {}' > "$5" ;;
  *) echo 200 ;;
esac''')
        result = self.run_script("upgrade", script=standalone)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("docker-compose.yml", result.stderr)
        self.assertEqual(compose.read_text(), "local edit")
        self.assertEqual((self.install / ".env").read_text(), "BLUE_MAIL_HTTP_PORT=8180\n")
        self.assertFalse(list(self.install.glob(".blue-mail-install.*")))

    def test_publication_rechecks_each_file_before_replacing_or_retiring_it(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        original = {p.name: p.read_bytes() for p in self.install.iterdir()}
        self.stub("mv", '''set -e
for dest do :; done
/usr/bin/mv "$@"
if [ "$dest" = .env ] && [ ! -e "$HOME/edited" ]; then
    touch "$HOME/edited"
    printf 'local edit' > "$EDIT"
fi''')
        self.stub("docker", '''case "$1 $2" in
  'compose config') touch "$HOME/validated"; exit 1 ;;
esac''')
        for name in (".env.example", "docker-compose.yml", "docker-compose.override.yml"):
            with self.subTest(name=name):
                (self.root / "edited").unlink(missing_ok=True)
                result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="80", EDIT=name)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(name, result.stderr)
                self.assertFalse((self.root / "validated").exists())
                self.assertEqual((self.install / name).read_bytes(), b"local edit")
                (self.install / name).write_bytes(original[name])
                self.assertEqual(set(p.name for p in self.install.iterdir()), set(original))
                for path, content in original.items():
                    self.assertTrue((self.install / path).read_bytes() == content, path)

    def test_fresh_install_never_clobbers_file_created_at_rename(self):
        self.stub("mv", '''for dest do :; done
if [ "$dest" = docker-compose.yml ]; then
    printf 'just created' > "$dest"
fi
exec /usr/bin/mv "$@"''')
        result = self.run_script()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("docker-compose.yml", result.stderr)
        self.assertEqual([p.name for p in self.install.iterdir()], ["docker-compose.yml"])
        self.assertEqual((self.install / "docker-compose.yml").read_text(), "just created")

    def test_upgrade_preserves_edit_at_config_replacement(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        original = {p.name: p.read_bytes() for p in self.install.iterdir()}
        self.stub("mv", '''set -e
for dest do :; done
case "$dest" in
    "$EDIT"|*/original/"$EDIT")
        if [ ! -e "$HOME/edited" ]; then
            cp "$EDIT" "$EDIT.local"
            printf '# concurrent edit\n' >> "$EDIT.local"
            /usr/bin/mv -T "$EDIT.local" "$EDIT"
            touch "$HOME/edited"
        fi ;;
esac
exec /usr/bin/mv "$@"''')
        self.stub("docker", '''case "$1 $2" in
  'compose config'|'compose pull'|'compose up') touch "$HOME/used-compose" ;;
esac''')
        for name in (".env", "docker-compose.yml"):
            with self.subTest(name=name):
                (self.root / "edited").unlink(missing_ok=True)
                (self.root / "used-compose").unlink(missing_ok=True)
                result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="8280", EDIT=name)
                self.assertTrue((self.root / "edited").exists())
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(name, result.stderr)
                self.assertFalse((self.root / "used-compose").exists())
                self.assertEqual(set(p.name for p in self.install.iterdir()), set(original))
                for path, content in original.items():
                    if path == name:
                        content += b"# concurrent edit\n"
                    self.assertTrue((self.install / path).read_bytes() == content, path)
                (self.install / name).write_bytes(original[name])

    def test_upgrade_preserves_file_created_between_moves(self):
        result = self.run_script()
        self.assertEqual(result.returncode, 0, result.stderr)
        compose = self.install / "docker-compose.yml"
        old_compose = compose.read_bytes()
        env = self.install / ".env"
        old_env = env.read_bytes()
        self.stub("mv", '''set -e
for dest do :; done
if [ "$dest" = docker-compose.yml ]; then
    printf '%s' 'new local compose' > "$dest"
fi
exec /usr/bin/mv "$@"''')
        self.stub("docker", '''case "$1 $2" in
  'compose config'|'compose pull'|'compose up') touch "$HOME/used-compose" ;;
esac''')
        result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="8280")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(compose.name, result.stderr)
        self.assertFalse((self.root / "used-compose").exists())
        self.assertEqual(compose.read_text(), "new local compose")
        self.assertTrue(env.read_bytes() == old_env)
        saved, = self.install.glob(".blue-mail-install.*/original/docker-compose.yml")
        self.assertEqual(saved.read_bytes(), old_compose)

    def test_failed_upgrade_preserves_edit_at_rollback(self):
        result = self.run_script()
        self.assertEqual(result.returncode, 0, result.stderr)
        env = self.install / ".env"
        old_env = env.read_bytes()
        compose = self.install / "docker-compose.yml"
        compose.write_bytes(compose.read_bytes() + b"\n# original compose\n")
        old_compose = compose.read_bytes()
        self.stub("mv", '''for dest do :; done
case "$dest" in
    */displaced/.env) printf '# concurrent edit\n' >> .env ;;
esac
exec /usr/bin/mv "$@"''')
        self.stub("docker", '''case "$1 $2" in
  'compose pull') exit 17 ;;
  'compose up') touch "$HOME/up" ;;
esac''')
        result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="8280")
        self.assertEqual(result.returncode, 17, result.stderr)
        self.assertIn(".env 已被外部修改", result.stderr)
        self.assertFalse((self.root / "up").exists())
        self.assertIn("# concurrent edit", env.read_text().splitlines())
        self.assertEqual(compose.read_bytes(), old_compose)
        self.assertFalse((self.install / "docker-compose.override.yml").exists())
        saved, = self.install.glob(".blue-mail-install.*/original/.env")
        self.assertTrue(saved.read_bytes() == old_env)

    def test_retiring_override_never_clobbers_an_existing_backup(self):
        self.stub("date", "echo 20260102030405")
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        override = self.install / "docker-compose.override.yml"
        saved = self.install / (override.name + ".bak-20260102030405")
        saved.write_bytes(b"earlier override")
        previous = override.read_bytes()
        result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="80")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(saved.read_bytes(), b"earlier override")
        self.assertFalse(override.exists())
        other, = set(self.install.glob(override.name + ".bak-*")) - {saved}
        self.assertEqual(other.read_bytes(), previous)

    def test_retiring_override_preserves_an_edit_at_rename(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        env = self.install / ".env"
        old_env = env.read_bytes()
        override = self.install / "docker-compose.override.yml"
        original = override.read_bytes()
        edit = b"# concurrent edit\n"
        self.stub("mv", '''for dest do :; done
case "$dest" in
    */original/docker-compose.override.yml) printf '# concurrent edit\n' >> docker-compose.override.yml ;;
esac
exec /usr/bin/mv "$@"''')
        self.stub("docker", '''case "$1 $2" in
  'compose config'|'compose pull'|'compose up') touch "$HOME/used-compose" ;;
  'compose ps') echo container-id ;;
  'inspect --format') echo healthy ;;
esac''')
        result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="80")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(override.name, result.stderr)
        self.assertFalse((self.root / "used-compose").exists())
        self.assertTrue(env.read_bytes() == old_env)
        self.assertEqual(override.read_bytes(), original + edit)
        self.assertFalse(list(self.install.glob(override.name + ".bak-*")))
        self.assertFalse(list(self.install.glob(".blue-mail-install.*")))

    def test_retiring_unchanged_relative_override_symlink(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        override = self.install / "docker-compose.override.yml"
        referent = override.rename(self.install / "local-ports.yml")
        original = referent.read_bytes()
        override.symlink_to(referent.name)
        result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="80")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(override.is_symlink())
        saved, = self.install.glob(override.name + ".bak-*")
        self.assertEqual(saved.readlink(), Path(referent.name))
        self.assertEqual(referent.read_bytes(), original)

    def test_project_change_during_override_backup_cannot_redirect_startup(self):
        result = self.run_script(BLUE_MAIL_HTTP_PORT="8180")
        self.assertEqual(result.returncode, 0, result.stderr)
        previous = {p.name: p.read_bytes() for p in self.install.iterdir()}
        self.stub("mv", '''set -e
for dest do :; done
/usr/bin/mv "$@"
case "$dest" in
    docker-compose.override.yml.bak-*) echo 'services: {}' > compose.yaml ;;
esac''')
        self.stub("docker", '''case "$1 $2" in
  'compose up') touch "$HOME/up" ;;
esac''')
        result = self.run_script("upgrade", BLUE_MAIL_HTTP_PORT="80")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("compose.yaml", result.stderr)
        self.assertFalse((self.root / "up").exists())
        self.assertEqual((self.install / "compose.yaml").read_text(), "services: {}\n")
        for name, data in previous.items():
            self.assertTrue((self.install / name).read_bytes() == data, name)
        self.assertFalse(list(self.install.glob(".blue-mail-install.*")))

    def test_staging_swap_during_pull_cannot_redirect_rollback_or_cleanup(self):
        self.stub("docker", '''case "$1 $2" in
  'compose pull')
    set -e
    for stage in .blue-mail-install.*; do
        mv "$stage" "$HOME/moved-$PULL_EXIT"
        mkdir "$stage"
        printf keep > "$stage/other-file"
    done
    exit "$PULL_EXIT" ;;
  'compose up') touch "$HOME/up" ;;
esac''')
        for code in ("0", "17"):
            with self.subTest(code=code):
                self.install = self.root / ("instance-" + code)
                self.install.mkdir()
                original = "BLUE_MAIL_HTTP_PORT=8180\n"
                (self.install / ".env").write_text(original)
                result = self.run_script("upgrade", PULL_EXIT=code)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse((self.root / "up").exists())
                self.assertTrue((self.install / ".env").read_text() == original)
                self.assertFalse((self.install / "docker-compose.yml").exists())
                stage, = self.install.glob(".blue-mail-install.*")
                self.assertEqual((stage / "other-file").read_bytes(), b"keep")
                self.assertIn("临时目录", result.stderr)

    def test_config_edit_during_pull_is_never_overwritten_or_started(self):
        self.stub("docker", '''case "$1 $2" in
  'compose pull') printf '\\nLOCAL_EDIT=keep\\n' >> .env; exit "$PULL_EXIT" ;;
  'compose up') touch "$HOME/up-$PULL_EXIT" ;;
  'compose ps') echo container-id ;;
  'inspect --format') echo healthy ;;
esac''')
        for code in ("0", "17"):
            with self.subTest(code=code):
                self.install = self.root / ("instance-" + code)
                self.install.mkdir()
                (self.install / ".env").write_text("BLUE_MAIL_HTTP_PORT=8180\n")
                result = self.run_script("upgrade", PULL_EXIT=code)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse((self.root / ("up-" + code)).exists())
                self.assertIn("LOCAL_EDIT=keep", (self.install / ".env").read_text().splitlines())
                self.assertIn(".env", result.stderr)
                saved, = self.install.glob(".blue-mail-install.*/original/.env")
                self.assertEqual(saved.read_text(), "BLUE_MAIL_HTTP_PORT=8180\n")

    def test_new_compose_file_during_pull_cannot_redirect_up(self):
        self.stub("docker", '''case "$1 $2" in
  'compose pull') echo 'services: {}' > compose.yaml ;;
  'compose up') touch "$HOME/up" ;;
  'compose ps') echo container-id ;;
  'inspect --format') echo healthy ;;
esac''')
        result = self.run_script()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("compose.yaml", result.stderr)
        self.assertFalse((self.root / "up").exists())
        self.assertEqual([p.name for p in self.install.iterdir()], ["compose.yaml"])


if __name__ == "__main__":
    unittest.main()
