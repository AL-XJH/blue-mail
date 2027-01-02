"""Exercise favicon publication with local files and simulated fetches."""
from contextlib import contextmanager, redirect_stderr, redirect_stdout
import errno
import importlib.util
import io
import json
from pathlib import Path
import sys
import tempfile
import tracemalloc
import unittest
from unittest.mock import Mock, patch


SCRIPT = Path(__file__).resolve().with_name("fetch-sender-favicons.py")
spec = importlib.util.spec_from_file_location("favicon_fetcher", SCRIPT)
fetcher = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fetcher)

SVG = b'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"/>'


class FaviconOutputTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.domains = self.root / "domains.json"
        self.domains.write_text(json.dumps(["example.test"]), encoding="utf-8")
        self.assets = self.root / "assets"
        self.assets.mkdir()
        (self.assets / "fav-example-test.png").write_bytes(b"previous icon")
        self.before_assets = self.asset_contents()
        self.existing = self.root / "existing.json"
        self.existing.write_text(
            json.dumps({"domains": {"example.test": "fav-example-test"}}),
            encoding="utf-8",
        )
        self.output = self.root / "map.json"
        self.stdout = io.StringIO()
        self.stderr = io.StringIO()
        self.on_fetch = None
        self.fetched_icon = ("svg", SVG)
        self.fetched_icons = {}

    def asset_contents(self):
        return {path.name: path.read_bytes() for path in self.assets.iterdir()}

    def invoke(self):
        def fetch(domain, min_px, vector):
            if self.on_fetch:
                self.on_fetch()
            return domain, self.fetched_icons.get(domain, self.fetched_icon)

        args = [
            str(SCRIPT), "--domains", str(self.domains),
            "--assets", str(self.assets), "--out-json", str(self.output),
            "--existing", str(self.existing), "--workers", "1",
        ]
        with patch.object(sys, "argv", args), \
                patch.object(fetcher, "fetch_one", side_effect=fetch) as mocked, \
                redirect_stdout(self.stdout), redirect_stderr(self.stderr):
            self.fetch = mocked
            try:
                fetcher.main()
            except (OSError, SystemExit) as error:
                return error
        return None

    def assert_aborted_before_fetch(self, error):
        self.assertEqual(self.fetch.call_count, 0)
        self.assertEqual(self.asset_contents(), self.before_assets)
        self.assertIsInstance(error, SystemExit)
        self.assertEqual(error.code, 2)
        self.assertIn("cannot prepare output manifest", self.stderr.getvalue())

    def test_new_domain_does_not_take_existing_slug_before_owner_is_written(self):
        self.domains.write_text(json.dumps(["a-b.test", "a.b.test"]))
        self.existing.write_text(json.dumps({"domains": {"a.b.test": "fav-a-b-test"}}))
        self.fetched_icons = {"a-b.test": ("png", b"new domain bytes"), "a.b.test": ("svg", SVG)}
        self.assertIsNone(self.invoke())
        self.assertEqual(json.loads(self.output.read_text()),
                         {"a-b.test": "fav-a-b-test-2", "a.b.test": "fav-a-b-test"})
        self.assertEqual((self.assets / "fav-a-b-test-2.png").read_bytes(), b"new domain bytes")
        self.assertEqual((self.assets / "fav-a-b-test.svg").read_bytes(), SVG)

    def test_existing_slug_is_reserved_even_when_its_owner_is_not_fetched(self):
        self.domains.write_text(json.dumps(["a-b.test"]))
        self.existing.write_text(json.dumps({"domains": {"a.b.test": "fav-a-b-test"}}))
        self.assertIsNone(self.invoke())
        self.assertEqual(json.loads(self.output.read_text()), {"a-b.test": "fav-a-b-test-2"})

    def test_new_slug_does_not_replace_existing_ico(self):
        self.domains.write_text(json.dumps(["fresh.test"]))
        old = self.assets / "fav-fresh-test.ico"
        old.write_bytes(b"existing ICO bytes")
        self.assertIsNone(self.invoke())
        self.assertEqual(json.loads(self.output.read_text()), {"fresh.test": "fav-fresh-test-2"})
        self.assertEqual(old.read_bytes(), b"existing ICO bytes")
        self.assertEqual((self.assets / "fav-fresh-test-2.svg").read_bytes(), SVG)

    def test_new_domains_with_same_base_name_get_distinct_slugs(self):
        self.domains.write_text(json.dumps(["a-b.test", "a.b.test"]))
        self.existing.write_text('{"domains":{}}')
        self.fetched_icons = {"a-b.test": ("png", b"new domain bytes"), "a.b.test": ("svg", SVG)}
        self.assertIsNone(self.invoke())
        self.assertEqual(json.loads(self.output.read_text()),
                         {"a-b.test": "fav-a-b-test", "a.b.test": "fav-a-b-test-2"})
        self.assertEqual((self.assets / "fav-a-b-test.png").read_bytes(), b"new domain bytes")
        self.assertEqual((self.assets / "fav-a-b-test-2.svg").read_bytes(), SVG)

    def test_missing_manifest_directories_are_created_before_fetch(self):
        self.output = self.root / "new" / "nested" / "map.json"
        ready_at_fetch = []
        self.on_fetch = lambda: ready_at_fetch.append(self.output.parent.is_dir())
        error = self.invoke()
        self.assertIsNone(error, repr(error))
        self.assertEqual(self.fetch.call_count, 1)
        self.assertEqual(ready_at_fetch, [True])
        self.assertEqual(json.loads(self.output.read_text()),
                         {"example.test": "fav-example-test"})
        self.assertEqual(self.asset_contents(), {"fav-example-test.svg": SVG})
        self.assertEqual([path.name for path in self.output.parent.iterdir()], ["map.json"])
        summary = json.loads(self.stdout.getvalue())
        self.assertEqual(summary["written_svg"], 1)

    def test_empty_input_can_save_to_new_manifest_directory(self):
        self.domains.write_text("[]", encoding="utf-8")
        self.output = self.root / "new" / "nested" / "map.json"
        error = self.invoke()
        self.assertIsNone(error, repr(error))
        self.fetch.assert_not_called()
        self.assertEqual(json.loads(self.output.read_text()), {})
        self.assertEqual(self.asset_contents(), self.before_assets)

    def test_parent_file_aborts_before_fetch_or_asset_changes(self):
        blocked = self.root / "blocked"
        blocked.write_bytes(b"keep parent file")
        self.output = blocked / "map.json"
        self.assert_aborted_before_fetch(self.invoke())
        self.assertEqual(blocked.read_bytes(), b"keep parent file")

    def test_directory_destination_aborts_before_fetch_or_asset_changes(self):
        self.output.mkdir()
        marker = self.output / "keep.txt"
        marker.write_bytes(b"keep directory")
        self.assert_aborted_before_fetch(self.invoke())
        self.assertEqual(marker.read_bytes(), b"keep directory")

    def test_unwritable_manifest_preserves_previous_map_and_assets(self):
        previous = '{"previous.test": "previous-icon"}'
        self.output.write_text(previous, encoding="utf-8")
        original_open = Path.open

        def fail_output_write(path, mode="r", *args, **kwargs):
            if path == self.output and any(flag in mode for flag in "wa+"):
                raise OSError("injected manifest write failure")
            return original_open(path, mode, *args, **kwargs)

        with patch.object(Path, "open", fail_output_write):
            self.assert_aborted_before_fetch(self.invoke())
        self.assertEqual(self.output.read_text(), previous)

    def test_existing_manifest_is_preserved_until_fetch_completes(self):
        previous = '{"previous.test": "previous-icon"}'
        self.output.write_text(previous, encoding="utf-8")
        self.on_fetch = lambda: self.assertEqual(self.output.read_text(), previous)
        error = self.invoke()
        self.assertIsNone(error, repr(error))
        self.assertEqual(json.loads(self.output.read_text()),
                         {"example.test": "fav-example-test"})
        self.assertEqual(self.asset_contents(), {"fav-example-test.svg": SVG})

    def test_successful_icons_do_not_accumulate_in_memory(self):
        domains = [f"brand{i:03}.test" for i in range(96)]
        self.domains.write_text(json.dumps(domains))
        serial = iter(range(len(domains)))

        def generate_icon():
            number = next(serial)
            self.fetched_icon = ("svg", SVG + bytes([number]) * (128 << 10))

        self.on_fetch = generate_icon
        tracemalloc.start()
        try:
            error = self.invoke()
            _, peak = tracemalloc.get_traced_memory()
        finally:
            tracemalloc.stop()
        self.assertIsNone(error, repr(error))
        self.assertLess(peak, 4 << 20, f"retained icon payloads peaked at {peak} bytes")
        mapping = json.loads(self.output.read_text())
        self.assertEqual(len(mapping), len(domains))
        for number, domain in enumerate(domains):
            self.assertEqual((self.assets / f"{mapping[domain]}.svg").read_bytes(),
                             SVG + bytes([number]) * (128 << 10))
        self.assertFalse(list(self.root.glob(".favicon-fetch-*")))

    def test_shared_icons_are_dropped_before_publication(self):
        domains = [f"shared{i:02}.test" for i in range(26)] + ["unique.test"]
        self.domains.write_text(json.dumps(domains))
        self.fetched_icons = {"unique.test": ("png", b"unique icon")}
        self.assertIsNone(self.invoke())
        self.assertEqual(json.loads(self.output.read_text()), {"unique.test": "fav-unique-test"})
        self.assertEqual((self.assets / "fav-unique-test.png").read_bytes(), b"unique icon")
        self.assertEqual(json.loads(Path(str(self.output) + ".shared-dropped.json").read_text()), domains[:-1])
        self.assertFalse(any(self.assets.glob("fav-shared*")))
        self.assertFalse(list(self.root.glob(".favicon-fetch-*")))

    def test_failed_staging_preserves_published_assets_and_cleans_files(self):
        previous = '{"previous.test": "previous-icon"}'
        self.output.write_text(previous)
        original = Path.write_bytes

        def fail_staged_payload(path, data):
            if path.parent.name.startswith(".favicon-fetch-"):
                original(path, data[:8])
                raise OSError(errno.ENOSPC, "injected staging write failure")
            return original(path, data)

        with patch.object(Path, "write_bytes", fail_staged_payload):
            error = self.invoke()
        self.assertIsInstance(error, OSError)
        self.assertEqual(error.errno, errno.ENOSPC)
        self.assertEqual(self.output.read_text(), previous)
        self.assertEqual(self.asset_contents(), self.before_assets)
        self.assertFalse(list(self.root.glob(".favicon-fetch-*")))

    def test_unwritable_manifest_directory_aborts_before_fetch(self):
        previous = '{"previous.test": "previous-icon"}'
        self.output.write_text(previous, encoding="utf-8")
        with patch.object(fetcher.tempfile, "TemporaryFile",
                          side_effect=OSError(errno.ENOSPC, "injected staging failure")):
            self.assert_aborted_before_fetch(self.invoke())
        self.assertEqual(self.output.read_text(), previous)

    def test_failed_manifest_io_preserves_previous_or_missing_map(self):
        previous = '{"previous.test": "previous-icon"}'
        for existing in [False, True]:
            for phase in ["open", "write", "close"]:
                with self.subTest(existing=existing, phase=phase):
                    self.output.unlink(missing_ok=True)
                    if existing:
                        self.output.write_text(previous, encoding="utf-8")
                    before = set(self.root.iterdir())
                    with self.fail_file_io(self.root, phase):
                        error = self.invoke()
                    self.assertIsInstance(error, OSError)
                    self.assertEqual(error.errno, errno.ENOSPC)
                    self.assertEqual(self.fetch.call_count, 1)
                    self.assertEqual(set(self.root.iterdir()), before)
                    if existing:
                        self.assertEqual(self.output.read_text(), previous)
                    else:
                        self.assertFalse(self.output.exists())

    def test_failed_manifest_replacement_preserves_previous_or_missing_map(self):
        previous = '{"previous.test": "previous-icon"}'
        original_replace = Path.replace

        def replace(path, target):
            if target == self.output:
                self.assertEqual(path.parent, self.output.parent)
                self.assertEqual(json.loads(path.read_text()),
                                 {"example.test": "fav-example-test"})
                raise OSError(errno.EIO, "injected manifest rename failure")
            return original_replace(path, target)

        for existing in [False, True]:
            with self.subTest(existing=existing):
                self.output.unlink(missing_ok=True)
                if existing:
                    self.output.write_text(previous, encoding="utf-8")
                before = set(self.root.iterdir())
                with patch.object(Path, "replace", replace):
                    error = self.invoke()
                self.assertIsInstance(error, OSError)
                self.assertEqual(error.errno, errno.EIO)
                self.assertEqual(set(self.root.iterdir()), before)
                if existing:
                    self.assertEqual(self.output.read_text(), previous)
                else:
                    self.assertFalse(self.output.exists())

    def test_refresh_keeps_open_readers_on_previous_manifest(self):
        previous = '{"previous.test": "previous-icon"}'
        self.output.write_text(previous, encoding="utf-8")
        self.output.chmod(0o640)
        with self.output.open(encoding="utf-8") as reader:
            error = self.invoke()
            self.assertIsNone(error, repr(error))
            self.assertEqual(reader.read(), previous)
        self.assertEqual(json.loads(self.output.read_text()),
                         {"example.test": "fav-example-test"})
        self.assertEqual(self.output.stat().st_mode & 0o777, 0o640)

    @contextmanager
    def fail_file_io(self, directory, phase):
        original_open = Path.open

        @contextmanager
        def open_file(path, mode="r", *args, **kwargs):
            fail = path.parent == directory and any(flag in mode for flag in "wx")
            if fail and phase == "open":
                raise OSError(errno.ENOSPC, "injected file open failure")
            with original_open(path, mode, *args, **kwargs) as stream:
                if not fail:
                    yield stream
                    return
                writer = Mock(wraps=stream)

                def partial_write(payload):
                    stream.write(payload[:3])
                    stream.flush()
                    raise OSError(errno.ENOSPC, "injected partial file write")

                if phase == "write":
                    writer.write.side_effect = partial_write
                yield writer
            if phase == "close":
                raise OSError(errno.ENOSPC, "injected file close failure")

        with patch.object(Path, "open", open_file):
            yield

    def test_failed_asset_io_preserves_existing_files(self):
        previous_map = '{"example.test": "fav-example-test"}'
        self.output.write_text(previous_map, encoding="utf-8")
        for kind, payload in [("png", b"updated PNG bytes"), ("svg", SVG)]:
            for phase in ["write", "close"]:
                with self.subTest(kind=kind, phase=phase):
                    (self.assets / f"fav-example-test.{kind}").write_bytes(b"previous icon")
                    before = self.asset_contents()
                    self.fetched_icon = (kind, payload)
                    with self.fail_file_io(self.assets, phase):
                        error = self.invoke()
                    self.assertIsInstance(error, OSError)
                    self.assertEqual(error.errno, errno.ENOSPC)
                    self.assertEqual(self.asset_contents(), before)
                    self.assertEqual(self.output.read_text(), previous_map)

    def test_failed_new_asset_write_leaves_no_partial_file(self):
        self.domains.write_text(json.dumps(["new.test"]), encoding="utf-8")
        with self.fail_file_io(self.assets, "write"):
            error = self.invoke()
        self.assertIsInstance(error, OSError)
        self.assertEqual(error.errno, errno.ENOSPC)
        self.assertEqual(self.asset_contents(), self.before_assets)
        self.assertFalse(self.output.exists())

    def test_failed_asset_replacement_preserves_existing_files(self):
        previous_map = '{"example.test": "fav-example-test"}'
        self.output.write_text(previous_map, encoding="utf-8")
        self.fetched_icon = ("png", b"updated PNG bytes")
        with patch.object(Path, "replace", side_effect=OSError(errno.EIO, "injected asset rename failure")):
            error = self.invoke()
        self.assertIsInstance(error, OSError)
        self.assertEqual(error.errno, errno.EIO)
        self.assertEqual(self.asset_contents(), self.before_assets)
        self.assertEqual(self.output.read_text(), previous_map)

    def test_refresh_keeps_open_readers_on_previous_icon(self):
        for kind, payload in [("png", b"updated PNG bytes"), ("svg", SVG)]:
            with self.subTest(kind=kind):
                target = self.assets / f"fav-example-test.{kind}"
                target.write_bytes(b"previous icon")
                self.fetched_icon = (kind, payload)
                with target.open("rb") as reader:
                    error = self.invoke()
                    self.assertIsNone(error, repr(error))
                    self.assertEqual(reader.read(), b"previous icon")
                self.assertEqual(self.asset_contents(), {target.name: payload})
                self.assertEqual(json.loads(self.output.read_text()),
                                 {"example.test": "fav-example-test"})


