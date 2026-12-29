"""Exercise favicon downloads with real responses from a loopback server."""
import gzip
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
from pathlib import Path
import runpy
import threading
import unittest
from unittest.mock import patch

from PIL import Image
import requests


FAVICONS = runpy.run_path(str(Path(__file__).with_name("fetch-sender-favicons.py")))
FETCH_VECTOR = FAVICONS["fetch_vector"]
FETCH_RASTER = FAVICONS["fetch_raster"]


class SenderFaviconsTest(unittest.TestCase):
    def setUp(self):
        self.responses = {}
        self.hits = []

        class Provider(BaseHTTPRequestHandler):
            def do_GET(handler):
                self.hits.append(handler.path)
                headers, body = self.responses[handler.path]
                handler.send_response(200)
                for name, value in headers.items():
                    handler.send_header(name, value)
                handler.end_headers()
                try:
                    handler.wfile.write(body)
                except (BrokenPipeError, ConnectionResetError):
                    pass

            def log_message(self, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Provider)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        self.origin = f"http://127.0.0.1:{server.server_port}"

    def fetch_vector(self):
        with patch.dict(FETCH_VECTOR.__globals__, FAVICONS_PAGE=self.origin + "/{domain}"):
            return FETCH_VECTOR("example.test")

    def fetch_raster(self, *paths):
        with patch.dict(FETCH_RASTER.__globals__, raster_sources=lambda _: (self.origin + p for p in paths)):
            return FETCH_RASTER("example.test", 32)

    def test_vector_limit_applies_to_the_decoded_body(self):
        path = "/example.test"
        svg = b'<svg xmlns="http://www.w3.org/2000/svg">' + b" " * 200 + b"</svg>"
        self.responses[path] = ({}, svg)
        self.assertEqual(self.fetch_vector(), svg)
        self.responses[path] = ({"Content-Encoding": "gzip"}, gzip.compress(svg + b" " * 2_000_000))
        self.assertTrue(self.fetch_vector() is None, "oversized compressed SVG was accepted")

    @staticmethod
    def png(width, height):
        stream = io.BytesIO()
        Image.new("RGBA", (width, height), "blue").save(stream, format="PNG")
        return stream.getvalue()

    def test_raster_skips_oversized_body_and_uses_next_provider(self):
        self.responses["/large"] = ({}, self.png(96, 96) + b"x" * 2_000_000)
        self.responses["/valid"] = ({}, self.png(64, 64))
        side, png = self.fetch_raster("/large", "/valid")
        self.assertEqual(self.hits, ["/large", "/valid"])
        self.assertEqual(side, 64)
        self.assertEqual(Image.open(io.BytesIO(png)).size, (64, 64))

    def test_raster_checks_dimensions_before_decoding_pixels(self):
        self.responses["/wide"] = ({}, self.png(3000, 40))
        self.responses["/thin"] = ({}, self.png(96, 4))
        self.responses["/valid"] = ({}, self.png(64, 64))
        self.assertEqual(self.fetch_raster("/wide", "/thin", "/valid")[0], 64)
        self.assertEqual(self.hits, ["/wide", "/thin", "/valid"])

    def test_raster_requires_normal_tls_verification(self):
        self.responses["/valid"] = ({}, self.png(64, 64))
        with patch.object(requests, "get", wraps=requests.get) as get:
            self.assertEqual(self.fetch_raster("/valid")[0], 64)
            self.assertTrue(get.call_args.kwargs.get("verify", True))


if __name__ == "__main__":
    unittest.main()
