"""Run the TLS helper against private templates and isolated daemon commands."""
import fcntl
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parents[1]


class TLSApplyTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.target = self.root / "conf.d/default.conf"
        self.target.parent.mkdir()
        self.mail = self.root / "mail-changes"
        self.stub("postconf", 'echo postconf >> "$TEST_ROOT/mail-changes"')
        self.stub("postfix", "exit 0")
        self.stub("doveadm", "exit 0")
        self.stub("cat", '''if [ "$1" = /run/nginx.pid ]; then echo "$TEST_PID"; else exec /bin/cat "$@"; fi''')
        self.stub("sed", '''for arg do
    if [ "$arg" = /etc/dovecot/dovecot.conf ]; then
        echo dovecot >> "$TEST_ROOT/mail-changes"
        exit 0
    fi
done
exec /bin/sed "$@"''')
        self.stub("nginx", '''case "$1" in
    -t) test -s "$BLUE_MAIL_NGINX_CONF" || exit 1
        echo checking > "$TEST_ROOT/checking"
        exit "$CHECK_EXIT" ;;
    -s) test "$2" = reload || exit 1; exit "$RELOAD_EXIT" ;;
    *) exit 2 ;;
esac''')
        self.env = {
            "PATH": f"{self.root}:/usr/bin:/bin", "TEST_ROOT": str(self.root),
            "BLUE_MAIL_NGINX_CONF": str(self.target), "BLUE_MAIL_NGINX_TEMPLATES": str(HERE),
            "BLUE_MAIL_DATA_DIR": str(self.root / "data"), "BLUE_MAIL_PUBLIC_HOSTNAME": "mail.example.test",
            "CHECK_EXIT": "0", "RELOAD_EXIT": "0", "TEST_PID": str(os.getpid()),
        }

    def stub(self, name, body):
        path = self.root / name
        path.write_text("#!/bin/sh\nset -eu\n" + body + "\n")
        path.chmod(0o700)

    def apply(self, *args, **overrides):
        return subprocess.run(["sh", HERE / "tls-apply.sh", *args], env=self.env | overrides,
                              capture_output=True, text=True, timeout=8)

    def test_startup_only_writes_configs_even_if_old_pid_is_alive(self):
        self.stub("postfix", 'touch "$TEST_ROOT/unexpected-reload"')
        self.stub("doveadm", 'touch "$TEST_ROOT/unexpected-reload"')
        result = self.apply("--startup", RELOAD_EXIT="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((self.root / "checking").exists())
        self.assertTrue(self.target.exists())
        self.assertIn("dovecot", self.mail.read_text())
        self.assertFalse((self.root / "unexpected-reload").exists())

    def test_live_mail_reload_failure_is_reported_after_trying_both_services(self):
        for tool in ("postfix", "doveadm"):
            self.stub(tool, '''test "$1" = reload
tool=${0##*/}
echo "$tool" >> "$TEST_ROOT/attempts"
test "$tool" != "$FAIL_TOOL"''')
        attempts = self.root / "attempts"
        for tool in ("postfix", "doveadm", "none"):
            with self.subTest(tool=tool):
                attempts.unlink(missing_ok=True)
                result = self.apply(FAIL_TOOL=tool)
                self.assertEqual(result.returncode == 0, tool == "none", result.stderr)
                self.assertEqual(attempts.read_text().splitlines(), ["postfix", "doveadm"])
                if tool != "none":
                    self.assertIn(tool, result.stderr)
                    self.assertNotIn("tls: ", result.stdout)

    def test_check_and_reload_failures_restore_original_before_mail_updates(self):
        for failure in ("CHECK_EXIT", "RELOAD_EXIT"):
            for previous in (b"old config", b"", None):
                with self.subTest(failure=failure, previous=previous):
                    self.mail.unlink(missing_ok=True)
                    self.target.unlink(missing_ok=True)
                    if previous is not None:
                        self.target.write_bytes(previous)
                        self.target.chmod(0o640)
                    result = self.apply(**{failure: "1"})
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn("校验失败" if failure == "CHECK_EXIT" else "reload 失败", result.stderr)
                    self.assertNotIn("tls: ", result.stdout)
                    if previous is not None:
                        self.assertEqual(self.target.read_bytes(), previous)
                        self.assertEqual(self.target.stat().st_mode & 0o777, 0o640)
                    self.assertEqual(list(self.target.parent.iterdir()), [] if previous is None else [self.target])
                    self.assertFalse(self.mail.exists())

    def test_concurrent_config_change_cancels_reload_and_survives_rollback(self):
        self.stub("nginx", '''case "$1" in
    -t) case "$CHANGE" in
            replace) printf external > "$TEST_ROOT/new"; mv "$TEST_ROOT/new" "$BLUE_MAIL_NGINX_CONF" ;;
            edit) printf external > "$BLUE_MAIL_NGINX_CONF" ;;
            remove) rm "$BLUE_MAIL_NGINX_CONF" ;;
        esac
        exit "$CHECK_EXIT" ;;
    -s) touch "$TEST_ROOT/reloaded" ;;
esac''')
        for change in ("replace", "edit", "remove"):
            for code in ("0", "1"):
                with self.subTest(change=change, code=code):
                    self.target.write_bytes(b"original")
                    result = self.apply(CHANGE=change, CHECK_EXIT=code)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse((self.root / "reloaded").exists())
                    self.assertFalse(self.mail.exists())
                    if change == "remove":
                        self.assertFalse(self.target.exists())
                    else:
                        self.assertEqual(self.target.read_bytes(), b"external")
                    self.assertFalse(list(self.target.parent.glob(".blue-mail-tls.*")))

    def test_render_does_not_overwrite_a_concurrent_config(self):
        self.stub("sed", '''for arg do
    case "$arg" in
        /etc/dovecot/dovecot.conf) exit 1 ;;
        */nginx-http.conf) printf external > "$BLUE_MAIL_NGINX_CONF" ;;
    esac
done
exec /bin/sed "$@"''')
        for exists in (False, True):
            with self.subTest(exists=exists):
                if exists:
                    self.target.write_bytes(b"original")
                result = self.apply()
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(self.target.read_bytes(), b"external")
                self.assertFalse((self.root / "checking").exists())
                self.assertFalse(self.mail.exists())

    def test_failed_openssl_commands_cannot_select_https_from_partial_output(self):
        tls = self.root / "data/tls"
        tls.mkdir(parents=True)
        for name in ("fullchain.pem", "privkey.pem"):
            (tls / name).write_text("fixture")
        self.stub("openssl", '''echo same-output
test "$1" != "$FAIL_STEP"''')
        for step in ("x509", "pkey"):
            with self.subTest(step=step):
                result = self.apply("--startup", FAIL_STEP=step)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("模式=http（", result.stdout)
                self.assertNotIn("ssl_certificate", self.target.read_text())
                self.assertNotIn("same-output", result.stdout + result.stderr)

    def test_key_replaced_during_certificate_read_is_not_opened(self):
        self.target.write_bytes(b"original")
        tls = self.root / "data/tls"
        tls.mkdir(parents=True)
        for name in ("fullchain.pem", "privkey.pem"):
            (tls / name).write_text("fixture")
        self.stub("openssl", '''case "$1" in
    x509) rm "$BLUE_MAIL_DATA_DIR/tls/privkey.pem"; mkfifo "$BLUE_MAIL_DATA_DIR/tls/privkey.pem" ;;
    pkey) touch "$TEST_ROOT/opened" ;;
esac
echo fixture''')
        result = self.apply()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.root / "opened").exists())
        self.assertFalse((self.root / "checking").exists())
        self.assertEqual(self.target.read_bytes(), b"original")
        self.assertFalse(self.mail.exists())

    def test_pair_rotation_during_validation_cancels_reload_even_for_http(self):
        self.stub("openssl", "echo fixture")
        self.stub("nginx", '''case "$1" in
    -t) case "$CHANGE" in
            appear) mkdir -p "$BLUE_MAIL_DATA_DIR/tls"
                touch "$BLUE_MAIL_DATA_DIR/tls/fullchain.pem" "$BLUE_MAIL_DATA_DIR/tls/privkey.pem" ;;
            edit) printf updated > "$BLUE_MAIL_TLS_KEY_FILE" ;;
            replace) printf fixture > "$TEST_ROOT/new"; mv "$TEST_ROOT/new" "$BLUE_MAIL_TLS_CERT_FILE" ;;
        esac ;;
    -s) touch "$TEST_ROOT/reloaded" ;;
esac''')
        for change in ("appear", "edit", "replace"):
            with self.subTest(change=change):
                data = self.root / change
                self.target.write_bytes(b"original")
                env = {"BLUE_MAIL_DATA_DIR": str(data), "CHANGE": change}
                if change != "appear":
                    pair = data / ("tls" if change == "edit" else "external")
                    pair.mkdir(parents=True)
                    for kind, name in (("CERT", "fullchain.pem"), ("KEY", "privkey.pem")):
                        (pair / name).write_text("fixture")
                        env[f"BLUE_MAIL_TLS_{kind}_FILE"] = str(pair / name)
                result = self.apply(**env)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse((self.root / "reloaded").exists())
                self.assertFalse(self.mail.exists())
                self.assertEqual(self.target.read_bytes(), b"original")
                self.assertEqual(list(self.target.parent.iterdir()), [self.target])

    def test_rotation_after_nginx_reload_stops_mail_without_reverting_loaded_config(self):
        self.target.write_bytes(b"original")
        tls = self.root / "data/tls"
        tls.mkdir(parents=True)
        for name in ("fullchain.pem", "privkey.pem"):
            (tls / name).write_text("fixture")
        self.stub("openssl", "echo fixture")
        self.stub("nginx", '''if [ "$1" = -s ]; then
    cp "$BLUE_MAIL_NGINX_CONF" "$TEST_ROOT/loaded"
    rm "$BLUE_MAIL_DATA_DIR/tls/privkey.pem"
fi''')
        result = self.apply()
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("tls: ", result.stdout)
        self.assertFalse(self.mail.exists())
        self.assertEqual(self.target.read_bytes(), (self.root / "loaded").read_bytes())
        self.assertIn(b"ssl_certificate", self.target.read_bytes())

    def test_special_files_are_never_opened_as_certificates(self):
        tls = self.root / "data/tls"
        tls.mkdir(parents=True)
        os.mkfifo(tls / "privkey.pem")
        (tls / "fullchain.pem").touch()
        self.stub("openssl", 'touch "$TEST_ROOT/attempted"; exit 1')
        for env in ({}, {"BLUE_MAIL_TLS_CERT_FILE": str(tls / "fullchain.pem"),
                         "BLUE_MAIL_TLS_KEY_FILE": str(tls / "privkey.pem")}):
            result = self.apply("--startup", **env)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertFalse((self.root / "attempted").exists())

    def test_live_apply_keeps_https_on_invalid_pair_but_allows_removal(self):
        tls = self.root / "data/tls"
        tls.mkdir(parents=True)
        cert, key = tls / "fullchain.pem", tls / "privkey.pem"
        cert.write_text("fixture")
        key.write_text("fixture")
        self.stub("openssl", '''case "$1" in
    x509) echo fixture ;;
    pkey) echo "${PAIR:-fixture}" ;;
esac''')
        result = self.apply("--startup")
        self.assertEqual(result.returncode, 0, result.stderr)
        previous = self.target.read_text()
        self.assertIn("ssl_certificate", previous)
        self.mail.unlink()
        (self.root / "checking").unlink()
        for case in ("mismatch", "partial", "fifo", "dangling", "custom"):
            with self.subTest(case=case):
                env = {}
                if case == "mismatch":
                    env["PAIR"] = "different"
                elif case == "partial":
                    key.unlink()
                elif case == "fifo":
                    os.mkfifo(key)
                elif case == "dangling":
                    key.unlink()
                    key.symlink_to(self.root / "absent")
                else:
                    key.unlink()
                    custom = cert.rename(self.root / "custom.crt")
                    env.update(BLUE_MAIL_TLS_CERT_FILE=str(custom), BLUE_MAIL_TLS_KEY_FILE=str(key))
                result = self.apply(**env)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(self.target.read_text(), previous)
                self.assertFalse(self.mail.exists())
                self.assertFalse((self.root / "checking").exists())
        # The API deliberately removes both managed files for certificate source none.
        result = self.apply()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("ssl_certificate", self.target.read_text())
        self.assertTrue(self.mail.exists())

    def test_disappeared_external_pair_cannot_disable_live_https(self):
        external = self.root / "external"
        external.mkdir()
        cert, key = external / "fullchain.pem", external / "privkey.pem"
        cert.write_text("fixture")
        key.write_text("fixture")
        self.stub("openssl", "echo fixture")
        custom = dict(BLUE_MAIL_TLS_CERT_FILE=str(cert), BLUE_MAIL_TLS_KEY_FILE=str(key))
        result = self.apply("--startup", **custom)
        self.assertEqual(result.returncode, 0, result.stderr)
        previous = self.target.read_bytes()
        self.assertIn(b"ssl_certificate", previous)
        self.mail.unlink()
        (self.root / "checking").unlink()
        external.rename(self.root / "offline")
        for overrides in (custom, {"BLUE_MAIL_TLS_CERT_FILE": str(cert)}, {"BLUE_MAIL_TLS_KEY_FILE": str(key)}):
            result = self.apply(**overrides)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(self.target.read_bytes(), previous)
            self.assertFalse(self.mail.exists())
            self.assertFalse((self.root / "checking").exists())
        # entrypoint exports these defaults even after deliberate managed removal.
        managed = self.root / "data/tls"
        result = self.apply(BLUE_MAIL_TLS_CERT_FILE=str(managed / cert.name),
                            BLUE_MAIL_TLS_KEY_FILE=str(managed / key.name))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(b"ssl_certificate", self.target.read_bytes())
        result = self.apply("--startup", **custom)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(b"ssl_certificate", self.target.read_bytes())

    def test_ambiguous_nginx_paths_fail_before_publication(self):
        self.target.write_bytes(b"old config")
        for name in ('mail"box', "mail$box", "mail\\box", "mail\nbox"):
            with self.subTest(name=name):
                result = self.apply(BLUE_MAIL_DATA_DIR=str(self.root / name))
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(self.target.read_bytes(), b"old config")
                self.assertFalse(self.mail.exists())
                self.assertEqual(list(self.target.parent.iterdir()), [self.target])

    def test_replacement_is_atomic_for_existing_readers(self):
        self.target.write_bytes(b"old config")
        with self.target.open("rb") as reader:
            result = self.apply()
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(reader.read(), b"old config")
        self.assertIn(str(self.root / "data/acme"), self.target.read_text())
        self.assertIn("postconf", self.mail.read_text())
        self.assertIn("dovecot", self.mail.read_text())
        self.assertEqual(list(self.target.parent.iterdir()), [self.target])

    def test_replaced_directory_is_never_managed_under_an_old_lock(self):
        move_dir = '''dir=$(dirname "$BLUE_MAIL_NGINX_CONF")
mv "$dir" "$dir.old"
mkdir "$dir"
printf external > "$BLUE_MAIL_NGINX_CONF"'''
        self.stub("flock", '''/usr/bin/flock "$@"
if [ "$SWAP" = lock ]; then
''' + move_dir + '''
fi''')
        self.stub("nginx", '''if [ "$1" = -t ] && [ "$SWAP" = validation ]; then
''' + move_dir + '''
elif [ "$1" = -s ]; then touch "$TEST_ROOT/reloaded"; fi''')
        for when in ("lock", "validation"):
            with self.subTest(when=when):
                target = self.root / when / "default.conf"
                target.parent.mkdir()
                target.write_bytes(b"original")
                result = self.apply(BLUE_MAIL_NGINX_CONF=str(target), SWAP=when)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(target.read_bytes(), b"external")
                old = target.parent.with_suffix(".old") / target.name
                self.assertEqual(old.read_bytes(), b"original")
                for path in (old, target):
                    self.assertEqual(list(path.parent.iterdir()), [path])
                self.assertFalse(self.mail.exists())
                self.assertFalse((self.root / "reloaded").exists())

    def test_retargeted_config_link_cancels_reload_and_restores_previous_file(self):
        first, second = self.root / "first", self.root / "second"
        first.write_bytes(b"original")
        second.write_bytes(b"external")
        self.target.symlink_to(first)
        self.stub("nginx", '''case "$1" in
    -t) ln -sfn "$TEST_ROOT/second" "$BLUE_MAIL_NGINX_CONF" ;;
    -s) touch "$TEST_ROOT/reloaded" ;;
esac''')
        result = self.apply()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.target.resolve(), second)
        self.assertEqual(first.read_bytes(), b"original")
        self.assertEqual(second.read_bytes(), b"external")
        self.assertFalse(self.mail.exists())
        self.assertFalse((self.root / "reloaded").exists())

    def test_replaced_staging_cannot_supply_config_or_rollback_file(self):
        self.stub("swap-stage", '''
set -- "${BLUE_MAIL_NGINX_CONF%/*}"/.blue-mail-tls.*
test "$#" = 1
mv "$1" "$TEST_ROOT/displaced"
mkdir "$1"
printf external-new > "$1/new"
printf external-old > "$1/old"
''')
        self.stub("sed", '''for arg do
    case "$arg" in
        /etc/dovecot/dovecot.conf) touch "$TEST_ROOT/mail-changes"; exit 0 ;;
        */nginx-http.conf) if [ "$SWAP" = render ]; then swap-stage; fi ;;
    esac
done
exec /bin/sed "$@"''')
        self.stub("nginx", '''case "$1" in
    -t) touch "$TEST_ROOT/checked"
        if [ "$SWAP" = validation ]; then swap-stage; fi ;;
    -s) touch "$TEST_ROOT/reloaded" ;;
esac''')
        for phase in ("render", "validation"):
            with self.subTest(phase=phase):
                for marker in ("checked", "reloaded", "mail-changes"):
                    (self.root / marker).unlink(missing_ok=True)
                target = self.root / phase / "default.conf"
                target.parent.mkdir()
                target.write_bytes(b"original")
                result = self.apply(SWAP=phase, BLUE_MAIL_NGINX_CONF=str(target))
                (self.root / "displaced").rename(self.root / ("displaced-" + phase))
                self.assertEqual(target.read_bytes(), b"original")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("临时目录已被替换", result.stderr)
                self.assertEqual((self.root / "checked").exists(), phase == "validation")
                self.assertFalse((self.root / "reloaded").exists())
                self.assertFalse(self.mail.exists())
                replacement, = target.parent.glob(".blue-mail-tls.*")
                for name in ("new", "old"):
                    self.assertEqual((replacement / name).read_text(), "external-" + name)

    def test_concurrent_apply_waits_for_configuration_lock(self):
        lock = os.open(self.target.parent, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, lock)
        fcntl.flock(lock, fcntl.LOCK_EX)
        with subprocess.Popen(["sh", HERE / "tls-apply.sh"], env=self.env,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
            try:
                with self.assertRaises(subprocess.TimeoutExpired):
                    proc.wait(timeout=0.4)
                self.assertFalse((self.root / "checking").exists())
                self.assertFalse(self.target.exists())
                self.assertFalse(self.mail.exists())
            finally:
                fcntl.flock(lock, fcntl.LOCK_UN)
            _, err = proc.communicate(timeout=8)
            self.assertEqual(proc.returncode, 0, err)
        self.assertTrue(self.target.is_file())


if __name__ == "__main__":
    unittest.main()