class FaviconReadTest(unittest.TestCase):
    class Response:
        def __init__(self, payload=b"", fail=False):
            self.payload = payload
            self.fail = fail
            self.status_code = 200
            self.headers = {}
            self.closed = False
            self.read = 0

        def __enter__(self):
            return self

        def __exit__(self, *args):
            self.closed = True

        def iter_content(self, chunk_size):
            for offset in range(0, len(self.payload), chunk_size):
                chunk = self.payload[offset:offset + chunk_size]
                self.read += len(chunk)
                yield chunk
                if self.fail:
                    raise OSError("injected response read failure")

        @property
        def content(self):
            raise AssertionError("response was buffered in full")

    def test_vector_reads_only_the_existing_prefix_limit_and_closes(self):
        response = self.Response(SVG + b" " * 3_000_000)
        with patch.object(fetcher.requests, "get", return_value=response) as get:
            self.assertEqual(fetcher.fetch_vector("example.test"), response.payload[:2_000_000])
        self.assertTrue(get.call_args.kwargs["stream"])
        self.assertTrue(response.closed)
        self.assertLessEqual(response.read, 2_000_000 + (64 << 10))

    def test_response_failure_and_skipped_vector_are_closed(self):
        for status, headers, fail in [(503, {}, False), (200, {"x-icon-fallback": "true"}, False), (200, {}, True)]:
            with self.subTest(status=status, headers=headers, fail=fail):
                response = self.Response(b"x" * 100_000, fail=fail)
                response.status_code, response.headers = status, headers
                with patch.object(fetcher.requests, "get", return_value=response):
                    self.assertIsNone(fetcher.fetch_vector("example.test"))
                self.assertTrue(response.closed)

    def test_raster_reads_a_prefix_and_closes_on_success_or_read_failure(self):
        encoded = io.BytesIO()
        fetcher.Image.new("RGBA", (128, 128), (12, 34, 56, 255)).save(encoded, format="PNG")
        for fail in (False, True):
            with self.subTest(fail=fail):
                response = self.Response(encoded.getvalue() + b" " * 3_000_000, fail=fail)
                with patch.object(fetcher, "raster_sources", return_value=["https://example.test/icon"]), \
                        patch.object(fetcher.requests, "get", return_value=response):
                    result = fetcher.fetch_raster("example.test", 32)
                if fail:
                    self.assertIsNone(result)
                else:
                    self.assertEqual(result[0], 128)
                    self.assertEqual(fetcher.Image.open(io.BytesIO(result[1])).size, (128, 128))
                self.assertTrue(response.closed)
                self.assertLessEqual(response.read, 2_000_000 + (64 << 10))


if __name__ == "__main__":
    unittest.main()
