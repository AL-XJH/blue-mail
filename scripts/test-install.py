"""Run install.sh in an isolated directory. Only Compose config uses real Docker."""
import fcntl
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


class InstallTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        home = Path(temp.name)
        self.target = home / "blue-mail"
        self.target.mkdir()
        self.config = self.target / ".env"
        docker = shutil.which("docker")
        self.assertIsNotNone(docker, "Docker Compose v2 is required for config validation")
        self.env = {
            "PATH": f"{home}:{os.environ['PATH']}",
            "HOME": str(home),
            "BLUE_MAIL_DIR": str(self.target),
            "REAL_DOCKER": docker,
        }
        for name, body in {
            "ip": "echo '1.1.1.1 dev eth0 src 192.0.2.12 uid 1000'",
            "curl": "printf 200",
            "docker": '''case "$*" in
                info|"compose version"|"compose up -d") ;;
                "compose config") exec "$REAL_DOCKER" compose config --format json > "$HOME/rendered.json" ;;
                "compose pull") exit "${PULL_EXIT:-0}" ;;
                "compose ps --all --quiet blue-mail") echo test-id ;;
                "inspect --format "*" test-id") echo healthy ;;
                *) echo "unexpected docker invocation: $*" >&2; exit 2 ;;
            esac''',
        }.items():
            tool = home / name
            tool.write_text("#!/bin/sh\nset -eu\n" + body + "\n")
            tool.chmod(0o700)
        self.config.write_text(
            "BLUE_MAIL_ADMIN_EMAIL=admin@example.test\n"
            "BLUE_MAIL_ADMIN_PASSWORD='keep $this # exactly'\n"
            "BLUE_MAIL_HTTP_PORT='8080' # old port\n"
            'BLUE_MAIL_PUBLIC_BASE_URL="http://192.0.2.12:8080" # direct\n'
        )

    def upgrade(self, *, success=True, **options):
        result = subprocess.run(
            ["bash", str(ROOT / "install.sh"), "upgrade"],
            env={**self.env, **options}, capture_output=True, text=True, timeout=15,
        )
        self.assertEqual(result.returncode == 0, success, result.stderr)
        return result

    def service(self):
        raw = subprocess.check_output(
            [self.env["REAL_DOCKER"], "compose", "config", "--format", "json"],
            cwd=self.target, env=self.env, timeout=15,
        )
        return json.loads(raw)["services"]["blue-mail"]

    def test_port_migration(self):
        self.upgrade(BLUE_MAIL_HTTP_PORT="9090", BLUE_MAIL_PUBLIC_HOSTNAME="mail.example.test")
        service = self.service()
        ports = [str(p["published"]) for p in service["ports"] if p["target"] == 80]
        self.assertEqual(ports, ["9090"])
        env = service["environment"]
        self.assertEqual(env["BLUE_MAIL_PUBLIC_BASE_URL"], "http://192.0.2.12:9090")
        self.assertEqual(env["BLUE_MAIL_PUBLIC_HOSTNAME"], "mail.example.test")
        self.assertIn("BLUE_MAIL_ADMIN_PASSWORD='keep $this # exactly'", self.config.read_text().splitlines())
        self.upgrade(BLUE_MAIL_HTTP_PORT="80")
        self.assertEqual(self.service()["environment"]["BLUE_MAIL_PUBLIC_BASE_URL"], "http://192.0.2.12")

    def test_empty_shell_overrides_do_not_mask_the_selected_image_or_redirect_port(self):
        self.upgrade(BLUE_MAIL_HTTPS_PORT="9443")
        self.upgrade(BLUE_MAIL_IMAGE="", BLUE_MAIL_VERSION="v1.0.0", BLUE_MAIL_HTTPS_PORT="",
                     BLUE_MAIL_HTTP_PORT="")
        service = json.loads((self.target.parent / "rendered.json").read_text())["services"]["blue-mail"]
        self.assertEqual(service["image"], "ghcr.io/al-xjh/blue-mail:v1.0.0")
        self.assertEqual(service["environment"]["BLUE_MAIL_HTTPS_PORT"], "9443")
        self.assertEqual(service["ports"], self.service()["ports"])
        self.assertEqual(service["image"], self.service()["image"])

    def test_inherited_compose_paths_cannot_redirect_the_install(self):
        (self.target / "other.yml").write_text("services:\n  unrelated:\n    image: busybox\n")
        (self.target / "other.env").write_text("BLUE_MAIL_IMAGE=unrelated:latest\n")
        (self.target / "docker-compose.override.yml").write_text(
            "services:\n  blue-mail:\n    environment:\n      KEEP_OVERRIDE: yes-please\n"
        )
        for overrides in ({"COMPOSE_FILE": "other.yml"}, {"COMPOSE_ENV_FILES": "other.env"},
                          {"COMPOSE_DISABLE_ENV_FILE": "1"}):
            with self.subTest(overrides=overrides):
                self.upgrade(BLUE_MAIL_HTTP_PORT="80", BLUE_MAIL_VERSION="v1.2.3", **overrides)
                services = json.loads((self.target.parent / "rendered.json").read_text())["services"]
                self.assertEqual(set(services), {"blue-mail"})
                self.assertEqual(services["blue-mail"]["image"], "ghcr.io/al-xjh/blue-mail:v1.2.3")
                self.assertEqual(services["blue-mail"]["environment"]["KEEP_OVERRIDE"], "yes-please")

    def test_similar_origin_is_preserved(self):
        with self.config.open("a") as stream:
            stream.write("BLUE_MAIL_PUBLIC_BASE_URL=http://192.0.2.12:8080/path # proxy\n")
        self.upgrade(BLUE_MAIL_HTTP_PORT="9090")
        self.assertIn("BLUE_MAIL_PUBLIC_BASE_URL=http://192.0.2.12:8080/path # proxy", self.config.read_text().splitlines())

    def test_moving_to_https_closes_http_compatibility_mode(self):
        with self.config.open("a") as stream:
            stream.write("BLUE_MAIL_ALLOW_INSECURE_HTTP=true\n")
        self.upgrade(BLUE_MAIL_PUBLIC_BASE_URL="https://mail.example.test")
        self.upgrade()
        env = self.service()["environment"]
        self.assertEqual(env["BLUE_MAIL_PUBLIC_BASE_URL"], "https://mail.example.test")
        self.assertEqual(env["BLUE_MAIL_ALLOW_INSECURE_HTTP"], "false")

    def test_port_migration_preserves_explicit_http_restriction(self):
        with self.config.open("a") as stream:
            stream.write("BLUE_MAIL_ALLOW_INSECURE_HTTP=false\n")
        self.upgrade(BLUE_MAIL_HTTP_PORT="9090")
        self.assertEqual(self.service()["environment"]["BLUE_MAIL_ALLOW_INSECURE_HTTP"], "false")

    def test_custom_origin(self):
        with self.config.open("a") as stream:
            stream.write("export BLUE_MAIL_PUBLIC_BASE_URL='https://mail.example.test' # proxy\n")
        self.upgrade(BLUE_MAIL_HTTP_PORT="9090")
        self.assertEqual(self.service()["environment"]["BLUE_MAIL_PUBLIC_BASE_URL"], "https://mail.example.test")

    def test_pull_failure_and_directory_lock(self):
        self.upgrade()
        original = {file.name: file.read_bytes() for file in self.target.iterdir()}
        directory = os.open(self.target, os.O_RDONLY)
        try:
            fcntl.flock(directory, fcntl.LOCK_EX)
            result = self.upgrade(success=False)
            self.assertIn("无法锁定安装目录", result.stderr)
        finally:
            os.close(directory)
        result = self.upgrade(success=False, PULL_EXIT="17", BLUE_MAIL_HTTP_PORT="80")
        self.assertEqual(result.returncode, 17)
        self.assertEqual({file.name: file.read_bytes() for file in self.target.iterdir()}, original)


if __name__ == "__main__":
    unittest.main()
