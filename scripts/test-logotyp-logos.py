"""Exercise the resumable crawler with local, out-of-order HTTP responses."""
from contextlib import redirect_stdout, redirect_stderr
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import io
import json
from pathlib import Path
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch
from urllib.parse import urlsplit

import requests


SCRIPT = Path(__file__).resolve().with_name("fetch-logotyp-logos.py")
spec = importlib.util.spec_from_file_location("crawler", SCRIPT)
crawler = importlib.util.module_from_spec(spec)
spec.loader.exec_module(crawler)


class CrawlTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.out = Path(temp.name) / "state.json"
        self.routes = {}
        self.hits = []
        self.stdout = io.StringIO()
        self.stderr = io.StringIO()
        self.on_request = None
        self.late = threading.Event()
        routes, hits, late = self.routes, self.hits, self.late

        class Provider(BaseHTTPRequestHandler):
            def do_GET(self):
                hits.append(self.path)
                code, body = routes.get(self.path, (404, ""))
                if self.path == "/logo/a/":
                    late.wait(timeout=2)
                self.send_response(code)
                self.end_headers()
                self.wfile.write(body.encode())
                if self.path == "/logo/b/":
                    late.set()

            def log_message(self, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Provider)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, args=(0.02,), daemon=True)
        thread.start()
        self.addCleanup(thread.join, 3)
        self.addCleanup(server.shutdown)
        get = requests.Session.get

        def local(session, url, **kwargs):
            if self.on_request:
                self.on_request()
            session.trust_env = False
            return get(session, f"http://127.0.0.1:{server.server_port}" + urlsplit(url).path, **kwargs)

        redirect = patch.object(requests.Session, "get", local)
        redirect.start()
        self.addCleanup(redirect.stop)

    def crawl(self):
        self.hits.clear()
        with patch.object(sys, "argv", [str(SCRIPT), "--out", str(self.out)]), \
                patch.object(crawler.time, "sleep"), redirect_stdout(self.stdout), redirect_stderr(self.stderr):
            return crawler.main()

    def test_new_output_directory_saves_checkpoints_and_resumes(self):
        root = self.out.parent
        publish = crawler.checkpoint
        for count in (2, 251):
            with self.subTest(pages=count):
                self.out = root / str(count) / "nested" / "state.json"
                pages = [f"/logo/brand{i:03}/" for i in range(count)]
                self.routes["/sitemap.xml"] = (
                    200, "".join(f"<loc>https://logotyp.us{p}</loc>" for p in pages))

                def fetch(session, path):
                    slug = path.split("/")[2]
                    return {"slug": slug, "domain": slug + ".test", "brand": slug, "svg": ""}

                snapshots = []

                def record(out, state):
                    publish(out, state)
                    snapshots.append(json.loads(out.read_text()))

                prepared_at_request = []

                def check_prepared_directory():
                    prepared_at_request.append(
                        self.out.parent.is_dir() and not any(self.out.parent.iterdir()))

                self.on_request = check_prepared_directory
                with patch.object(crawler, "fetch_page", fetch), \
                        patch.object(crawler, "checkpoint", record):
                    self.assertEqual(self.crawl(), 0)
                self.on_request = None
                self.assertEqual(prepared_at_request, [True])
                self.assertEqual([len(state["done"]) for state in snapshots],
                                 [2] if count == 2 else [250, 251])
                state = json.loads(self.out.read_text())
                self.assertEqual(state["done"], pages)
                self.assertEqual(state["failed"], [])
                self.assertEqual(set(state["cands"]), set(state["rows"]))
                self.assertEqual(len(state["rows"]), count)
                original = self.out.read_bytes()
                with patch.object(crawler, "fetch_page") as fetch_again:
                    self.assertEqual(self.crawl(), 0)
                fetch_again.assert_not_called()
                self.assertEqual(self.hits, ["/sitemap.xml"])
                self.assertEqual(self.out.read_bytes(), original)
                self.assertEqual(list(self.out.parent.iterdir()), [self.out])

    def assert_output_preparation_aborts(self):
        with self.assertRaises(SystemExit) as error:
            self.crawl()
        self.assertEqual(error.exception.code, 2)
        self.assertIn("cannot prepare output checkpoint", self.stderr.getvalue())
        self.assertEqual(self.hits, [])

    def test_output_parent_file_aborts_before_requests(self):
        blocked = self.out.parent / "blocked"
        blocked.write_bytes(b"keep parent file")
        self.out = blocked / "state.json"
        self.assert_output_preparation_aborts()
        self.assertEqual(blocked.read_bytes(), b"keep parent file")

    def test_output_directory_aborts_before_requests(self):
        self.out.mkdir()
        marker = self.out / "keep.txt"
        marker.write_bytes(b"keep directory")
        self.assert_output_preparation_aborts()
        self.assertEqual(list(self.out.iterdir()), [marker])
        self.assertEqual(marker.read_bytes(), b"keep directory")

    def test_checkpoint_preparation_failure_aborts_before_requests(self):
        original = b'{"rows":{},"cands":{},"done":[],"failed":[]}'
        for existing in (False, True):
            with self.subTest(existing=existing):
                if existing:
                    self.out.write_bytes(original)
                with patch.object(crawler.tempfile, "NamedTemporaryFile",
                                  side_effect=OSError("injected checkpoint preparation failure")):
                    self.assert_output_preparation_aborts()
                if existing:
                    self.assertEqual(self.out.read_bytes(), original)
                else:
                    self.assertFalse(self.out.exists())
                self.assertEqual(list(self.out.parent.iterdir()), [self.out] if existing else [])

    def test_bad_sitemap_cleans_preparation_file_in_new_directory(self):
        self.out = self.out.parent / "new" / "nested" / "state.json"
        self.routes["/sitemap.xml"] = (503, "temporarily unavailable")
        self.assertEqual(self.crawl(), 1)
        self.assertEqual(self.hits, ["/sitemap.xml"])
        self.assertTrue(self.out.parent.is_dir())
        self.assertEqual(list(self.out.parent.iterdir()), [])

    def test_retry_only_transient_failures_and_keep_candidate_order(self):
        paths = ["/logo/a/", "/logo/b/", "/logo/down/", "/logo/gone/"]
        self.routes["/sitemap.xml"] = (200, "".join(f"<loc>https://logotyp.us{p}</loc>" for p in paths))
        for path in paths[:2]:
            self.routes[path] = (200, '<a href="https://www.example.test?ref=logotyp.us">')
        self.routes[paths[2]] = (503, "")
        self.assertEqual(self.crawl(), 1)
        saved = json.loads(self.out.read_text())
        self.assertEqual(saved["done"], [paths[0], paths[1], paths[3]])
        self.assertEqual(saved["failed"], [paths[2]])
        self.assertEqual([item["slug"] for item in saved["cands"]["example.test"]], ["a", "b"])
        self.assertEqual(self.hits.count(paths[2]), 3)
        # Previous crawler versions also put failed pages in done.
        saved["done"].append(paths[2])
        self.out.write_text(json.dumps(saved))
        self.routes[paths[2]] = (200, '<a href="https://other.test:443?ref=logotyp.us">')
        self.assertEqual(self.crawl(), 0)
        self.assertEqual(self.hits, ["/sitemap.xml", paths[2]])
        saved = json.loads(self.out.read_text())
        self.assertEqual(saved["failed"], [])
        self.assertCountEqual(saved["done"], paths)
        self.assertEqual(set(saved["rows"]), {"example.test", "other.test"})
        self.assertEqual(self.crawl(), 0)
        self.assertEqual(self.hits, ["/sitemap.xml"])

    def test_bad_sitemap_leaves_existing_checkpoint_intact(self):
        original = b'{"rows":{}, "done":[], "failed":[]}'
        self.out.write_bytes(original)
        for status in (200, 503):
            with self.subTest(status=status):
                self.routes["/sitemap.xml"] = (status, "temporarily unavailable")
                self.assertEqual(self.crawl(), 1)
                self.assertEqual(self.out.read_bytes(), original)

    def test_failed_publish_keeps_previous_checkpoint(self):
        self.out.write_text("previous")
        with patch.object(Path, "replace", side_effect=OSError), self.assertRaises(OSError):
            crawler.checkpoint(self.out, {"rows": {}})
        self.assertEqual(self.out.read_text(), "previous")
        self.assertEqual(list(self.out.parent.iterdir()), [self.out])

    def test_checkpoint_contains_only_fully_recorded_pages_and_legacy_rows(self):
        self.out.write_text(json.dumps({"rows": {"legacy.test": {"slug": "legacy"}}, "done": [], "failed": []}))
        pages = [f"/logo/brand{i:03}/" for i in range(251)]
        self.routes["/sitemap.xml"] = (200, "".join(f"<loc>https://logotyp.us{p}</loc>" for p in pages))

        def fetch(session, path):
            slug = path.split("/")[2]
            return {"slug": slug, "domain": slug + ".test", "brand": slug, "svg": ""}

        snapshots = []
        publish = crawler.checkpoint

        def record(out, state):
            publish(out, state)
            snapshots.append(json.loads(out.read_text()))

        with patch.object(crawler, "fetch_page", fetch), patch.object(crawler, "checkpoint", record):
            self.assertEqual(self.crawl(), 0)
        self.assertEqual([len(s["done"]) for s in snapshots], [250, 251])
        for state in snapshots:
            self.assertEqual(len(state["rows"]), len(state["done"]) + 1)
            self.assertEqual(set(state["cands"]), set(state["rows"]))


if __name__ == "__main__":
    unittest.main()
