"""Exercise the sender-logo builder and merger without contacting upstream providers."""
from http.server import BaseHTTPRequestHandler, HTTPServer
import io
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import threading
import unittest


MERGE = Path(__file__).resolve().with_name("merge-sender-logo-sources.py")
BUILD = MERGE.with_name("build-sender-logo-map.py")


class SenderLogosTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.assets = self.root / "assets"
        self.assets.mkdir()
        self.logos = self.root / "logos"
        self.logos.mkdir()
        (self.root / "base.json").write_text('{"domains":{"tmall.hk":"original"}}')

    def merge(self, brands):
        (self.root / "logos.json").write_text(json.dumps(brands))
        subprocess.run([sys.executable, "-B", MERGE, "--base-map", "base.json", "--gb", ".",
                        "--assets", "assets", "--out", "map.json", "--apply"],
                       cwd=self.root, check=True, stdout=subprocess.PIPE, timeout=10)
        return json.loads((self.root / "map.json").read_text())

    def test_build_map_resolves_disk_spelling_and_ranks_only_available_candidates(self):
        for name in ("Tiny.svg", "Brand.PNG", "Alternative.ico", "GitHub.svg", "missing.txt"):
            (self.assets / name).touch()
        (self.root / "index.csv").write_text(
            "name,name_en,slug\nOnly,Single,tiny\nAbsent,Unavailable,missing\n"
            "Choice,,choice\nChoice,,alternative\nBrand,,tiny\nBrand,,BRAND\n"
        )
        (self.root / "sources.txt").write_text(
            "### Brand (BRAND)\n- 官方来源链接: https://brand.example/\n"
            "### Other (tiny)\n- 官方来源链接: https://brand.example/\n"
            "### Only (tiny)\n- 官方来源链接: https://only.example/\n"
            "### Absent (missing)\n- 官方来源链接: https://missing.example/\n"
        )
        subprocess.run([sys.executable, "-B", BUILD, "--index", "index.csv", "--llms", "sources.txt",
                        "--assets", "assets", "--out", "map.json"], cwd=self.root, check=True,
                       stdout=subprocess.PIPE, timeout=10)
        result = json.loads((self.root / "map.json").read_text())
        self.assertEqual(result["domains"], {"brand.example": "Brand", "only.example": "Tiny",
                                             "github.com": "GitHub"})
        self.assertEqual(result["names"], {"only": "Tiny", "single": "Tiny", "other": "Tiny",
                                           "choice": "Alternative", "brand": "Brand", "github": "GitHub"})

    def test_manual_slug_precedence_and_boundaries(self):
        targets = runpy.run_path(str(MERGE))["manual_asset_targets"]
        plan = {name: Path(name) for name in (
            "first-trip-com", "trip-com-alt", "prefix-brand", "brand", "new-co-icon", "old-org-alt",
        )}
        self.assertEqual(targets(plan, {"trip-com", "brand", "new-co", "org", "rip-com"}), {
            "trip-com": "first-trip-com", "brand": "brand", "new-co": "new-co-icon",
        })

    def test_download_limit_rejects_oversized_svg_without_truncating_it(self):
        module = runpy.run_path(str(MERGE))
        limit = module["MAX_SVG_BYTES"]
        read_svg = module["read_svg"]
        valid = b'<svg xmlns="http://www.w3.org/2000/svg"/>'
        self.assertEqual(read_svg(io.BytesIO(valid)), valid)
        stream = io.BytesIO(valid + b" " * limit)
        self.assertIsNone(read_svg(stream))
        self.assertEqual(stream.tell(), limit + 1)

    def test_aspect_ratio_uses_root_attributes_and_handles_malformed_numbers(self):
        ratio = runpy.run_path(str(MERGE))["svg_ratio"]
        path = self.logos / "shape.svg"
        for markup, expected in (
            ("<svg viewBox='-1, -2, 1.2e2, 30'/>", 4),
            ('<svg height="30px" fill="red" width="90"/>', 3),
            ('<svg viewBox="0  0\n  120  30" width="1" height="1"/>', 4),
            ('<svg><rect width="80" height="10"/></svg>', None),
            ('<svg viewBox="0 0 -- 32"/>', None),
            ('<svg width="1..2" height="32"/>', None),
            ('<svg viewBox="0 0 10 0"/>', None),
        ):
            with self.subTest(markup=markup):
                path.write_text(markup)
                self.assertEqual(ratio(path), expected)

    def test_merge_manual_domains_preserves_base_and_filters_wide_logos(self):
        (self.logos / "tmall.svg").write_text('<svg viewBox="0 0 64 64"/>')
        (self.logos / "trip-com.svg").write_text('<svg width="32px" height="32"/>')
        (self.logos / "eleme.svg").write_text('<svg viewBox="0 0 200 32"/>')
        (self.assets / "vlz-ctrip.svg").write_text('<svg/>')
        result = self.merge([{"name": key, "shortname": key} for key in ("tmall", "trip-com", "eleme")])
        domains = result["domains"]
        self.assertEqual(domains["tmall.com"], "gb-tmall")
        self.assertEqual(domains["tmall.hk"], "original")
        self.assertEqual(domains["trip.com"], "gb-trip-com")
        self.assertEqual(domains["ctrip.com"], "vlz-ctrip")
        self.assertNotIn("ele.me", domains)
        self.assertEqual({p.name for p in self.assets.iterdir()},
                         {"gb-tmall.svg", "gb-trip-com.svg", "vlz-ctrip.svg"})

    def test_vlz_quoted_websites_match_unquoted_domains(self):
        brand = self.root / "vlz" / "sample-brand"
        brand.mkdir(parents=True)
        svg = '<svg viewBox="0 0 32 32"/>'
        (brand / "sample-brand-icon.svg").write_text(svg)
        websites = (
            "https://www.sample.test/",
            "'https://www.sample.test/'",
            '"https://www.sample.test/"',
            "https://www.sample.test/ # official website",
            "'https://www.sample.test/' # official website",
            '"https://www.sample.test/" # official website',
            r'"https:\/\/www.sample.test/"',
            "'https://www.sample.test/it''s-official'",
        )
        for website in websites:
            with self.subTest(website=website):
                (brand / "index.md").write_text(
                    f"---\ntitle: Sample Brand\nwebsite: {website}\n---\n"
                )
                subprocess.run([sys.executable, "-B", MERGE, "--base-map", "base.json",
                                "--vlz", "vlz", "--assets", "assets", "--out", "map.json", "--apply"],
                               cwd=self.root, check=True, stdout=subprocess.PIPE, timeout=10)
                result = json.loads((self.root / "map.json").read_text())
                self.assertEqual(result["domains"], {"tmall.hk": "original",
                                                     "sample.test": "vlz-sample-brand"})
                self.assertEqual(result["names"], {"sample brand": "vlz-sample-brand"})
                self.assertEqual((self.assets / "vlz-sample-brand.svg").read_text(), svg)

    def test_vlz_incomplete_website_does_not_block_other_brands(self):
        root = self.root / "vlz"
        for slug in ("sample-brand", "incomplete"):
            brand = root / slug
            brand.mkdir(parents=True)
            (brand / f"{slug}-icon.svg").write_text('<svg viewBox="0 0 32 32"/>')
        (root / "sample-brand" / "index.md").write_text(
            "---\ntitle: Sample Brand\nwebsite: https://sample.test/\n---\n"
        )
        for website in ("", "'https://incomplete.test/", '"https://incomplete.test/',
                        r'"https:\q\qincomplete.test/"'):
            with self.subTest(website=website):
                (root / "incomplete" / "index.md").write_text(
                    f"---\ntitle: Incomplete\nwebsite: {website}\nnext: https://other.test/\n---\n"
                )
                subprocess.run([sys.executable, "-B", MERGE, "--base-map", "base.json",
                                "--vlz", "vlz", "--assets", "assets", "--out", "map.json", "--apply"],
                               cwd=self.root, check=True, stdout=subprocess.PIPE, timeout=10)
                result = json.loads((self.root / "map.json").read_text())
                self.assertEqual(result["domains"], {"tmall.hk": "original",
                                                     "sample.test": "vlz-sample-brand"})
                self.assertEqual(result["names"], {"sample brand": "vlz-sample-brand"})
                self.assertFalse((self.assets / "vlz-incomplete.svg").exists())

    def test_public_suffixes_and_invalid_hosts_cannot_claim_sender_domains(self):
        (self.logos / "sample.svg").write_bytes(b"<svg/>")
        hosts = ("co.uk", "edu.cn", "192.0.2.1", ".invalid.test", "mail.bad.test..",
                 "mail..broken.test", "[::ffff:192.0.2.1]", "WEB.School.EDU.CN.", "mail.sample.test")
        result = self.merge([{"name": "Sample", "shortname": "sample", "url": f"https://{host}/"}
                             for host in hosts])
        self.assertEqual(result["domains"], {"tmall.hk": "original", "school.edu.cn": "gb-sample",
                                             "sample.test": "gb-sample"})

    def test_incremental_merge_compares_bytes_even_when_metadata_matches(self):
        src = self.logos / "tmall.svg"
        dst = self.assets / "gb-tmall.svg"
        brands = [{"name": "Example", "shortname": "tmall"}]
        src.write_text('<svg fill="#123456"/>')
        self.merge(brands)
        src.write_text('<svg fill="#654321"/>')
        for path in (src, dst):
            os.utime(path, (100000, 100000))
        self.merge(brands)
        self.assertEqual(dst.read_bytes(), src.read_bytes())
        os.utime(dst, (100000, 100000))
        self.merge(brands)
        self.assertEqual(dst.stat().st_mtime, 100000)

    def test_failed_map_publication_keeps_assets_referenced_by_previous_map(self):
        previous = self.assets / "fav-old.svg"
        previous.write_bytes(b"previous")
        failed = subprocess.run([sys.executable, "-B", MERGE, "--base-map", "base.json",
                                 "--assets", "assets", "--out", "missing/map.json", "--apply"],
                                cwd=self.root, capture_output=True, timeout=10)
        self.assertNotEqual(failed.returncode, 0)
        self.assertEqual(previous.read_bytes(), b"previous")
        self.merge([])
        self.assertFalse(previous.exists())

    @unittest.skipUnless(os.name == "posix", "directory locking requires POSIX")
    def test_competing_merge_cannot_prune_in_flight_assets(self):
        import fcntl

        pending = self.assets / "fav-just-installed.svg"
        pending.write_bytes(b"<svg/>")
        lock = os.open(self.assets, os.O_DIRECTORY | os.O_RDONLY)
        self.addCleanup(os.close, lock)
        fcntl.flock(lock, fcntl.LOCK_EX)
        cmd = [sys.executable, "-B", MERGE, "--base-map", "base.json", "--assets", "assets", "--out", "map.json"]
        with subprocess.Popen([*cmd, "--apply"], cwd=self.root, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
            try:
                with self.assertRaises(subprocess.TimeoutExpired):
                    proc.wait(timeout=0.4)
                self.assertTrue(pending.exists())
                self.assertFalse((self.root / "map.json").exists())
                (self.root / "base.json").write_text('{"domains":{"new.test":"fav-just-installed"}}')
            finally:
                fcntl.flock(lock, fcntl.LOCK_UN)
            _, err = proc.communicate(timeout=10)
            self.assertEqual(proc.returncode, 0, err)
        self.assertTrue(pending.exists())
        self.assertEqual(json.loads((self.root / "map.json").read_text())["domains"]["new.test"], pending.stem)

    def test_replacements_leave_shared_assets_and_open_map_readers_intact(self):
        source = self.logos / "tmall.svg"
        source.write_bytes(b'<svg id="new"/>')
        previous = self.root / "previous.svg"
        previous.write_bytes(b'<svg id="old"/>')
        installed = self.assets / "gb-tmall.svg"
        out = self.root / "map.json"
        for link in (installed.symlink_to, installed.hardlink_to):
            with self.subTest(link=link.__name__):
                installed.unlink(missing_ok=True)
                link(previous)
                out.write_text("{}")
                with out.open() as reader:
                    result = self.merge([{"name": "Tmall", "shortname": "tmall"}])
                    self.assertEqual(reader.read(), "{}")
                self.assertEqual(result["domains"]["tmall.com"], installed.stem)
                self.assertEqual(installed.read_bytes(), source.read_bytes())
                self.assertFalse(installed.is_symlink())
                self.assertEqual(previous.read_bytes(), b'<svg id="old"/>')

    def test_interrupted_copy_discards_partial_output(self):
        publish = runpy.run_path(str(MERGE))["atomic_output"]
        installed = self.assets / "gb-tmall.svg"
        installed.write_bytes(b"previous")
        with self.assertRaises(OSError), publish(installed) as stream:
            stream.write(b"partial")
            raise OSError("copy interrupted")
        self.assertEqual(installed.read_bytes(), b"previous")
        self.assertEqual(list(self.assets.iterdir()), [installed])

    def test_brand_shortnames_cannot_select_files_outside_the_logo_library(self):
        (self.root / "unrelated.svg").write_bytes(b"<svg/>")
        result = self.merge([{"name": "Unrelated", "shortname": "../unrelated", "url": "https://unrelated.test"}])
        self.assertNotIn("unrelated.test", result["domains"])
        self.assertEqual(list(self.assets.iterdir()), [])

    def test_reuse_installed_downloads_and_refresh_misses_only(self):
        requests = []
        replies = {}

        class Provider(BaseHTTPRequestHandler):
            def do_GET(self):
                requests.append(self.path)
                if self.path.endswith("default.svg"):
                    self.send_error(404)
                    return
                code, data = replies.get(self.path, (200, b'<svg viewBox="0 0 32 32"/>'))
                self.send_response(code)
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, *args):
                pass

        server = HTTPServer(("127.0.0.1", 0), Provider)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, args=(0.02,), daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.shutdown)
        url = f"http://127.0.0.1:{server.server_port}"
        (self.root / "logotyp.json").write_text(json.dumps({"rows": {
            "sampleone.test": {"slug": "sampleone", "brand": "SampleOne", "svg": url + "/one.svg"},
            "sampleone.example": {"slug": "sampleone", "brand": "SampleOne", "svg": url + "/one.svg"},
        }}))
        (self.root / "icons.json").write_text(json.dumps([
            {"slug": "sampletwo", "title": "SampleTwo", "url": "https://sampletwo.test"},
        ]))
        (self.root / "svgs.ts").write_text('''[
  {
    title: "SampleThree",
    url: "https://samplethree.test",
    route: "/three.svg",
  },
]''')

        def run(*flags):
            requests.clear()
            subprocess.run([sys.executable, "-B", MERGE, "--base-map", "base.json", "--assets", "assets",
                            "--logotyp-json", "logotyp.json", "--thesvg-json", "icons.json",
                            "--thesvg-remote", url, "--svgl-ts", "svgs.ts", "--svgl-remote", url,
                            "--out", "map.json", "--report", "report.json", *flags],
                           cwd=self.root, check=True, stdout=subprocess.PIPE, timeout=10,
                           env=dict(os.environ, no_proxy="127.0.0.1"))
            return json.loads((self.root / "report.json").read_text())["sources"]

        # A dry run may write the requested report but never seed the next
        # refresh with stale downloads or take ownership of someone else's files.
        self.assertEqual(run()["logotyp"]["downloaded"], 1)
        self.assertEqual(list(self.assets.iterdir()), [])
        self.assertFalse((self.root / "map.json").exists())
        shared = self.assets / ".incoming"
        shared.mkdir()
        stale = shared / "lg-sampleone.svg"
        stale.write_bytes(b'<svg id="stale"/>')
        first = run("--apply")
        self.assertEqual(stale.read_bytes(), b'<svg id="stale"/>')
        self.assertEqual((self.assets / stale.name).read_bytes(), b'<svg viewBox="0 0 32 32"/>')
        self.assertEqual(len(requests), 4)  # includes thesvg's color fallback
        self.assertEqual(first["logotyp"]["downloaded"], 1)
        self.assertEqual(first["logotyp"]["picked"], 2)
        original = (self.root / "map.json").read_bytes()
        for domain in ("sampleone.test", "sampleone.example"):
            self.assertEqual(json.loads(original)["domains"][domain], "lg-sampleone")
        stats = run("--apply", "--reuse-downloaded")
        self.assertEqual(requests, [])
        for source in ("logotyp", "thesvg", "svgl"):
            self.assertEqual(stats[source]["cached"], 1)
        self.assertEqual((self.root / "map.json").read_bytes(), original)
        (self.assets / "lg-sampleone.svg").write_bytes(b"")
        run("--apply", "--reuse-downloaded")
        self.assertEqual(requests, ["/one.svg"])
        wide = self.assets / "svgl-three.svg"
        wide.write_text('<svg viewBox="0 0 100 32"/>')
        self.assertEqual(run("--reuse-downloaded")["svgl"]["skipped_wide"], 1)
        self.assertTrue(wide.is_file(), "dry run must leave installed files in place")
        run("--apply")
        self.assertEqual(len(requests), 4, "normal merges still refresh all sources")
        self.assertEqual((self.root / "map.json").read_bytes(), original)

        # Missing provider responses, HTML error pages with SVG artwork, and
        # interrupted downloads all leave the installed, complete SVG in use.
        replies.update({"/one.svg": (503, b"down"), "/three.svg": (200, b"<svg><path"),
                        "/icons/sampletwo/color.svg": (200, b"<html><svg/></html>")})
        previous = {path: path.read_bytes() for path in self.assets.glob("*.svg")}
        stats = run("--apply")
        self.assertEqual((self.root / "map.json").read_bytes(), original)
        for path, data in previous.items():
            self.assertEqual(path.read_bytes(), data)
        for source in ("logotyp", "thesvg", "svgl"):
            self.assertEqual(stats[source]["cached"], 1)
        # A truncated local file must not qualify for reuse or fallback.
        wide.write_bytes(b"<svg><path")
        replies.clear()
        run("--apply", "--reuse-downloaded")
        self.assertEqual(requests, ["/three.svg"])
        self.assertEqual(wide.read_bytes(), previous[wide])


if __name__ == "__main__":
    unittest.main()
