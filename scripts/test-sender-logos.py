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
from unittest import mock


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

    def merge(self, brands, *flags):
        (self.root / "logos.json").write_text(json.dumps(brands))
        subprocess.run([sys.executable, "-B", MERGE, "--base-map", "base.json", "--gb", ".",
                        "--assets", "assets", "--out", "map.json", *flags, "--apply"],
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

    def test_build_map_keeps_previous_index_on_output_failure(self):
        (self.assets / "Tiny.svg").touch()
        index = self.root / "index.csv"
        index.write_text("name,name_en,slug\nTiny,,tiny\n")
        sources = self.root / "sources.txt"
        sources.write_text("### Tiny (tiny)\n- 官方来源链接: https://tiny.example/\n")
        out = self.root / "map.json"
        args = [str(BUILD), "--index", str(index), "--llms", str(sources),
                "--assets", str(self.assets), "--out", str(out)]
        build = runpy.run_path(str(BUILD))["main"]
        write_text = Path.write_text

        def interrupted_write(path, text, *args, **kwargs):
            write_text(path, text[:12], *args, **kwargs)
            raise OSError("simulated output failure")

        def interrupted_replace(*args, **kwargs):
            raise OSError("simulated output failure")

        for operation, failure in (("write_text", interrupted_write), ("replace", interrupted_replace)):
            for exists in (True, False):
                with self.subTest(operation=operation, exists=exists):
                    previous = b'{"domains":{"previous.example":"old"},"names":{}}'
                    out.unlink(missing_ok=True)
                    if exists:
                        out.write_bytes(previous)
                    files = set(self.root.iterdir())
                    with mock.patch.object(sys, "argv", args), mock.patch.object(Path, operation, failure):
                        with self.assertRaisesRegex(OSError, "simulated output failure"):
                            build()
                    if exists:
                        self.assertEqual(out.read_bytes(), previous)
                    else:
                        self.assertFalse(out.exists())
                    self.assertEqual(set(self.root.iterdir()), files)

    def test_build_map_publishes_complete_index_for_new_readers(self):
        (self.assets / "Tiny.svg").touch()
        index = self.root / "index.csv"
        index.write_text("name,name_en,slug\nTiny,,tiny\n")
        sources = self.root / "sources.txt"
        sources.write_text("### Tiny (tiny)\n- 官方来源链接: https://tiny.example/\n")
        out = self.root / "map.json"
        out.write_text('{"previous":true}')
        with out.open() as reader:
            subprocess.run([sys.executable, "-B", BUILD, "--index", str(index), "--llms", str(sources),
                            "--assets", str(self.assets), "--out", str(out)], check=True,
                           stdout=subprocess.PIPE, timeout=10)
            self.assertEqual(reader.read(), '{"previous":true}')
        result = json.loads(out.read_text())
        self.assertEqual(result["domains"], {"tiny.example": "Tiny"})
        self.assertEqual(result["names"], {"tiny": "Tiny"})
        self.assertEqual(list(self.root.glob(".logo-*.tmp")), [])

    def test_manual_slug_precedence_and_boundaries(self):
        targets = runpy.run_path(str(MERGE))["manual_asset_targets"]
        plan = {name: Path(name) for name in (
            "first-trip-com", "trip-com-alt", "prefix-brand", "brand", "new-co-icon", "old-org-alt",
        )}
        self.assertEqual(targets(plan, {"trip-com", "brand", "new-co", "org", "rip-com"}), {
            "trip-com": "first-trip-com", "brand": "brand", "new-co": "new-co-icon",
        })

    def test_manual_prefixed_exact_brand_precedes_partial_name_matches(self):
        targets = runpy.run_path(str(MERGE))["manual_asset_targets"]
        for prefix in ["gb", "vlz", "lg", "sv", "ts", "tsvg", "svgl", "si"]:
            for reverse in [False, True]:
                with self.subTest(prefix=prefix, reverse=reverse):
                    names = [prefix + "-parcel-box", prefix + "-box"]
                    if reverse:
                        names.reverse()
                    plan = {name: Path(name) for name in names}
                    self.assertEqual(targets(plan, {"box"}), {"box": prefix + "-box"})
                    plan["box"] = Path("box")
                    self.assertEqual(targets(plan, {"box"}), {"box": "box"})

    def test_manual_domain_keeps_exact_prefixed_brand_in_both_source_orders(self):
        for name in ["parcel-box", "box"]:
            (self.logos / (name + ".svg")).write_text('<svg viewBox="0 0 32 32"/>')
        brands = [
            {"name": "Parcel Box", "shortname": "parcel-box", "url": "https://parcel-box.test"},
            {"name": "Box", "shortname": "box", "url": "https://box.com"},
        ]
        for reverse in [False, True]:
            with self.subTest(reverse=reverse):
                result = self.merge(list(reversed(brands)) if reverse else brands)
                self.assertEqual(result["domains"]["box.com"], "gb-box")
                self.assertEqual(result["domains"]["parcel-box.test"], "gb-parcel-box")
                self.assertTrue((self.assets / "gb-box.svg").is_file())

    def test_manual_domain_prefers_thesvg_exact_brand_to_other_source_suffix(self):
        partial = b'<svg viewBox="0 0 32 32" id="parcel"/>'
        exact = b'<svg viewBox="0 0 32 32" id="box"/>'
        (self.logos / "parcel-box.svg").write_bytes(partial)
        remote, requests = self.serve_svg_sources({"/icons/box/default.svg": exact})
        (self.root / "icons.json").write_text(json.dumps([
            {"slug": "box", "title": "Box", "url": "https://box.com"},
        ]))
        brands = [{"name": "Parcel Box", "shortname": "parcel-box", "url": "https://parcel-box.test"}]
        for cached in (False, True):
            with self.subTest(cached=cached):
                requests.clear()
                flags = ["--thesvg-json", "icons.json", "--thesvg-remote", remote]
                if cached:
                    flags.append("--reuse-downloaded")
                result = self.merge(brands, *flags)
                self.assertEqual(result["domains"]["box.com"], "ts-box")
                self.assertEqual(result["domains"]["parcel-box.test"], "gb-parcel-box")
                self.assertEqual(result["names"]["box"], "ts-box")
                self.assertEqual((self.assets / "ts-box.svg").read_bytes(), exact)
                self.assertEqual((self.assets / "gb-parcel-box.svg").read_bytes(), partial)
                self.assertEqual(requests, [] if cached else ["/icons/box/default.svg"])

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

    def test_aspect_ratio_is_independent_of_orientation(self):
        ratio = runpy.run_path(str(MERGE))["svg_ratio"]
        path = self.logos / "shape.svg"
        for width, height, expected in ((20, 200, 10), (200, 20, 10),
                                        (32, 56, 1.75), (56, 32, 1.75), (32, 32, 1)):
            for attributes in (f'viewBox="0 0 {width} {height}"',
                               f'width="{width}px" height="{height}px"'):
                with self.subTest(attributes=attributes):
                    path.write_text(f"<svg {attributes}/>")
                    self.assertEqual(ratio(path), expected)

    def test_merge_vlz_filters_tall_marks_before_upgrading_favicon(self):
        base = {"domains": {"tmall.hk": "original"}}
        expected_domains = dict(base["domains"])
        expected_files = set()
        for shape, width, height in (("tall", 20, 200), ("wide", 200, 20),
                                     ("boundary-tall", 32, 56), ("boundary-wide", 56, 32)):
            brand = self.root / "vlz" / shape
            brand.mkdir(parents=True)
            (brand / "index.md").write_text(
                f"---\ntitle: Shape {shape}\nwebsite: https://{shape}.test/\n---\n"
            )
            (brand / f"{shape}-icon.svg").write_text(f'<svg viewBox="0 0 {width} {height}"/>')
            base["domains"][f"{shape}.test"] = f"fav-{shape}"
            (self.assets / f"fav-{shape}.png").write_bytes(b"previous favicon")
            slug = f"vlz-{shape}" if shape.startswith("boundary-") else f"fav-{shape}"
            expected_domains[f"{shape}.test"] = slug
            expected_files.add(f"{slug}.svg" if slug.startswith("vlz-") else f"{slug}.png")
        (self.root / "base.json").write_text(json.dumps(base))
        flags = ("--vlz", "vlz", "--upgrade-favicons", "--report", "report.json")
        for repeat in (False, True):
            with self.subTest(repeat=repeat):
                result = self.merge([], *flags)
                self.assertEqual(result["domains"], expected_domains)
                self.assertEqual(result["names"], {"shape boundary tall": "vlz-boundary-tall",
                                                    "shape boundary wide": "vlz-boundary-wide"})
                self.assertEqual({p.name for p in self.assets.iterdir()}, expected_files)
                for shape in ("tall", "wide"):
                    self.assertEqual((self.assets / f"fav-{shape}.png").read_bytes(), b"previous favicon")
                report = json.loads((self.root / "report.json").read_text())
                self.assertEqual(report["sources"]["vlz"]["square"], 2)
                self.assertEqual(report["sources"]["vlz"]["skipped_wide"], 2)
                self.assertEqual(report["added"]["upgraded_from_favicon"], 2)

    def test_merge_vlz_uses_next_suitable_variant(self):
        variants = {
            "tile": {"icon": (20, 200), "tile": (32, 32), "official": (40, 40)},
            "official": {"icon": (200, 20), "tile": (20, 200), "official": (32, 32)},
            "icon": {"icon": (32, 56), "tile": (32, 32), "official": (40, 40)},
        }
        for chosen, shapes in variants.items():
            brand = self.root / "vlz" / chosen
            brand.mkdir(parents=True)
            (brand / "index.md").write_text(
                f"---\ntitle: Variant {chosen}\nwebsite: https://{chosen}.test/\n---\n"
            )
            for suffix, (width, height) in shapes.items():
                (brand / f"{chosen}-{suffix}.svg").write_text(
                    f'<svg viewBox="0 0 {width} {height}" id="{suffix}"/>'
                )
        result = self.merge([], "--vlz", "vlz", "--report", "report.json")
        self.assertEqual(result["domains"], {"tmall.hk": "original", **{
            f"{chosen}.test": f"vlz-{chosen}" for chosen in variants
        }})
        self.assertEqual(result["names"], {f"variant {chosen}": f"vlz-{chosen}" for chosen in variants})
        self.assertEqual({p.name for p in self.assets.iterdir()}, {f"vlz-{chosen}.svg" for chosen in variants})
        for chosen in variants:
            expected = (self.root / "vlz" / chosen / f"{chosen}-{chosen}.svg").read_bytes()
            self.assertEqual((self.assets / f"vlz-{chosen}.svg").read_bytes(), expected)
        stats = json.loads((self.root / "report.json").read_text())["sources"]["vlz"]
        self.assertEqual((stats["square"], stats["skipped_wide"]), (3, 0))

    def test_merge_all_other_vector_sources_filter_tall_marks(self):
        svg = b'<svg viewBox="0 0 20 200"/>'
        remote, requests = self.serve_svg_sources({
            "/logotyp.svg": svg, "/icons/portrait/default.svg": svg, "/portrait.svg": svg,
        })
        (self.logos / "portrait.svg").write_bytes(svg)
        (self.root / "logos.json").write_text(json.dumps([
            {"name": "GB Portrait", "shortname": "portrait", "url": "https://gbportrait.test"},
        ]))
        library = self.root / "svglogo"
        (library / "src/data").mkdir(parents=True)
        (library / "static").mkdir()
        (library / "static/portrait.svg").write_bytes(svg)
        (library / "src/data/svgs.ts").write_text(
            'export const svgs = [\n  {\n    title: "SVGLogo Portrait",\n'
            '    url: "https://svglogoportrait.test",\n    route: "/portrait.svg",\n  },\n]\n'
        )
        (self.root / "logotyp.json").write_text(json.dumps({"rows": {
            "logotypportrait.test": {"slug": "portrait", "brand": "LogotypPortrait",
                                     "svg": remote + "/logotyp.svg"},
        }}))
        thesvg = [{"slug": "portrait", "title": "TheSVG Portrait", "url": "https://thesvgportrait.test"}]
        svgl = [{"route": "/portrait.svg", "title": "SVGL Portrait", "url": "https://svglportrait.test"}]
        domains = {"tmall.hk": "original", **{f"{source}portrait.test": f"fav-{source}portrait"
                   for source in ("gb", "svglogo", "logotyp", "thesvg", "svgl")}}
        (self.root / "base.json").write_text(json.dumps({"domains": domains}))
        for slug in domains.values():
            if slug.startswith("fav-"):
                (self.assets / f"{slug}.png").write_bytes(b"previous favicon")
        original = {p.name: p.read_bytes() for p in self.assets.iterdir()}
        for mode in ("dry run", "download", "reuse"):
            with self.subTest(mode=mode):
                requests.clear()
                if mode == "reuse":
                    for prefix in ("lg", "ts", "svgl"):
                        (self.assets / f"{prefix}-portrait.svg").write_bytes(svg)
                flags = ["--gb", ".", "--svglogo", "svglogo", "--logotyp-json", "logotyp.json",
                         "--upgrade-favicons"]
                if mode != "dry run":
                    flags.append("--apply")
                if mode == "reuse":
                    flags.append("--reuse-downloaded")
                result, sources = self.merge_remote_sources(remote, thesvg, svgl, *flags)
                if mode == "dry run":
                    self.assertIsNone(result)
                else:
                    self.assertEqual(result, {"version": 2, "domains": domains, "names": {}})
                self.assertEqual({p.name: p.read_bytes() for p in self.assets.iterdir()}, original)
                for source in ("gb", "svglogo", "logotyp", "thesvg", "svgl"):
                    self.assertEqual(sources[source]["skipped_wide"], 1, source)
                report = json.loads((self.root / "report.json").read_text())
                self.assertEqual(report["added"]["upgraded_from_favicon"], 0)
                self.assertCountEqual(requests, [] if mode == "reuse" else [
                    "/logotyp.svg", "/icons/portrait/default.svg", "/portrait.svg",
                ])

    def favicon_conflict_sources(self):
        brand = self.root / "vlz" / "alpha"
        brand.mkdir(parents=True)
        (brand / "index.md").write_text(
            "---\ntitle: Alpha\nwebsite: https://shared.test/\n---\n"
        )
        (brand / "alpha-icon.svg").write_text('<svg viewBox="0 0 32 32"/>')
        (self.logos / "beta.svg").write_text('<svg viewBox="0 0 32 32"/>')
        (self.root / "favicons.json").write_text(
            json.dumps({"shared.test": "fav-shared", "fallback.test": "fav-fallback"})
        )
        for slug in ("fav-shared", "fav-fallback"):
            (self.assets / f"{slug}.svg").write_text(f'<svg id="{slug}"/>')
        return [{"name": "Beta", "shortname": "beta", "url": "https://shared.test/"}]

    def test_merge_ambiguous_vectors_preserves_favicon_fallback(self):
        brands = self.favicon_conflict_sources()
        flags = ("--vlz", "vlz", "--favicons-json", "favicons.json", "--report", "report.json")
        expected_domains = {"tmall.hk": "original", "shared.test": "fav-shared",
                            "fallback.test": "fav-fallback"}
        expected_files = {"vlz-alpha.svg", "gb-beta.svg", "fav-shared.svg", "fav-fallback.svg"}
        for mode in ("initial", "repeat", "reuse output as base", "upgrade output as base"):
            with self.subTest(mode=mode):
                if mode.endswith("as base"):
                    (self.root / "base.json").write_bytes((self.root / "map.json").read_bytes())
                extra_flags = ["--upgrade-favicons"] if mode == "upgrade output as base" else []
                result = self.merge(brands, *flags, *extra_flags)
                self.assertEqual(result["domains"], expected_domains)
                self.assertEqual(result["names"], {"alpha": "vlz-alpha", "beta": "gb-beta"})
                self.assertEqual({p.name for p in self.assets.iterdir()}, expected_files)
                self.assertEqual((self.assets / "fav-shared.svg").read_text(), '<svg id="fav-shared"/>')
                self.assertEqual((self.assets / "fav-fallback.svg").read_text(), '<svg id="fav-fallback"/>')
                report = json.loads((self.root / "report.json").read_text())
                self.assertEqual(report["added"]["upgraded_from_favicon"], 0)

    def test_merge_ambiguous_vectors_dry_run_plans_favicon_without_changes(self):
        brands = self.favicon_conflict_sources()
        (self.root / "logos.json").write_text(json.dumps(brands))
        original_assets = {p.name: p.read_bytes() for p in self.assets.iterdir()}
        subprocess.run([sys.executable, "-B", MERGE, "--base-map", "base.json", "--gb", ".",
                        "--vlz", "vlz", "--favicons-json", "favicons.json", "--assets", "assets",
                        "--out", "map.json", "--report", "report.json"],
                       cwd=self.root, check=True, stdout=subprocess.PIPE, timeout=10)
        report = json.loads((self.root / "report.json").read_text())
        self.assertEqual(report["added_all"], {"shared.test": "fav-shared",
                                               "fallback.test": "fav-fallback"})
        self.assertEqual({p.name: p.read_bytes() for p in self.assets.iterdir()}, original_assets)
        self.assertFalse((self.root / "map.json").exists())

    def test_merge_favicon_fallback_preserves_vector_and_base_precedence(self):
        (self.root / "favicons.json").write_text(json.dumps({
            "vector.test": "fav-vector", "existing.test": "fav-existing-new",
            "upgrade.test": "fav-upgrade-new", "tmall.hk": "fav-tmall",
        }))
        (self.root / "base.json").write_text(json.dumps({"domains": {
            "tmall.hk": "original", "existing.test": "fav-existing-old",
            "upgrade.test": "fav-upgrade-old",
        }}))
        (self.logos / "brand.svg").write_text('<svg viewBox="0 0 32 32"/>')
        brands = [{"name": "Brand", "shortname": "brand", "url": f"https://{dom}/"}
                  for dom in ("vector.test", "upgrade.test")]
        flags = ("--favicons-json", "favicons.json", "--report", "report.json")
        for upgrade in (False, True):
            with self.subTest(upgrade=upgrade):
                for slug in ("fav-vector", "fav-existing-new", "fav-upgrade-new", "fav-tmall",
                             "fav-existing-old", "fav-upgrade-old"):
                    (self.assets / f"{slug}.svg").write_text('<svg/>')
                extra_flags = ["--upgrade-favicons"] if upgrade else []
                result = self.merge(brands, *flags, *extra_flags)
                self.assertEqual(result["domains"], {
                    "tmall.hk": "original", "existing.test": "fav-existing-old",
                    "upgrade.test": "gb-brand" if upgrade else "fav-upgrade-old",
                    "vector.test": "gb-brand",
                })
                expected_files = {"fav-existing-old.svg", "gb-brand.svg"}
                if not upgrade:
                    expected_files.add("fav-upgrade-old.svg")
                self.assertEqual({p.name for p in self.assets.iterdir()}, expected_files)
                report = json.loads((self.root / "report.json").read_text())
                self.assertEqual(report["added"]["upgraded_from_favicon"], int(upgrade))

    def test_merge_favicon_fallback_requires_installed_image(self):
        favicons = {}
        for ext in ("svg", "png", "ico", "PNG"):
            slug = f"fav-present-{ext}"
            favicons[f"present-{ext.lower() if ext != 'PNG' else 'upper'}.test"] = slug
            (self.assets / f"{slug}.{ext}").write_bytes(b"installed image")
        favicons.update({"missing.test": "fav-missing", "text.test": "fav-text",
                         "directory.test": "fav-directory"})
        (self.assets / "fav-text.txt").write_text("not an image")
        (self.assets / "fav-directory.svg").mkdir()
        (self.root / "favicons.json").write_text(json.dumps(favicons))
        result = self.merge([], "--favicons-json", "favicons.json")
        self.assertEqual(result["domains"], {"tmall.hk": "original", **{
            dom: slug for dom, slug in favicons.items() if dom.startswith("present-")
        }})
        for dom, slug in result["domains"].items():
            if dom != "tmall.hk":
                self.assertEqual(next(self.assets.glob(f"{slug}.*")).read_bytes(), b"installed image")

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

    def serve_svg_sources(self, replies):
        requests = []

        class Provider(BaseHTTPRequestHandler):
            def do_GET(self):
                requests.append(self.path)
                data = replies.get(self.path)
                if data is None:
                    self.send_error(404)
                    return
                self.send_response(200)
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
        return f"http://127.0.0.1:{server.server_port}", requests

    def merge_remote_sources(self, remote, thesvg, svgl, *flags):
        (self.root / "icons.json").write_text(json.dumps(thesvg))
        (self.root / "svgs.ts").write_text("[\n" + "".join(
            "  {\n" + "".join(f"    {key}: {json.dumps(value)},\n" for key, value in row.items())
            + "  },\n" for row in svgl
        ) + "]\n")
        subprocess.run([sys.executable, "-B", MERGE, "--base-map", "base.json",
                        "--assets", "assets", "--thesvg-json", "icons.json",
                        "--thesvg-remote", remote, "--svgl-ts", "svgs.ts",
                        "--svgl-remote", remote, "--out", "map.json",
                        "--report", "report.json", *flags],
                       cwd=self.root, check=True, stdout=subprocess.PIPE, timeout=10,
                       env=dict(os.environ, no_proxy="127.0.0.1"))
        output = self.root / "map.json"
        payload = json.loads(output.read_text()) if output.exists() else None
        return payload, json.loads((self.root / "report.json").read_text())["sources"]

    def test_merge_shared_download_preserves_all_domains_and_names(self):
        svg = b'<svg viewBox="0 0 32 32"/>'
        remote, requests = self.serve_svg_sources({
            "/icons/shared/default.svg": svg, "/marks/shared.svg": svg,
        })
        thesvg = [
            {"slug": "shared", "title": "Shared Alias", "url": "https://one.test"},
            {"slug": "shared", "title": "Shared Two", "url": "https://two.test"},
            {"slug": "shared", "title": "Shared One", "url": "https://one.test"},
            {"slug": "shared", "title": "Base Label", "url": "https://tmall.hk"},
        ]
        svgl = [
            {"route": "/marks/shared.svg", "title": "Shared Remote Alias", "url": "https://three.test"},
            {"route": "marks/shared.svg", "title": "Shared Four", "url": "https://four.test"},
            {"route": "/marks/shared.svg", "title": "Shared Three", "url": "https://three.test"},
            {"route": "/marks/shared.svg", "title": "Base Label", "url": "https://tmall.hk"},
        ]
        expected = {
            "version": 2,
            "domains": {"tmall.hk": "original", "one.test": "ts-shared", "two.test": "ts-shared",
                        "three.test": "svgl-shared", "four.test": "svgl-shared"},
            "names": {"shared one": "ts-shared", "shared two": "ts-shared",
                      "shared three": "svgl-shared", "shared four": "svgl-shared",
                      "shared alias": "ts-shared", "shared remote alias": "svgl-shared"},
        }
        for reverse, reuse in ((False, False), (True, True), (True, False)):
            with self.subTest(reverse=reverse, reuse=reuse):
                requests.clear()
                flags = ["--apply", *(["--reuse-downloaded"] if reuse else [])]
                result, stats = self.merge_remote_sources(remote, thesvg[::-1] if reverse else thesvg,
                                                         svgl[::-1] if reverse else svgl, *flags)
                self.assertEqual(result, expected)
                self.assertCountEqual(requests, [] if reuse else [
                    "/icons/shared/default.svg", "/marks/shared.svg",
                ])
                for source in ("thesvg", "svgl"):
                    self.assertEqual(stats[source]["usable"], 1)
                    self.assertEqual(stats[source]["cached"], int(reuse))
                    self.assertEqual(stats[source]["covered_by_base"], 1)
                self.assertEqual({p.name for p in self.assets.iterdir()}, {"ts-shared.svg", "svgl-shared.svg"})
                for path in self.assets.iterdir():
                    self.assertEqual(path.read_bytes(), svg)

    def test_merge_same_filename_in_distinct_paths_keeps_each_asset(self):
        replies = {path: f'<svg viewBox="0 0 32 32" id="{i}"/>'.encode()
                   for i, path in enumerate(("/one/mark.svg", "/two/mark.svg", "/mark.svg", "/unique.svg"))}
        remote, requests = self.serve_svg_sources(replies)
        svgl = [
            {"route": path, "title": f"Path Brand {i}", "url": f"https://brand{i}.test"}
            for i, path in enumerate(replies)
        ]
        svgl.append({"route": "one/mark.svg", "title": "Path Alias", "url": "https://alias.test"})
        legacy = self.assets / "svgl-mark.svg"
        legacy.write_bytes(b'<svg viewBox="0 0 32 32" id="previous"/>')
        result, _ = self.merge_remote_sources(remote, [], svgl, "--reuse-downloaded")
        self.assertIsNone(result)
        self.assertEqual(list(self.assets.iterdir()), [legacy])
        self.assertEqual(legacy.read_bytes(), b'<svg viewBox="0 0 32 32" id="previous"/>')
        self.assertCountEqual(requests, replies)
        original = None
        for reverse, reuse in ((False, True), (True, True), (True, False)):
            with self.subTest(reverse=reverse, reuse=reuse):
                requests.clear()
                flags = ["--apply", *(["--reuse-downloaded"] if reuse else [])]
                result, stats = self.merge_remote_sources(remote, [], svgl[::-1] if reverse else svgl, *flags)
                if original is None:
                    original = result
                self.assertEqual(result, original)
                self.assertEqual(result["domains"]["tmall.hk"], "original")
                slugs = []
                for i, (path, data) in enumerate(replies.items()):
                    slug = result["domains"][f"brand{i}.test"]
                    slugs.append(slug)
                    self.assertEqual(result["names"][f"path brand {i}"], slug)
                    self.assertEqual((self.assets / f"{slug}.svg").read_bytes(), data)
                self.assertEqual(len(set(slugs)), len(replies))
                self.assertEqual(result["domains"]["alias.test"], slugs[0])
                self.assertEqual(result["names"]["path alias"], slugs[0])
                self.assertEqual(slugs[-1], "svgl-unique")
                self.assertFalse(legacy.exists())
                self.assertEqual({p.stem for p in self.assets.iterdir()}, set(slugs))
                self.assertCountEqual(requests, [] if reverse and reuse else replies)
                self.assertEqual(stats["svgl"]["usable"], len(replies))
                self.assertEqual(stats["svgl"]["cached"], len(replies) if reverse and reuse else 0)

    def test_merge_same_filename_preserves_asset_for_existing_base_domain(self):
        previous = b'<svg viewBox="0 0 32 32" id="previous"/>'
        current = b'<svg viewBox="0 0 32 32" id="current"/>'
        remote, requests = self.serve_svg_sources({
            "/previous/mark.svg": previous, "/current/mark.svg": current,
        })
        base = {"domains": {"previous.test": "svgl-mark"}, "names": {"previous brand": "svgl-mark"}}
        (self.root / "base.json").write_text(json.dumps(base))
        (self.assets / "svgl-mark.svg").write_bytes(previous)
        entries = [
            {"route": "/previous/mark.svg", "title": "Previous Brand", "url": "https://previous.test"},
            {"route": "/current/mark.svg", "title": "Current Brand", "url": "https://current.test"},
        ]
        original = None
        for reverse in (False, True):
            with self.subTest(reverse=reverse):
                requests.clear()
                result, stats = self.merge_remote_sources(remote, [], entries[::-1] if reverse else entries,
                                                         "--apply", "--reuse-downloaded")
                if original is None:
                    original = result
                self.assertEqual(result, original)
                self.assertEqual(result["domains"]["previous.test"], "svgl-mark")
                self.assertEqual(result["names"]["previous brand"], "svgl-mark")
                self.assertEqual((self.assets / "svgl-mark.svg").read_bytes(), previous)
                slug = result["domains"]["current.test"]
                self.assertNotEqual(slug, "svgl-mark")
                self.assertEqual(result["names"]["current brand"], slug)
                self.assertEqual((self.assets / f"{slug}.svg").read_bytes(), current)
                self.assertCountEqual(requests, [] if reverse else ["/current/mark.svg"])
                self.assertEqual(stats["svgl"]["covered_by_base"], 1)
                self.assertEqual(stats["svgl"]["cached"], int(reverse))

    def test_logotyp_missing_assets_do_not_block_usable_brand_candidates(self):
        svg = b'<svg viewBox="0 0 32 32"><path d="M0 0h1v1z"/></svg>'
        remote, requests = self.serve_svg_sources({
            "/one.svg": svg, "/two.svg": svg, "/three.svg": svg, "/four.svg": svg,
        })
        candidates = {
            "sampleone.test": [
                {"slug": "sampleone-empty", "brand": "SampleOne", "svg": ""},
                {"slug": "sampleone-icon", "brand": "SampleOne", "svg": remote + "/one.svg"},
            ],
            "sampletwo.test": [
                {"slug": "sampletwo-empty", "brand": "SampleTwo"},
                {"slug": "sampletwo-icon", "brand": "SampleTwo", "svg": remote + "/two.svg"},
            ],
            "samplethree.test": [
                {"slug": "samplethree-empty", "brand": "SampleThree", "svg": None},
                {"slug": "samplethree-icon", "brand": "SampleThree", "svg": remote + "/three.svg"},
            ],
            "samplefour.test": [
                {"slug": "air-arabia", "brand": "SampleFour", "svg": remote + "/excluded.svg"},
                {"slug": "samplefour-icon", "brand": "SampleFourTools", "svg": remote + "/four.svg"},
            ],
            "samplefive.test": [
                {"slug": "samplefive-empty", "brand": "SampleFive", "svg": ""},
                {"slug": "other", "brand": "Unrelated", "svg": remote + "/unrelated.svg"},
            ],
            "sampleempty.test": [{"slug": "sampleempty", "brand": "SampleEmpty", "svg": ""}],
        }
        for reverse in [False, True]:
            with self.subTest(reverse=reverse):
                requests.clear()
                rows = {dom: list(reversed(values)) if reverse else values
                        for dom, values in candidates.items()}
                (self.root / "logotyp.json").write_text(json.dumps({"cands": rows}))
                result = self.merge([], "--logotyp-json", "logotyp.json", "--report", "report.json")
                for name in ["one", "two", "three", "four"]:
                    slug = "lg-sample" + name + "-icon"
                    self.assertEqual(result["domains"].get("sample" + name + ".test"), slug)
                    self.assertEqual((self.assets / (slug + ".svg")).read_bytes(), svg)
                for domain in ["samplefive.test", "sampleempty.test"]:
                    self.assertNotIn(domain, result["domains"])
                self.assertCountEqual(requests, ["/one.svg", "/two.svg", "/three.svg", "/four.svg"])
                stats = json.loads((self.root / "report.json").read_text())["sources"]["logotyp"]
                self.assertEqual(stats["picked"], 4)
                self.assertEqual(stats["downloaded"], 4)
                self.assertEqual(stats["unrelated_brand"], 2)
                self.assertEqual(stats["failed"], 0)

    def test_logotyp_ties_keep_the_same_asset_after_candidate_order_changes(self):
        first = b'<svg viewBox="0 0 32 32" id="first"/>'
        second = b'<svg viewBox="0 0 32 32" id="second"/>'
        remote, requests = self.serve_svg_sources({"/first.svg": first, "/second.svg": second})
        for exact_second in [False, True]:
            candidates = [
                {"slug": "sample-a", "brand": "SampleTools" if exact_second else "Sample",
                 "svg": remote + "/first.svg"},
                {"slug": "sample-b", "brand": "Sample", "svg": remote + "/second.svg"},
            ]
            expected_slug = "lg-sample-b" if exact_second else "lg-sample-a"
            expected_bytes = second if exact_second else first
            expected_path = "/second.svg" if exact_second else "/first.svg"
            for reverse in [False, True]:
                with self.subTest(exact_second=exact_second, reverse=reverse):
                    requests.clear()
                    rows = list(reversed(candidates)) if reverse else candidates
                    (self.root / "logotyp.json").write_text(json.dumps({"cands": {"sample.test": rows}}))
                    result = self.merge([], "--logotyp-json", "logotyp.json")
                    self.assertEqual(result["domains"].get("sample.test"), expected_slug)
                    self.assertEqual((self.assets / (expected_slug + ".svg")).read_bytes(), expected_bytes)
                    self.assertEqual(requests, [expected_path])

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
