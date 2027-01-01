"""Exercise favicon output preparation with local files and simulated fetches."""
from contextlib import redirect_stderr, redirect_stdout
import importlib.util
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch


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

    def asset_contents(self):
        return {path.name: path.read_bytes() for path in self.assets.iterdir()}

    def invoke(self):
        def fetch(domain, min_px, vector):
            if self.on_fetch:
                self.on_fetch()
            return domain, ("svg", SVG)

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


if __name__ == "__main__":
    unittest.main()
