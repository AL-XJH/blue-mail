"""Run install.sh in an isolated directory. Only Compose config uses real Docker."""
import fcntl
import json
import os
from pathlib import Path
import shutil
import socket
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
            "ss": '''printf '%s\n' "${LISTENERS:-}"
                if [ -f "$HOME/pulled" ]; then printf '%s\n' "${LATE_LISTENER:-}"; fi''',
            "curl": "printf 200",
            "docker": '''case "$*" in
                info|"compose version") ;;
                "ps --no-trunc --format "*) printf '%s\n' "${PUBLISHED:-}"; exit "${PS_EXIT:-0}" ;;
                "compose ps --quiet blue-mail") printf '%s\n' "${CURRENT_ID:-}" ;;
                "compose up -d") touch "$HOME/started"; exit "${UP_EXIT:-0}" ;;
                "compose config")
                    if [ "${CONFIG_FAIL:-}" = 1 ]; then exit 1; fi
                    "$REAL_DOCKER" compose config --format json > "$HOME/rendered.json"
                    exec "$REAL_DOCKER" compose config ;;
                "compose pull") test -z "${COMPOSE_REMOVE_ORPHANS:-}" || exit 2; touch "$HOME/pulled"; exit "${PULL_EXIT:-0}" ;;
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

    def fixed_ports_installer(self):
        # Simulate a downloaded template with literal host ports. Keep the
        # environment section so it cannot be mistaken for the ports list.
        root = self.target.parent / "fixed-ports"
        deploy = root / "deploy"
        deploy.mkdir(parents=True)
        shutil.copy(ROOT / "install.sh", root)
        shutil.copy(ROOT / "deploy/.env.example", deploy)
        template = (ROOT / "deploy/docker-compose.yml").read_text()
        (deploy / "docker-compose.yml").write_text(
            template.replace('${BLUE_MAIL_HTTP_PORT:-80}:80', '80:80')
                    .replace('${BLUE_MAIL_HTTPS_PORT:-443}:443', '443:443'))
        return root / "install.sh"

    def upgrade(self, *, success=True, script=ROOT / "install.sh", **options):
        result = subprocess.run(
            ["bash", str(script), "upgrade"],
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

    def test_busy_web_ports_and_upgrade_with_own_bindings(self):
        self.config.unlink()
        listeners = "LISTEN 0 128 [::]:80 [::]:*\nLISTEN 0 128 127.0.0.1:8080 0.0.0.0:*"
        published = "other 0.0.0.0:443->80/tcp, [::]:8443-8444->9000-9001/tcp, 8081/udp"
        result = subprocess.run(["bash", str(ROOT / "install.sh"), "install"],
                                env={**self.env, "BLUE_MAIL_ADMIN_EMAIL": "admin@example.test",
                                     "LISTENERS": listeners, "PUBLISHED": published},
                                capture_output=True, text=True, timeout=15, start_new_session=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        for hint in ("80 已被占用", "443 已被占用", "HTTP-01", "DNS-01", "http://192.0.2.12:8081"):
            self.assertTrue(hint in result.stdout, hint)
        service = self.service()
        self.assertEqual({p["target"]: int(p["published"]) for p in service["ports"]},
                         {80: 8081, 443: 8445, 25: 25, 465: 465, 587: 587, 993: 993, 995: 995})
        self.assertEqual(service["environment"]["BLUE_MAIL_HTTP_PORT"], "8081")
        self.assertEqual(service["environment"]["BLUE_MAIL_HTTPS_PORT"], "8445")
        self.assertFalse((self.target / "docker-compose.override.yml").exists())
        self.upgrade(CURRENT_ID="mine", PUBLISHED=published + "\nmine 0.0.0.0:8081->80/tcp, [::]:8445->443/tcp",
                     LISTENERS=listeners + "\nLISTEN 0 128 *:8081 *:*\nLISTEN 0 128 *:8445 *:*")
        self.assertEqual(self.service()["ports"], service["ports"])
        self.upgrade(BLUE_MAIL_HTTP_PORT="80", BLUE_MAIL_HTTPS_PORT="443")
        self.assertFalse((self.target / "docker-compose.override.yml").exists())
        self.assertEqual(self.service()["environment"]["BLUE_MAIL_PUBLIC_BASE_URL"], "http://192.0.2.12")
        self.upgrade(CURRENT_ID="mine", PUBLISHED="mine 0.0.0.0:80->80/tcp, [::]:443->443/tcp",
                     LISTENERS="LISTEN 0 128 *:80 *:*\nLISTEN 0 128 *:443 *:*")
        self.assertFalse((self.target / "docker-compose.override.yml").exists())

    def test_conflicts_respect_reserved_port_and_custom_origin(self):
        result = self.upgrade(BLUE_MAIL_HTTP_PORT="80", BLUE_MAIL_HTTPS_PORT="8080",
                              BLUE_MAIL_PUBLIC_BASE_URL="https://mail.example.test",
                              PUBLISHED="other 0.0.0.0:80->8080/tcp, 8081/tcp, [::]:8081->53/udp")
        self.assertIn("8081", result.stdout)
        env = self.service()["environment"]
        self.assertEqual(env["BLUE_MAIL_PUBLIC_BASE_URL"], "https://mail.example.test")
        self.assertEqual(env["BLUE_MAIL_HTTPS_PORT"], "8080")
        self.assertEqual(env["BLUE_MAIL_HTTP_PORT"], "8081")

    def test_custom_port_conflicts_and_failed_inspection_preserve_configuration(self):
        original = self.config.read_bytes()
        for options, message in (({"LISTENERS": "LISTEN 0 128 *:8080 *:*"}, "BLUE_MAIL_HTTP_PORT"),
                                 ({"PS_EXIT": "1"}, "无法确认宿主端口")):
            result = self.upgrade(success=False, **options)
            self.assertIn(message, result.stderr)
            self.assertTrue(self.config.read_bytes() == original)
            self.assertFalse((self.target.parent / "pulled").exists())

    def test_proc_fallback_detects_real_socket_without_ss(self):
        (self.target.parent / "ss").write_text("#!/bin/sh\nexit 1\n")
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            listener.listen()
            port = str(listener.getsockname()[1])
            result = self.upgrade(success=False, BLUE_MAIL_HTTP_PORT=port)
            self.assertIn(f"HTTP 端口 {port} 已被占用", result.stderr)
            self.assertFalse((self.target.parent / "pulled").exists())

    def test_web_port_mappings_follow_env_after_conflict_clears(self):
        self.upgrade(BLUE_MAIL_HTTP_PORT="80", LISTENERS="LISTEN 0 128 *:80 *:*\nLISTEN 0 128 *:443 *:*")
        self.config.write_text(self.config.read_text().replace("BLUE_MAIL_HTTP_PORT=8080", "BLUE_MAIL_HTTP_PORT=80")
                               .replace("BLUE_MAIL_HTTPS_PORT=8443", "BLUE_MAIL_HTTPS_PORT=443"))
        service = self.service()
        for target, key in ((80, "BLUE_MAIL_HTTP_PORT"), (443, "BLUE_MAIL_HTTPS_PORT")):
            self.assertEqual(service["environment"][key], str(target))
            self.assertEqual([str(p["published"]) for p in service["ports"] if p["target"] == target], [str(target)])

    def test_legacy_override_can_be_upgraded_and_retired(self):
        script = self.fixed_ports_installer()
        self.upgrade(script=script)
        override = self.target / "docker-compose.override.yml"
        lines = override.read_text().splitlines(keepends=True)
        lines[1] = "# 需要回到默认端口就删掉这个文件再 docker compose up -d。\n"
        override.write_text("".join(lines))
        result = self.upgrade(script=script, BLUE_MAIL_HTTP_PORT="8180")
        self.assertIn("BLUE_MAIL_HTTP_PORT=80 BLUE_MAIL_HTTPS_PORT=443", override.read_text())
        self.assertIn("HTTP 8180", result.stdout.split("升级完成。")[-1])
        self.assertEqual([str(p["published"]) for p in self.service()["ports"] if p["target"] == 80], ["8180"])
        self.upgrade(script=script, BLUE_MAIL_HTTP_PORT="80")
        self.assertFalse(override.exists())

    def test_upgrade_retires_generated_override_without_resetting_ports(self):
        self.upgrade(script=self.fixed_ports_installer(), BLUE_MAIL_HTTPS_PORT="8443")
        override = self.target / "docker-compose.override.yml"
        previous = override.read_bytes()
        ports = self.service()["ports"]
        result = self.upgrade()
        self.assertNotIn("端口回到默认", result.stdout)
        self.assertIn("恢复原配置", result.stdout)
        self.assertIn("不会回退数据库", result.stdout)
        self.assertFalse(override.exists())
        backup, = self.target.glob("docker-compose.override.yml.bak-*")
        self.assertEqual(backup.read_bytes(), previous)
        self.assertEqual(self.service()["ports"], ports)

    def test_config_failure_restores_previous_port_mapping_and_explains_legacy_requirement(self):
        script = self.fixed_ports_installer()
        self.upgrade(script=script, BLUE_MAIL_HTTPS_PORT="8443")
        original = {p.name: p.read_bytes() for p in self.target.iterdir()}
        for marker in ("pulled", "started"):
            (self.target.parent / marker).unlink()
        for template, legacy in ((ROOT / "install.sh", False), (script, True)):
            with self.subTest(legacy=legacy):
                result = self.upgrade(script=template, success=False, CONFIG_FAIL="1", BLUE_MAIL_HTTP_PORT="8180")
                self.assertIn("docker compose config 校验失败", result.stderr)
                self.assertEqual("!override" in result.stderr, legacy)
                self.assertIn("已回退本次配置变更", result.stderr)
                self.assertTrue({p.name: p.read_bytes() for p in self.target.iterdir()} == original)
                self.assertFalse((self.target.parent / "pulled").exists())
                self.assertFalse((self.target.parent / "started").exists())

    def test_exhaustion_and_late_conflict_do_not_start_or_replace_config(self):
        original = self.config.read_bytes()
        for options in ({"PUBLISHED": "other 0.0.0.0:80->80/tcp, [::]:8080-8179->8080-8179/tcp"},
                        {"LATE_LISTENER": "LISTEN 0 128 *:80 *:*"}):
            result = self.upgrade(success=False, BLUE_MAIL_HTTP_PORT="80", **options)
            self.assertIn("80", result.stderr)
            self.assertFalse((self.target.parent / "started").exists())
            self.assertTrue(self.config.read_bytes() == original)
            self.assertFalse((self.target / "docker-compose.yml").exists())

    def test_install_stops_before_pull_for_busy_mail_ports(self):
        self.config.unlink()
        result = subprocess.run(
            ["bash", str(ROOT / "install.sh"), "install"],
            env={**self.env, "BLUE_MAIL_ADMIN_EMAIL": "admin@example.test",
                 "LISTENERS": "LISTEN 0 128 *:80 *:*\nLISTEN 0 128 127.0.0.1:25 0.0.0.0:*",
                 "PUBLISHED": "other [::]:465->9000/tcp, 0.0.0.0:587->587/tcp, 993/tcp, 995/udp"},
            capture_output=True, text=True, timeout=15, start_new_session=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue("自动改用 8080" in result.stdout)
        self.assertIn("25、465、587", result.stderr)
        self.assertIn("docker ps", result.stderr)
        self.assertFalse((self.target.parent / "pulled").exists())
        self.assertFalse((self.target.parent / "started").exists())
        self.assertFalse(list(self.target.iterdir()))

    def test_late_mail_conflict_restores_legacy_override_before_up(self):
        self.upgrade(script=self.fixed_ports_installer())
        original = {p.name: p.read_bytes() for p in self.target.iterdir()}
        for marker in ("pulled", "started"):
            (self.target.parent / marker).unlink()
        result = self.upgrade(success=False, LATE_LISTENER="LISTEN 0 128 [::]:993 [::]:*\nLISTEN 0 128 *:995 *:*")
        self.assertIn("993、995", result.stderr)
        self.assertIn("已回退本次配置变更", result.stderr)
        self.assertTrue((self.target.parent / "pulled").exists())
        self.assertFalse((self.target.parent / "started").exists())
        self.assertTrue({p.name: p.read_bytes() for p in self.target.iterdir()} == original)

    def test_mail_preflight_respects_own_bindings_and_custom_mappings(self):
        self.upgrade(BLUE_MAIL_HTTP_PORT="80")
        listeners = "LISTEN 0 128 *:25 *:*\nLISTEN 0 128 *:993 *:*"
        self.upgrade(CURRENT_ID="mine", LISTENERS=listeners,
                     PUBLISHED="mine 0.0.0.0:25->25/tcp, [::]:993->993/tcp\nother 0.0.0.0:995->995/udp, 587/tcp")
        override = self.target / "docker-compose.override.yml"
        override.write_text('services:\n  blue-mail:\n    ports: !override\n'
                            '      - "80:80"\n      - "443:443"\n      - "2525:25"\n      - "993:993/udp"\n'
                            '      - "127.0.0.1:465:465"\n      - "587:587"\n')
        listeners += "\nLISTEN 0 128 192.0.2.12:465 0.0.0.0:*"
        self.upgrade(LISTENERS=listeners)
        self.assertEqual([p["published"] for p in self.service()["ports"] if p["target"] == 25], ["2525"])
        result = self.upgrade(success=False, LISTENERS=listeners + "\nLISTEN 0 128 *:587 *:*")
        self.assertIn("TCP 端口 587 已被占用", result.stderr)

    def test_remapped_tcp_conflict_rolls_back_before_pull_or_start(self):
        override = self.target / "docker-compose.override.yml"
        override.write_text('''services:
  blue-mail:
    ports: !override
      - "8080:80"
      - "443:443"
      - "2525:25"
      - "[::]:1993:993"
      - "0.0.0.0:19001:9001"
