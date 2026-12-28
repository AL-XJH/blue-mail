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
            session.trust_env = False
            return get(session, f"http://127.0.0.1:{server.server_port}" + urlsplit(url).path, **kwargs)

        redirect = patch.object(requests.Session, "get", local)
        redirect.start()
        self.addCleanup(redirect.stop)

    def crawl(self):
        self.hits.clear()
        with patch.object(sys, "argv", [str(SCRIPT), "--out", str(self.out)]), \
                patch.object(crawler.time, "sleep"), redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            return crawler.main()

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
