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
                "inspect --format checked"*" test-id") echo checked; echo "project=$PWD/" ;;
                "inspect --format "*" test-id")
                    echo healthy
                    echo started
                    python3 -c 'import json, sys
ports = json.load(sys.stdin)["services"]["blue-mail"]["ports"]
for port in ports:
    if port["target"] == 80:
        print("0.0.0.0:" + str(port["published"]))' < "$HOME/rendered.json" ;;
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

    def test_upgrade_preserves_compose_colon_assignments_and_utf8_bom(self):
        original = self.config.read_text()
        for first in ("\ufeffBLUE_MAIL_NOTIFICATION_SECRET_KEY=", "export BLUE_MAIL_NOTIFICATION_SECRET_KEY : "):
            with self.subTest(first=first):
                self.config.write_text(first + "fixture-value\n" + original +
                                       'BLUE_MAIL_HTTP_PORT: "8180" # effective value\n'
                                       'BLUE_MAIL_RULE_TIMEZONE:Europe/Paris\n')
                for _ in range(2):
                    self.upgrade()
                    values = self.service()["environment"]
                    self.assertTrue(values["BLUE_MAIL_NOTIFICATION_SECRET_KEY"] == "fixture-value",
                                    "upgrade changed an existing value")
                    self.assertEqual(values["BLUE_MAIL_HTTP_PORT"], "8180")
                    self.assertEqual(values["BLUE_MAIL_RULE_TIMEZONE"], "Europe/Paris")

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

    def test_multiline_values_do_not_override_settings_or_appear_in_summary(self):
        original = self.config.read_text()
        for quote in ("'", '"'):
            with self.subTest(quote=quote):
                note = (f"export EXTRA_NOTE: {quote}first\\{quote}quoted\n"
                        "BLUE_MAIL_HTTP_PORT=9191\n"
                        "BLUE_MAIL_IMAGE=private-note\n"
                        "BLUE_MAIL_NOTIFICATION_SECRET_KEY=not-an-assignment\n"
                        f"last{quote} # keep\n")
                self.config.write_text(original + note + "BLUE_MAIL_RULE_TIMEZONE=Europe/Paris\n")
                for _ in range(2):
                    result = self.upgrade()
                    self.assertNotIn("private-note", result.stdout + result.stderr)
                    values = self.service()["environment"]
                    self.assertEqual(values["BLUE_MAIL_HTTP_PORT"], "8080")
                    self.assertEqual(values["BLUE_MAIL_RULE_TIMEZONE"], "Europe/Paris")
                    self.assertTrue(bool(values.get("BLUE_MAIL_NOTIFICATION_SECRET_KEY")))
                    self.assertTrue(note in self.config.read_text())

    def test_multiline_project_examples_are_data_and_real_redirects_are_rejected(self):
        note = "EXAMPLE='start\nCOMPOSE_FILE=sample.yml\nend'\n"
        self.config.write_text(self.config.read_text() + note)
        self.upgrade()
        self.assertEqual(self.service()["environment"]["EXAMPLE"], "start\nCOMPOSE_FILE=sample.yml\nend")
        original = self.config.read_text() + "COMPOSE_FILE=another.yml\n"
        self.config.write_text(original)
        result = self.upgrade(success=False)
        self.assertIn("COMPOSE_FILE", result.stderr)
        self.assertTrue(self.config.read_text() == original)

    def test_multiline_password_is_preserved_or_replaced_as_one_value(self):
        self.config.write_text("BLUE_MAIL_ADMIN_EMAIL=admin@example.test\n"
                               "BLUE_MAIL_ADMIN_PASSWORD='first\nsecond'\n")
        self.upgrade()
        self.assertTrue(self.service()["environment"]["BLUE_MAIL_ADMIN_PASSWORD"] == "first\nsecond")
        self.upgrade(BLUE_MAIL_ADMIN_PASSWORD="override-fixture")
        self.assertTrue(self.service()["environment"]["BLUE_MAIL_ADMIN_PASSWORD"] == "override-fixture")
        self.assertFalse("second" in self.config.read_text())

    def test_unterminated_value_does_not_publish_or_print_body(self):
        original = self.config.read_text() + "NOTE='first\nBLUE_MAIL_IMAGE=private-note\n"
        self.config.write_text(original)
        result = self.upgrade(success=False)
        self.assertNotIn("private-note", result.stdout + result.stderr)
        self.assertTrue(self.config.read_text() == original)
        self.assertFalse((self.target / "docker-compose.yml").exists())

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

    def test_inherited_project_name_cannot_redirect_containers_or_spool(self):
        for project in ("blue-mail", "mail-prod"):
            with self.subTest(project=project):
                if project == "mail-prod":
                    with self.config.open("a") as stream:
                        stream.write("COMPOSE_PROJECT_NAME=mail-prod\n")
                self.upgrade(COMPOSE_PROJECT_NAME="unrelated")
                rendered = json.loads((self.target.parent / "rendered.json").read_text())
                self.assertEqual(rendered["name"], project)
                self.assertEqual(rendered["volumes"]["postfix-spool"]["name"], project + "_postfix-spool")

    def test_restore_config_is_not_replaced_by_standard_install_or_upgrade(self):
        (self.target / "docker-compose.restore.json").write_text(json.dumps({
            "services": {"blue-mail": {"image": "fixture:restored", "volumes": ["./_host/mail:/var/mail/vhosts"]}},
        }))
        (self.target / "docker-compose.yml").write_text("services: {}")
        before = {p.name: p.read_bytes() for p in self.target.iterdir()}
        for action in ("install", "upgrade"):
            with self.subTest(action=action):
                result = subprocess.run(["bash", str(ROOT / "install.sh"), action], env=self.env,
                                        capture_output=True, text=True, timeout=15)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("docker-compose.restore.json", result.stderr)
                self.assertEqual({p.name: p.read_bytes() for p in self.target.iterdir()}, before)
                self.assertFalse((self.target.parent / "rendered.json").exists())

    def test_project_env_cannot_redirect_compose_commands(self):
        (self.target / "another.yml").write_text("services:\n  unrelated:\n    image: busybox\n")
        original = self.config.read_text()
        for setting in ("COMPOSE_FILE=another.yml", 'export COMPOSE_FILE = "another.yml"',
                        "COMPOSE_FILE: another.yml", "\ufeffCOMPOSE_FILE=another.yml"):
            with self.subTest(setting=setting):
                self.config.write_text(setting + "\n" + original)
                before = {p.name: p.read_bytes() for p in self.target.iterdir()}
                result = self.upgrade(success=False, BLUE_MAIL_HTTP_PORT="80")
                self.assertIn("COMPOSE_FILE", result.stderr)
                self.assertEqual({p.name: p.read_bytes() for p in self.target.iterdir()}, before)
                self.assertFalse((self.target.parent / "rendered.json").exists())

    def test_another_compose_project_cannot_shadow_the_installed_file(self):
        for name in ("compose.yml", "compose.yaml"):
            with self.subTest(name=name):
                other = self.target / name
                other.write_text("services:\n  unrelated:\n    image: busybox\n")
                before = {path.name: path.read_bytes() for path in self.target.iterdir()}
                result = self.upgrade(success=False)
                self.assertIn(name, result.stderr)
                self.assertEqual({path.name: path.read_bytes() for path in self.target.iterdir()}, before)
                self.assertFalse((self.target.parent / "rendered.json").exists())
                other.unlink()

    def test_install_does_not_displace_existing_docker_compose_yaml(self):
        alternative = self.target / "docker-compose.yaml"
        alternative.write_text("services:\n  unrelated:\n    image: busybox\n")
        before = {p.name: p.read_bytes() for p in self.target.iterdir()}
        result = self.upgrade(success=False)
        self.assertIn(alternative.name, result.stderr)
        self.assertEqual({p.name: p.read_bytes() for p in self.target.iterdir()}, before)
        self.assertFalse((self.target.parent / "rendered.json").exists())

    def test_alternative_overrides_are_backed_up_and_never_shadowed_by_port_migration(self):
        for name in ("compose.override.yml", "compose.override.yaml", "docker-compose.override.yaml"):
            with self.subTest(name=name):
                override = self.target / name
                data = b"services:\n  blue-mail:\n    environment:\n      KEEP_OVERRIDE: yes-please\n"
                override.write_bytes(data)
                self.upgrade(BLUE_MAIL_HTTP_PORT="80")
                self.assertEqual(self.service()["environment"]["KEEP_OVERRIDE"], "yes-please")
                self.assertTrue(any((directory / name).is_file() and (directory / name).read_bytes() == data
                                    for directory in self.target.parent.glob("blue-mail-backup-*")))
                before = self.config.read_bytes()
                result = self.upgrade(success=False, BLUE_MAIL_HTTP_PORT="9090")
                self.assertIn(name, result.stderr)
                self.assertEqual(self.config.read_bytes(), before)
                self.assertEqual(override.read_bytes(), data)
                self.assertFalse((self.target / "docker-compose.override.yml").exists())
                override.unlink()

    def test_competing_overrides_are_rejected_before_either_becomes_inactive(self):
        self.upgrade()
        (self.target / "compose.override.yml").write_text("services: {}\n")
        before = {path.name: path.read_bytes() for path in self.target.iterdir()}
        result = self.upgrade(success=False, BLUE_MAIL_HTTP_PORT="80")
        self.assertIn("多个覆盖文件", result.stderr)
        self.assertEqual({path.name: path.read_bytes() for path in self.target.iterdir()}, before)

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
