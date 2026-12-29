#!/usr/bin/env python3
"""Exercise precompression and static asset delivery with real local Nginx."""
import gzip
import http.client
import os
from pathlib import Path
import resource
import shutil
import signal
import socket
import ssl
import subprocess
import tempfile
import time
import unittest

DEPLOY = Path(__file__).resolve().parents[2]
COMPRESS = DEPLOY.parent / "apps/web/scripts/precompress.sh"
NGINX = shutil.which("nginx", path=os.environ.get("PATH", os.defpath) + ":/usr/sbin:/usr/local/sbin")


def stop_nginx(process, timeout=5):
    process.terminate()
    try:
        process.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait(timeout=5)


class WebAssetsTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="blue-mail-assets-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.dist = self.root / "dist"
        (self.dist / "assets").mkdir(parents=True)
        (self.dist / "index.html").write_bytes(b"<html>SPA</html>")
        self.asset = self.dist / "assets/app-12345678.js"
        self.asset.write_bytes(b"console.log('hello');\n" * 100)

    def compress(self):
        subprocess.run(["sh", COMPRESS, self.dist], check=True, timeout=10)

    def test_gzip_is_reproducible_and_keeps_original(self):
        original = self.asset.read_bytes()
        self.compress()
        compressed = self.asset.with_suffix(".js.gz").read_bytes()
        self.assertEqual(gzip.decompress(compressed), original)
        self.assertEqual(self.asset.read_bytes(), original)
        self.assertFalse((self.dist / "index.html.gz").exists())
        os.utime(self.asset, (100000, 100000))
        self.compress()
        self.assertEqual(self.asset.with_suffix(".js.gz").read_bytes(), compressed)

    def test_recompress_after_asset_shrinks(self):
        self.compress()
        compressed = self.asset.with_suffix(".js.gz")
        self.assertTrue(compressed.exists())
        self.asset.write_bytes(b"x" * 512)
        self.compress()
        self.assertFalse(compressed.exists())
        self.assertEqual(self.asset.read_bytes(), b"x" * 512)

    def test_recompress_preserves_open_gzip_while_publishing_new_bytes(self):
        self.compress()
        compressed = self.asset.with_suffix(".js.gz")
        original = self.asset.read_bytes()
        with compressed.open("rb") as previous:
            self.asset.write_bytes(b"console.log('updated');\n" * 100)
            self.asset.chmod(0o644)
            os.utime(self.asset, (100000, 100000))
            self.compress()
            self.assertEqual(gzip.decompress(previous.read()), original)
        self.assertEqual(gzip.decompress(compressed.read_bytes()), self.asset.read_bytes())
        self.assertEqual(compressed.stat().st_mode & 0o777, 0o644)
        self.assertEqual(compressed.stat().st_mtime_ns, self.asset.stat().st_mtime_ns)

    def test_compression_failure_keeps_previous_copy_and_propagates(self):
        self.compress()
        compressed = self.asset.with_suffix(".js.gz")
        previous = compressed.read_bytes()
        self.asset.write_bytes(os.urandom(4096))

        def limit_output_file():
            # Make real gzip fail after writing part of the new stream.
            resource.setrlimit(resource.RLIMIT_FSIZE, (1024, 1024))

        result = subprocess.run(["sh", COMPRESS, self.dist], timeout=10,
                                capture_output=True, preexec_fn=limit_output_file)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(compressed.read_bytes(), previous)
        self.assertEqual(set(compressed.parent.iterdir()), {self.asset, compressed})

    def test_incremental_build_drops_orphaned_precompressed_files(self):
        retired = [self.asset, self.dist / "theme-boot.js", self.dist / "old data.json"]
        for source in retired:
            source.write_bytes(b"retired" * 100)
        unrelated = self.dist / "download.tar.gz"
        unrelated.write_bytes(b"unrelated")
        self.compress()
        for source in retired:
            self.assertTrue(Path(str(source) + ".gz").is_file())
            source.unlink()
        self.compress()
        for source in retired:
            self.assertFalse(Path(str(source) + ".gz").exists())
        self.assertEqual(unrelated.read_bytes(), b"unrelated")

    def serve(self, config, tls, *, shutdown_timeout=5):
        # Bind only on loopback. Use the shipping locations, headers and gzip settings.
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        config = config.replace("listen 80;", f"listen 127.0.0.1:{port};")
        if tls:
            config = config.replace("listen 443 ssl;", f"listen 127.0.0.1:{port} ssl;")
            config = config.replace("/certs/", str(self.root) + "/")
        config = config.replace("/usr/share/nginx/html", str(self.dist))
        config = config.replace("/etc/nginx/snippets/", str(DEPLOY / "all-in-one") + "/")
        config = config.replace("/dev/stdout", str(self.root / "access.log")).replace("/dev/stderr", "stderr")
        config_path = self.root / f"nginx-{port}.conf"
        config_path.write_text(f"daemon off; master_process off; pid nginx-{port}.pid; error_log stderr;" + """
            events {}
            http {
                access_log off;
                client_body_temp_path client; proxy_temp_path proxy;
                fastcgi_temp_path fastcgi; uwsgi_temp_path uwsgi; scgi_temp_path scgi;
                types { application/javascript js; text/html html; }
        """ + config + "\n}")
        proc = subprocess.Popen([NGINX, "-e", "stderr", "-p", str(self.root), "-c", str(config_path)])
        self.addCleanup(stop_nginx, proc, shutdown_timeout)
        if tls:
            context = ssl.create_default_context(cafile=str(self.root / "fullchain.pem"))
            conn = http.client.HTTPSConnection("127.0.0.1", port, timeout=3, context=context)
        else:
            conn = http.client.HTTPConnection("127.0.0.1", port, timeout=3)
        self.addCleanup(conn.close)
        for _ in range(100):
            self.assertIsNone(proc.poll(), "nginx startup failed")
            try:
                conn.connect()
                return conn
            except ConnectionRefusedError:
                time.sleep(0.02)
        self.fail("nginx did not start")

    def check_private_access_log(self, conn, api=False, split=False):
        log_path = self.root / "access.log"
        previous_size = log_path.stat().st_size if log_path.exists() else 0
        paths = ["/tg?tgWebAppData=private-launch", "/theme-boot.js?v=private-query"]
        expected = [b"GET /tg HTTP/1.1" if split else b"GET /index.html HTTP/1.1",
                    b"GET /theme-boot.js HTTP/1.1"]
        if api:
            paths += ["/api/auth/linuxdo/callback?code=private-code&state=private-state",
                      "/api/telegram/webhook/private-path"]
            expected += [b"GET /api/auth/linuxdo/callback HTTP/1.1",
                         b"GET /api/telegram/webhook/[redacted] HTTP/1.1"]
        for path in paths:
            conn.request("GET", path, headers={"Referer": "https://example.test/tg?tgWebAppData=private-ref"})
            response = conn.getresponse()
            response.read()
            self.assertEqual(response.status, 200)
        # The log handler can run after the client has received the full body.
        for _ in range(100):
            log = log_path.read_bytes()[previous_size:] if log_path.exists() else b""
            self.assertFalse(b"private-" in log, "access log exposed request credentials")
            if all(entry in log for entry in expected):
                return
            time.sleep(0.02)
        self.fail("access log did not record all expected requests")

    def check_site(self, config, security_headers=False, tls=False):
        self.compress()
        conn = self.serve(config, tls)

        def get(path, status=200, **headers):
            conn.request("GET", path, headers=headers)
            response = conn.getresponse()
            body = response.read()
            self.assertEqual(response.status, status, path)
            self.assertEqual(response.headers.get_all("Strict-Transport-Security"),
                             ["max-age=63072000; includeSubDomains"] if tls else None)
            if security_headers:
                self.assertTrue(response.getheader("Content-Security-Policy"))
                self.assertEqual(response.getheader("X-Content-Type-Options"), "nosniff")
            return response.headers, body

        headers, body = get("/profile?tab=sharing")
        self.assertEqual(body, (self.dist / "index.html").read_bytes())
        self.assertEqual(headers["Cache-Control"], "no-cache")
        # A deployment replaces files atomically while workers are still serving SPA routes.
        # Warm both versions of the entry point before swapping them on disk.
        index = self.dist / "index.html"
        original = b"<html>old</html>" * 80
        index.write_bytes(original)
        self.compress()
        validators = {}
        for encoding in ("identity", "gzip"):
            for _ in range(3):
                headers, body = get("/index.html", **{"Accept-Encoding": encoding})
                self.assertEqual(gzip.decompress(body) if encoding == "gzip" else body, original)
            path = index if encoding == "identity" else self.dist / "index.html.gz"
            stat = path.stat()
            validators[encoding] = {
                "If-Modified-Since": headers["Last-Modified"],
                "If-None-Match": f'"{int(stat.st_mtime):x}-{stat.st_size:x}"',
            }
        # Reproducible builds can give different, same-size entry points the same mtime.
        # Exercise both legacy ETags and Last-Modified-only browser revalidations.
        updated = b"<html>new</html>" * 80
        for path, content in ((index, updated), (self.dist / "index.html.gz", gzip.compress(updated, mtime=0))):
            staged = path.with_suffix(".tmp")
            staged.write_bytes(content)
            stamp = path.stat().st_mtime_ns
            os.utime(staged, ns=(stamp, stamp))
            staged.replace(path)
        for encoding in ("identity", "gzip"):
            headers, body = get("/admin", **{"Accept-Encoding": encoding})
            if encoding == "gzip":
                self.assertEqual(headers.get("Content-Encoding"), "gzip")
                body = gzip.decompress(body)
            self.assertEqual(body, updated)
            for key, validator in validators[encoding].items():
                _, body = get("/index.html", **{"Accept-Encoding": encoding, key: validator})
                self.assertEqual(gzip.decompress(body) if encoding == "gzip" else body, updated)
        headers, body = get("/assets/" + self.asset.name, **{"Accept-Encoding": "gzip"})
        self.assertIn("immutable", headers["Cache-Control"])
        self.assertEqual(headers["Content-Encoding"], "gzip")
        self.assertEqual(body, self.asset.with_suffix(".js.gz").read_bytes())
        self.assertEqual(get("/assets/" + self.asset.name)[1], self.asset.read_bytes())
        # Multiple early requests must not cache a negative lookup during rollout.
        for _ in range(3):
            self.assertIsNone(get("/assets/missing.js", 404)[0]["Cache-Control"])
        published = self.dist / "assets/missing.js"
        published.write_bytes(b"console.log('published');" * 100)
        self.compress()
        headers, body = get("/assets/missing.js", **{"Accept-Encoding": "gzip"})
        self.assertIn("immutable", headers["Cache-Control"])
        self.assertEqual(gzip.decompress(body), published.read_bytes())
        self.assertEqual(get("/assets/missing.js")[1], published.read_bytes())
        for name in ("theme-boot.js", "telegram-web-app.js"):
            path = "/" + name
            self.assertIsNone(get(path, 404)[0]["Cache-Control"])
            (self.dist / name).write_bytes(b"void 0;")
            headers, body = get(path)
            self.assertEqual(body, b"void 0;")
            self.assertIn("max-age=300", headers["Cache-Control"])
            get(path, 304, **{"If-None-Match": headers["ETag"]})
            # A new build can replace a script while workers still have its old inode open.
            # A versioned request must not populate the new browser cache with those bytes.
            staged = self.dist / (name + ".tmp")
            staged.write_bytes(b"void 123;")
            staged.replace(self.dist / name)
            headers, body = get(path + "?v=next")
            self.assertEqual(body, b"void 123;")
        self.check_private_access_log(conn)

    @unittest.skipUnless(NGINX, "nginx unavailable")
    def test_standalone(self):
        self.check_site((DEPLOY / "nginx/web.conf").read_text())

    @unittest.skipUnless(NGINX, "nginx unavailable")
    def test_shutdown_reaps_an_unresponsive_nginx(self):
        conn = self.serve("server { listen 80; return 200 'ok'; }", tls=False, shutdown_timeout=0.1)
        conn.request("GET", "/")
        self.assertEqual(conn.getresponse().read(), b"ok")
        pid_file, = self.root.glob("nginx-*.pid")
        pid = int(pid_file.read_text())
        os.kill(pid, signal.SIGSTOP)
        self.doCleanups()
        with self.assertRaises(ProcessLookupError):
            os.kill(pid, 0)

    @unittest.skipUnless(NGINX, "nginx unavailable")
    def test_acme_challenge_tracks_creation_and_removal(self):
        settings = (DEPLOY / "all-in-one/nginx-map.conf").read_text()
        app = (DEPLOY / "all-in-one/nginx-app.conf").read_text()
        template = (DEPLOY / "all-in-one/nginx-http.conf").read_text()
        config = template.replace("listen 80 default_server;", "listen 80;")
        config = config.replace("__BLUE_MAIL_ACME_ROOT__", str(self.root))
        config = config.replace("include /etc/nginx/snippets/nginx-app.conf;", app)
        conn = self.serve(settings + config, tls=False)
        path = "/.well-known/acme-challenge/token"
        challenge = self.root / path.lstrip("/")
        challenge.parent.mkdir(parents=True)

        def check(status, body=None):
            conn.request("GET", path)
            response = conn.getresponse()
            content = response.read()
            self.assertEqual(response.status, status)
            if body is not None:
                self.assertEqual(content, body)

        check(404)
        challenge.write_bytes(b"proof")
        for _ in range(3):
            check(200, b"proof")
        challenge.unlink()
        check(404)

    @unittest.skipUnless(NGINX, "nginx unavailable")
    def test_all_in_one(self):
        settings = (DEPLOY / "all-in-one/nginx-map.conf").read_text()
        app = (DEPLOY / "all-in-one/nginx-app.conf").read_text()
        config = settings + "server { listen 80;\n" + app + "\n}"
        self.check_site(config, security_headers=True)
        self.check_forwarded_protocol(config)

    def check_forwarded_protocol(self, config, tls=False, split=False):
        # A loopback upstream echoes the protocol the API uses to set Secure cookies.
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            address = f"127.0.0.1:{sock.getsockname()[1]}"
        config = config.replace("127.0.0.1:8080", address).replace("api:8080", address)
        config = config.replace("web:80", address)
        config += "\nserver { listen " + address + """;
          location /api/error { return 403; }
          location /api/connection/ { return 200 "$connection:$uri"; }
          location /api/ { return 200 $http_x_forwarded_proto; }
          location / { add_header Cache-Control immutable; return 200 "$connection:$uri"; }
        }"""
        conn = self.serve(config, tls)
        (self.dist / "theme-boot.js").write_bytes(b"void 123;")
        self.check_private_access_log(conn, api=True, split=split)
        for incoming in (None, "https", "http", "invalid"):
            headers = {"X-Forwarded-Proto": incoming} if incoming else {}
            conn.request("GET", "/api/me", headers=headers)
            response = conn.getresponse()
            self.assertEqual(response.status, 200)
            self.assertEqual(response.read(), b"https" if tls or incoming == "https" else b"http")

        for path, status in (("/api/me", 200), ("/api/error", 403)):
            conn.request("GET", path)
            response = conn.getresponse()
            response.read()
            self.assertEqual(response.status, status)
            self.assertIn("no-store", response.getheader("Cache-Control", ""))
            self.assertEqual(response.getheader("X-Content-Type-Options"), "nosniff")
            self.assertTrue(response.getheader("Content-Security-Policy"))
        prefixes = ("/assets/", "/api/connection/") if split else ("/api/connection/",)
        # Upstream $connection identifies the TCP socket, independently of the client.
        for prefix in prefixes:
            connections = set()
            for i in range(12):
                path = f"{prefix}{i}.js"
                conn.request("GET", path)
                response = conn.getresponse()
                self.assertEqual(response.status, 200)
                connection, uri = response.read().decode().split(":", 1)
                self.assertEqual(uri, path)
                connections.add(connection)
                expected = "immutable" if prefix == "/assets/" else "no-store"
                self.assertEqual(response.getheader("Cache-Control"), expected)
            self.assertEqual(len(connections), 1, prefix)

    @unittest.skipUnless(NGINX, "nginx unavailable")
    def test_split_stack_forwarded_protocol(self):
        self.check_forwarded_protocol((DEPLOY / "nginx/default.conf").read_text(), split=True)

    def create_cert(self):
        subprocess.run([
            "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
            "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1",
            "-keyout", "privkey.pem", "-out", "fullchain.pem",
        ], cwd=self.root, check=True, timeout=15, capture_output=True)

    @unittest.skipUnless(NGINX and shutil.which("openssl"), "nginx or openssl unavailable")
    def test_http_redirect_uses_published_https_port(self):
        self.create_cert()
        data = self.root / "mail & certs"
        data.mkdir()
        for name in ("fullchain.pem", "privkey.pem"):
            (self.root / name).rename(data / name)
        dovecot = self.root / "dovecot.conf"
        shutil.copyfile(DEPLOY / "dovecot/dovecot.conf", dovecot)
        bin_dir = self.root / "bin"
        bin_dir.mkdir()
        # Isolate the installer from system mail daemons. The rendered redirect
        # is validated and exercised by a real loopback Nginx instance below.
        for name, body in {
            "postconf": "exit 0",
            "postfix": "exit 0",
            "doveadm": "exit 0",
            "nginx": "exit 0",
            "sed": '''for arg do
                shift
                if [ "$arg" = /etc/dovecot/dovecot.conf ]; then arg="$TEST_DOVECOT"; fi
                set -- "$@" "$arg"
            done
            exec /bin/sed "$@"''',
            "cat": 'case "$1" in *.pid) exit 1;; esac; exec /bin/cat "$@"',
        }.items():
            script = bin_dir / name
            script.write_text("#!/bin/sh\n" + body + "\n")
            script.chmod(0o755)
        target = self.root / "rendered.conf"
        env = {
            **os.environ,
            "PATH": str(bin_dir) + os.pathsep + os.defpath,
            "BLUE_MAIL_DATA_DIR": str(data),
            "TEST_DOVECOT": str(dovecot),
            "BLUE_MAIL_PUBLIC_HOSTNAME": "mail.example.test",
            "BLUE_MAIL_NGINX_CONF": str(target),
            "BLUE_MAIL_NGINX_TEMPLATES": str(DEPLOY / "all-in-one"),
            "BLUE_MAIL_TLS_CERT_FILE": str(data / "fullchain.pem"),
            "BLUE_MAIL_TLS_KEY_FILE": str(data / "privkey.pem"),
        }
        for published, suffix in (("", ""), ("8443", ":8443"), ("443", "")):
            with self.subTest(port=published):
                subprocess.run(["sh", DEPLOY / "all-in-one/tls-apply.sh"], check=True,
                               env={**env, "BLUE_MAIL_HTTPS_PORT": published},
                               capture_output=True, timeout=10)
                config = target.read_text().split("# BEGIN BLUE-MAIL-REDIRECT")[1]
                config = config.split("# END BLUE-MAIL-REDIRECT")[0]
                conn = self.serve(config, tls=False)
                conn.request("GET", "/profile?tab=sharing", headers={"Host": "mail.example.test:8080"})
                response = conn.getresponse()
                response.read()
                self.assertEqual(response.status, 301)
                self.assertEqual(response.getheader("Location"),
                                 f"https://mail.example.test{suffix}/profile?tab=sharing")
                challenge = data / "acme/.well-known/acme-challenge/token"
                challenge.parent.mkdir(parents=True, exist_ok=True)
                challenge.write_text("challenge")
                conn.request("GET", "/.well-known/acme-challenge/token")
                response = conn.getresponse()
                self.assertEqual(response.status, 200)
                self.assertEqual(response.read(), b"challenge")

        # Load the rendered certificate and key using the actual target paths.
        lines = dovecot.read_text().splitlines()
        self.assertIn(f"ssl_server_cert_file = {data}/fullchain.pem", lines)
        self.assertIn(f"ssl_server_key_file = {data}/privkey.pem", lines)
        server = "server {" + target.read_text().rsplit("server {", 1)[1]
        server = server.replace("443 ssl default_server", "443 ssl")
        server = server.replace("include /etc/nginx/snippets/nginx-app.conf;", "return 200 'ok';")
        shutil.copyfile(data / "fullchain.pem", self.root / "fullchain.pem")
        conn = self.serve(server, tls=True)
        conn.request("GET", "/")
        self.assertEqual(conn.getresponse().read(), b"ok")

    @unittest.skipUnless(NGINX and shutil.which("openssl"), "nginx or openssl unavailable")
    def test_all_in_one_https(self):
        self.create_cert()
        settings = (DEPLOY / "all-in-one/nginx-map.conf").read_text()
        template = (DEPLOY / "all-in-one/nginx-https.conf").read_text()
        # Run only the TLS virtual host with the same nested locations as the image.
        config = "server {" + template.rsplit("server {", 1)[1]
        config = config.replace("443 ssl default_server", "443 ssl")
        config = config.replace("__BLUE_MAIL_HOSTNAME__", "localhost")
        config = config.replace("__BLUE_MAIL_ACME_ROOT__", str(self.root))
        config = config.replace("__BLUE_MAIL_CERT__", "/certs/fullchain.pem")
        config = config.replace("__BLUE_MAIL_KEY__", "/certs/privkey.pem")
        config = config.replace("include /etc/nginx/snippets/nginx-app.conf;",
                                (DEPLOY / "all-in-one/nginx-app.conf").read_text())
        self.check_site(settings + config, security_headers=True, tls=True)
        self.check_forwarded_protocol(settings + config, tls=True)

    @unittest.skipUnless(NGINX and shutil.which("openssl"), "nginx or openssl unavailable")
    def test_host_https(self):
        self.create_cert()
        config = (DEPLOY / "host-nginx/ssl-443.conf").read_text()
        self.check_site(config, security_headers=True, tls=True)
        self.check_forwarded_protocol(config, tls=True)


if __name__ == "__main__":
    unittest.main()