''')
        original = {p.name: p.read_bytes() for p in self.target.iterdir()}
        for port, options in ((2525, {"PUBLISHED": "other 0.0.0.0:2525->9000/tcp"}),
                              (19001, {"LISTENERS": "LISTEN 0 128 *:19001 *:*"}),
                              (1993, {"LATE_LISTENER": "LISTEN 0 128 [::]:1993 [::]:*"})):
            with self.subTest(port=port):
                result = self.upgrade(success=False, **options)
                self.assertIn(f"TCP 端口 {port} 已被占用", result.stderr)
                self.assertIn("已回退本次配置变更", result.stderr)
                self.assertEqual((self.target.parent / "pulled").exists(), "LATE_LISTENER" in options)
                self.assertFalse((self.target.parent / "started").exists())
                self.assertTrue({p.name: p.read_bytes() for p in self.target.iterdir()} == original)

    def test_remapped_tcp_duplicate_targets_stop_before_pull(self):
        override = self.target / "compose.override.yaml"
        for port, extra in ((25, '"25:80"'), (2525, '"2525:25"\n      - "0.0.0.0:2525:587"')):
            with self.subTest(port=port):
                override.write_text(f'services:\n  blue-mail:\n    ports:\n      - {extra}\n')
                original = {p.name: p.read_bytes() for p in self.target.iterdir()}
                result = self.upgrade(success=False)
                self.assertIn(f"TCP 端口 {port} 被重复映射", result.stderr)
                self.assertFalse((self.target.parent / "pulled").exists())
                self.assertFalse((self.target.parent / "started").exists())
                self.assertTrue({p.name: p.read_bytes() for p in self.target.iterdir()} == original)

    def test_remapped_tcp_ignores_own_dynamic_and_disjoint_bindings(self):
        self.upgrade()
        override = self.target / "docker-compose.override.yml"
        override.write_text('''services:
  blue-mail:
    ports:
      - "2525:25"
      - "2525:9001/udp"
      - "0.0.0.0:1993:993"
      - "[::]:1993:995"
      - "127.0.0.1:1465:465"
      - "192.0.2.12:1465:587"
      - "0:9002"
      - "0:9003"
      - "19000-19100:9004"
