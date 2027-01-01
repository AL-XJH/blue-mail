#!/usr/bin/env python3
"""Run the installer in an isolated directory without starting Docker."""
import base64
import fcntl
import os
from pathlib import Path
import pty
import subprocess
import tempfile
import termios
import unittest

SCRIPT = Path(__file__).resolve().parents[3] / "install.sh"


class InstallTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="blue-mail-install-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.install = self.root / "instance"
        self.stub("docker", """case "$1 $2" in
  'compose ps') echo container-id ;;
  'port container-id') awk -F= '/^BLUE_MAIL_HTTP_PORT=/ { print "0.0.0.0:" $2; exit }' .env ;;
  'inspect --format') [ "$4" = container-id ] || exit 1
    echo "${TEST_HEALTH:-healthy}" ;;
esac""")
        self.stub("curl", 'echo "${TEST_HTTP:-200}"')
        self.stub("ss", "exit 0")
        self.stub("sleep", "exit 0")

    def stub(self, name, body):
        path = self.root / name
        path.write_text("#!/bin/sh\n" + body + "\n")
        path.chmod(0o755)

    def run_script(self, action="install", script=SCRIPT, terminal_input=None, **overrides):
        env = {
            "HOME": str(self.root),
            "PATH": f"{self.root}:/usr/bin:/bin",
            "BLUE_MAIL_DIR": self.install.name,
            "BLUE_MAIL_ADMIN_EMAIL": "admin@example.test",
            **overrides,
        }
        command = ["bash", str(script), action]
        if terminal_input is not None:
            master, slave = pty.openpty()
            try:
                def attach_terminal():
                    os.setsid()
                    fcntl.ioctl(0, termios.TIOCSCTTY, 0)

                with subprocess.Popen(
                    command, cwd=self.root, env=env, stdin=slave,
                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                    preexec_fn=attach_terminal,
                ) as process:
                    os.write(master, terminal_input.encode())
                    try:
                        stdout, stderr = process.communicate(timeout=10)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.communicate()
                        raise
                    return subprocess.CompletedProcess(command, process.returncode, stdout, stderr)
            finally:
                os.close(master)
                os.close(slave)
        return subprocess.run(
            command, cwd=self.root, env=env,
            capture_output=True, text=True, timeout=10, start_new_session=True,
        )

    def config(self):
        return dict(line.split("=", 1) for line in (self.install / ".env").read_text().splitlines()
                    if line.startswith("BLUE_MAIL_"))

    def fixed_ports_installer(self):
        script = self.root / "install.sh"
        script.write_bytes(SCRIPT.read_bytes())
        deploy = self.root / "deploy"
        deploy.mkdir()
        (deploy / ".env.example").symlink_to(SCRIPT.parent / "deploy/.env.example")
        (deploy / "docker-compose.yml").write_text(
            'services:\n  blue-mail:\n    image: example.test/mail:1\n    ports:\n      - "80:80"\n      - "443:443"\n')
        return script

    def test_readiness_requires_healthy_container_and_http_200(self):
        for env in ({"TEST_HTTP": "301"}, {"TEST_HEALTH": "starting"},
                    {"TEST_HEALTH": "unhealthy"}):
            with self.subTest(env=env):
                result = self.run_script(**env)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("启动失败", result.stderr)

    def test_no_docker_without_terminal_does_not_download_installer(self):
        (self.root / "docker").unlink()
        (self.root / "bash").symlink_to("/bin/bash")
        (self.root / "sh").symlink_to("/bin/sh")
        self.stub("curl", 'echo attempted > "$HOME/download"')
        result = self.run_script(PATH=str(self.root))
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.root / "download").exists())
        self.assertIn("请先安装 Docker", result.stderr)

    def docker_bootstrap_tools(self, downloaders):
        template = self.root / "docker-template"
        template.write_bytes((self.root / "docker").read_bytes())
        template.chmod(0o755)
        (self.root / "docker").unlink()
        (self.root / "curl").unlink()
        for cmd in ("bash", "sh", "dirname", "mkdir", "flock", "mktemp", "cp", "hostname",
                    "awk", "openssl", "grep", "mv", "head", "sed", "tr", "chmod", "seq",
                    "cat", "rm", "cmp", "ln"):
            (self.root / cmd).symlink_to("/usr/bin/" + cmd)
        self.stub("docker-installer", '''printf installed > "$HOME/docker-installed"
cp "$HOME/docker-template" "$HOME/docker"''')
        for tool in downloaders:
            self.stub(tool, '''set -eu
if [ "$1" = -q ] && [ "${2:-}" != -fsSL ]; then printf 200; exit 0; fi
case "$1" in
  -q) [ "$2" = -fsSL ] && [ "$4" = -o ] || exit 2
    url=$3; dest=$5 ;;
  -qO) dest=$2; url=$3 ;;
  *) printf 200; exit 0 ;;
esac
[ "$url" = https://get.docker.com ] || exit 3
printf '%s\n' "$0" "$@" > "$HOME/download"
cp "$HOME/docker-installer" "$dest"
exit "${TEST_DOWNLOAD_EXIT:-0}"''')

    def test_docker_bootstrap_selects_available_downloader(self):
        for tools, selected in ((("wget",), "wget"), (("curl",), "curl"),
                                (("curl", "wget"), "curl")):
            with self.subTest(tools=tools):
                case = InstallTest()
                case.setUp()
                self.addCleanup(case.doCleanups)
                case.docker_bootstrap_tools(tools)
                result = case.run_script(terminal_input="y\n", PATH=str(case.root))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertTrue((case.root / "docker-installed").is_file())
                self.assertTrue((case.install / ".env").is_file())
                args = (case.root / "download").read_text().splitlines()
                self.assertEqual(Path(args[0]).name, selected)
                if selected == "wget":
                    self.assertEqual(args[1:2] + args[3:], ["-qO", "https://get.docker.com"])
                    destination = args[2]
                else:
                    self.assertEqual(args[1:5],
                                     ["-q", "-fsSL", "https://get.docker.com", "-o"])
                    destination = args[5]
                self.assertFalse(Path(destination).exists())

    def test_docker_bootstrap_download_failure_does_not_run_installer(self):
        for tool in ("curl", "wget"):
            with self.subTest(tool=tool):
                case = InstallTest()
                case.setUp()
                self.addCleanup(case.doCleanups)
                case.docker_bootstrap_tools((tool,))
                result = case.run_script(terminal_input="\n", PATH=str(case.root), TEST_DOWNLOAD_EXIT="23")
                self.assertEqual(result.returncode, 23, result.stderr)
                self.assertFalse((case.root / "docker-installed").exists())
                self.assertFalse(case.install.exists())
                args = (case.root / "download").read_text().splitlines()
                destination = args[2] if tool == "wget" else args[5]
                self.assertFalse(Path(destination).exists())

    def test_docker_bootstrap_requires_a_downloader(self):
        self.docker_bootstrap_tools(())
        result = self.run_script(terminal_input="yes\n", PATH=str(self.root))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("请先安装 curl 或 wget", result.stderr)
        self.assertFalse((self.root / "docker-installed").exists())
        self.assertFalse(self.install.exists())

    def test_docker_bootstrap_decline_and_status_do_not_download(self):
        self.docker_bootstrap_tools(("curl", "wget"))
        for action, answer in (("install", "n\n"), ("status", "y\n")):
            with self.subTest(action=action):
                result = self.run_script(action, terminal_input=answer, PATH=str(self.root))
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("请先安装 Docker", result.stderr)
                self.assertFalse((self.root / "download").exists())
                self.assertFalse((self.root / "docker-installed").exists())
                self.assertFalse(self.install.exists())

    def test_without_host_curl(self):
        (self.root / "curl").unlink()
        for cmd in ("bash", "dirname", "mkdir", "flock", "mktemp", "cp", "hostname", "awk",
                    "openssl", "grep", "mv", "head", "sed", "tr", "chmod", "seq", "cat", "rm", "cmp", "ln"):
            (self.root / cmd).symlink_to("/usr/bin/" + cmd)
        result = self.run_script(PATH=str(self.root))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue("已跳过宿主 HTTP 检查" in result.stdout)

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
        result = self.run_script(script=self.fixed_ports_installer(), BLUE_MAIL_HTTP_PORT="8180")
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
        result = self.run_script(script=self.fixed_ports_installer(), BLUE_MAIL_HTTP_PORT="8180")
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

    def test_partial_download_preserves_running_configuration(self):
        self.install.mkdir()
        (self.install / ".env").write_text("BLUE_MAIL_HTTP_PORT=8180\n")
        compose = self.install / "docker-compose.yml"
        compose.write_text("old config")
        standalone = self.root / "install.sh"
        standalone.write_bytes(SCRIPT.read_bytes())
        self.stub("curl", 'echo partial > "$4"; case "$2" in *.example) exit 1;; esac')
        result = self.run_script("upgrade", script=standalone)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(compose.read_text(), "old config")
        self.assertFalse((self.install / ".env.example").exists())


if __name__ == "__main__":
    unittest.main()