''')
        self.upgrade(CURRENT_ID="mine", PUBLISHED="mine 0.0.0.0:2525->25/tcp",
                     LISTENERS="LISTEN 0 128 *:2525 *:*\nLISTEN 0 128 *:19000 *:*")

    def test_start_failure_reports_backup_and_recovery(self):
        result = self.upgrade(script=self.fixed_ports_installer(), success=False, UP_EXIT="19")
        self.assertEqual(result.returncode, 19)
        self.assertIn("blue-mail-backup-", result.stderr)
        self.assertIn("docker compose ps", result.stderr)
        self.assertIn("docker compose up -d", result.stderr)
        self.assertIn("docker-compose.override.yml", result.stderr)
        self.assertNotIn("升级完成", result.stdout)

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

    def test_inherited_project_name_cannot_switch_the_postfix_queue_volume(self):
        for local_name in ("", "mail-office"):
            with self.subTest(local_name=local_name):
                if local_name:
                    with self.config.open("a") as stream:
                        stream.write(f"COMPOSE_PROJECT_NAME={local_name}\n")
                self.upgrade(COMPOSE_PROJECT_NAME="another-stack", COMPOSE_REMOVE_ORPHANS="1")
                model = json.loads((self.target.parent / "rendered.json").read_text())
                expected = local_name or self.target.name
                self.assertEqual(model["name"], expected)
                self.assertEqual(model["volumes"]["postfix-spool"]["name"], expected + "_postfix-spool")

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

    def test_custom_override_install_keeps_unrelated_bindings(self):
        self.config.unlink()
        override = self.target / "compose.override.yml"
        data = ('services:\n  blue-mail:\n    ports:\n      - "9080:80"\n      - "8443:443/udp"\n'
                '  other:\n    image: example.test/other\n    environment:\n      BLUE_MAIL_HTTP_PORT: "80"\n')
        override.write_text(data)
        result = subprocess.run(
            ["bash", str(ROOT / "install.sh"), "install"],
            env={**self.env, "BLUE_MAIL_ADMIN_EMAIL": "admin@example.test",
                 "LISTENERS": "LISTEN 0 128 *:80 *:*\nLISTEN 0 128 *:443 *:*"},
            capture_output=True, text=True, timeout=15, start_new_session=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue("HTTP 8080，HTTPS 8443" in result.stdout)
        self.assertEqual(override.read_text(), data)
        self.assertEqual({(p["target"], int(p["published"])) for p in self.service()["ports"]
                          if p["target"] in (80, 443) and p["protocol"] == "tcp"},
                         {(80, 8080), (80, 9080), (443, 8443)})

    def test_custom_override_preserves_settings_during_port_migration(self):
        override = self.target / "docker-compose.override.yml"
        data = b"services:\n  blue-mail:\n    environment:\n      KEEP_OVERRIDE: yes-please\n"
        override.write_bytes(data)
        busy = "LISTEN 0 128 *:80 *:*\nLISTEN 0 128 *:443 *:*"
        result = self.upgrade(BLUE_MAIL_HTTP_PORT="80", LISTENERS=busy)
        self.assertIn("自动改用 8080", result.stdout)
        self.assertIn("自动改用 8443", result.stdout)
        self.assertIn("HTTP-01", result.stdout)
        for options, http, https in (({"LISTENERS": busy}, 8080, 8443),
                                     ({"BLUE_MAIL_HTTP_PORT": "80", "BLUE_MAIL_HTTPS_PORT": "443"}, 80, 443)):
            self.upgrade(**options)
            service = self.service()
            self.assertEqual(service["environment"]["KEEP_OVERRIDE"], "yes-please")
            for target, key, port in ((80, "BLUE_MAIL_HTTP_PORT", http), (443, "BLUE_MAIL_HTTPS_PORT", https)):
                self.assertEqual(service["environment"][key], str(port))
                self.assertEqual([int(p["published"]) for p in service["ports"] if p["target"] == target], [port])
            self.assertEqual(override.read_bytes(), data)

    def test_custom_override_inconsistent_web_ports_roll_back_before_pull(self):
        override = self.target / "compose.override.yaml"
        for changes in ('ports: !override\n      - "8081:80"\n      - "443:443"',
                        'ports: !override\n      - "80:80"\n      - "443:443/udp"',
                        'environment:\n      BLUE_MAIL_HTTP_PORT: "8080"',
                        'environment:\n      BLUE_MAIL_HTTPS_PORT: "443 invalid"',
                        'environment:\n      BLUE_MAIL_HTTPS_PORT: "8443"'):
            with self.subTest(changes=changes):
                override.write_text("services:\n  blue-mail:\n    " + changes + "\n")
                before = {p.name: p.read_bytes() for p in self.target.iterdir()}
                result = self.upgrade(success=False, BLUE_MAIL_HTTP_PORT="80")
                self.assertIn(override.name, result.stderr)
                self.assertIn("80:80", result.stderr)
                self.assertIn("443:443", result.stderr)
                self.assertIn("已回退本次配置变更", result.stderr)
                self.assertFalse((self.target.parent / "pulled").exists())
                self.assertFalse((self.target.parent / "started").exists())
                self.assertTrue({p.name: p.read_bytes() for p in self.target.iterdir()} == before)

    def test_custom_override_extra_web_binding_rechecked_before_start(self):
        override = self.target / "docker-compose.override.yml"
        original = self.config.read_bytes()
        for key, binding in (("LISTENERS", "80:80"), ("LATE_LISTENER", "0.0.0.0:80:80")):
            with self.subTest(key=key):
                override.write_text(f'services:\n  blue-mail:\n    ports:\n      - "{binding}"\n')
                result = self.upgrade(success=False, **{key: "LISTEN 0 128 *:80 *:*"})
                self.assertIn("端口 80", result.stderr)
                self.assertEqual((self.target.parent / "pulled").exists(), key == "LATE_LISTENER")
                self.assertFalse((self.target.parent / "started").exists())
                self.assertTrue(self.config.read_bytes() == original)

    def test_custom_override_cannot_reuse_fallback_for_another_tcp_target(self):
        override = self.target / "docker-compose.override.yml"
        original = self.config.read_bytes()
        for target in (80, 8088):
            with self.subTest(target=target):
                override.write_text(f'services:\n  blue-mail:\n    ports:\n      - "8443:{target}"\n')
                result = self.upgrade(success=False, LISTENERS="LISTEN 0 128 *:443 *:*")
                self.assertIn("8443", result.stderr)
                self.assertIn("重复", result.stderr)
                self.assertFalse((self.target.parent / "pulled").exists())
                self.assertFalse((self.target.parent / "started").exists())
                self.assertTrue(self.config.read_bytes() == original)

    def test_alternative_overrides_are_backed_up_and_never_shadowed_by_port_migration(self):
        fixed = self.fixed_ports_installer()
        for name in ("compose.override.yml", "compose.override.yaml", "docker-compose.override.yaml"):
            with self.subTest(name=name):
                override = self.target / name
                data = b"services:\n  blue-mail:\n    environment:\n      KEEP_OVERRIDE: yes-please\n"
                override.write_bytes(data)
                self.upgrade(BLUE_MAIL_HTTP_PORT="80")
                self.assertEqual(self.service()["environment"]["KEEP_OVERRIDE"], "yes-please")
                self.assertTrue(any((directory / name).is_file() and (directory / name).read_bytes() == data
                                    for directory in self.target.parent.glob("blue-mail-backup-*")))
                self.upgrade(BLUE_MAIL_HTTP_PORT="9090")
                self.assertEqual(self.service()["environment"]["KEEP_OVERRIDE"], "yes-please")
                before = self.config.read_bytes()
                result = self.upgrade(script=fixed, success=False, BLUE_MAIL_HTTP_PORT="9090")
                self.assertIn(name, result.stderr)
                self.assertEqual(self.config.read_bytes(), before)
                self.assertEqual(override.read_bytes(), data)
                self.assertFalse((self.target / "docker-compose.override.yml").exists())
                override.unlink()

    def test_competing_overrides_are_rejected_before_either_becomes_inactive(self):
        self.upgrade(script=self.fixed_ports_installer())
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
        self.upgrade(script=self.fixed_ports_installer())
        original = {file.name: file.read_bytes() for file in self.target.iterdir()}
        directory = os.open(self.target, os.O_RDONLY)
        try:
            fcntl.flock(directory, fcntl.LOCK_EX)
            result = self.upgrade(success=False)
            self.assertIn("无法锁定安装目录", result.stderr)
        finally:
            os.close(directory)
        for port in ("80", "8180"):
            result = self.upgrade(success=False, PULL_EXIT="17", BLUE_MAIL_HTTP_PORT=port)
            self.assertEqual(result.returncode, 17)
            self.assertIn("已回退本次配置变更", result.stderr)
            self.assertTrue({file.name: file.read_bytes() for file in self.target.iterdir()} == original)


if __name__ == "__main__":
    unittest.main()
