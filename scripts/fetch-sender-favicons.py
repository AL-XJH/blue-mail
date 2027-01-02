#!/usr/bin/env python3
"""Fetch a square site icon for sender domains that no SVG library covers.

Every domain in the input list gets its own icon, so the mapping is accurate by
construction: the icon belongs to the domain that sent the mail.

Sources, first hit wins:
  1. favicons.page /color/<domain>  -> vector SVG, edge-to-edge square mark.
     Generated placeholders are rejected through the x-icon-fallback header.
  2. Google s2 (sz=128) -> DuckDuckGo ip3 -> the site's own /favicon.ico
     Raster fallback; the largest image wins.

Raster images smaller than --min-px are rejected (they turn to mud in a 28px
avatar) and icons shared by many unrelated domains are treated as hosting
default icons and dropped.

Output:
  <assets>/fav-<dashed-domain>.svg|png
  <out-json>  {"<domain>": "fav-<dashed-domain>", ...}

Usage:
  fetch-sender-favicons.py --domains <candidates.json|list> --assets logos \
      --out-json /tmp/favicon-map.json [--existing sender_logo_map.json] \
      [--workers 12] [--min-px 32] [--no-vector]
"""
from __future__ import annotations

import argparse
import concurrent.futures as futures
import hashlib
import io
import json
import re
import tempfile
import urllib3
import uuid
from collections import Counter
from pathlib import Path

import requests
from PIL import Image

urllib3.disable_warnings()
UA = {"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"}
DEFAULT_SHARE_THRESHOLD = 25
FAVICONS_PAGE = "https://favicons.page/color/{domain}"


def raster_sources(domain: str):
    yield f"https://www.google.com/s2/favicons?domain={domain}&sz=128"
    yield f"https://icons.duckduckgo.com/ip3/{domain}.ico"
    yield f"https://{domain}/favicon.ico"


def read_icon_prefix(response, limit: int = 2_000_000) -> bytes:
    chunks = []
    remaining = limit
    for chunk in response.iter_content(chunk_size=64 << 10):
        if chunk:
            chunks.append(chunk[:remaining])
            remaining -= len(chunks[-1])
            if remaining == 0:
                break
    return b"".join(chunks)


def fetch_vector(domain: str, min_bytes: int = 200):
    """Return SVG bytes from favicons.page, or None when it only has a placeholder."""
    try:
        with requests.get(FAVICONS_PAGE.format(domain=domain), headers=UA, timeout=(6, 20), stream=True) as r:
            if r.status_code != 200:
                return None
            if (r.headers.get("x-icon-fallback") or "").lower() == "true":
                return None
            raw = read_icon_prefix(r)
        if len(raw) < min_bytes or b"<svg" not in raw[:600]:
            return None
        return raw
    except Exception:  # noqa: BLE001 - dead domains are expected
        return None


def fetch_raster(domain: str, min_px: int):
    best = None  # (side, png_bytes)
    for url in raster_sources(domain):
        try:
            with requests.get(url, headers=UA, timeout=(6, 12), verify=False, stream=True) as r:
                if r.status_code != 200:
                    continue
                raw = read_icon_prefix(r)
            if len(raw) < 100:
                continue
            im = Image.open(io.BytesIO(raw))
            im.load()
            side = max(im.size)
            if side < min_px:
                continue
            if im.mode != "RGBA":
                im = im.convert("RGBA")
            if best is None or side > best[0]:
                buf = io.BytesIO()
                im.save(buf, format="PNG", optimize=True)
                best = (side, buf.getvalue())
            if side >= 96:
                break
        except Exception:  # noqa: BLE001
            continue
    return best


def fetch_one(domain: str, min_px: int, vector: bool):
    if vector:
        svg = fetch_vector(domain)
        if svg:
            return domain, ("svg", svg)
    best = fetch_raster(domain, min_px)
    if best:
        return domain, ("png", best[1])
    return domain, None


def write_atomic(path: Path, payload: bytes) -> None:
    staged = path.with_name(f".favicon-{uuid.uuid4().hex}.tmp")
    stream = staged.open("xb")
    try:
        with stream as output:
            output.write(payload)
        if path.exists():
            staged.chmod(path.stat().st_mode)
        staged.replace(path)
    finally:
        staged.unlink(missing_ok=True)


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--domains", required=True)
    ap.add_argument("--assets", required=True)
    ap.add_argument("--out-json", required=True)
    ap.add_argument("--existing", help="sender_logo_map.json; fav-* slugs are reused so assets do not duplicate")
    ap.add_argument("--workers", type=int, default=12)
    ap.add_argument("--min-px", type=int, default=32)
    ap.add_argument("--limit", type=int, default=0)
    ap.add_argument("--no-vector", action="store_true", help="skip favicons.page, raster only")
    args = ap.parse_args()

    cand = json.loads(Path(args.domains).read_text(encoding="utf-8"))
    if isinstance(cand, list):
        cand = {d: d for d in cand}
    domains = sorted(cand)
    if args.limit:
        domains = domains[: args.limit]

    existing_slugs: dict[str, str] = {}
    if args.existing:
        payload = json.loads(Path(args.existing).read_text(encoding="utf-8"))
        existing_slugs = {d: s for d, s in (payload.get("domains") or {}).items() if s.startswith("fav-")}

    output = Path(args.out_json)
    try:
        output.parent.mkdir(parents=True, exist_ok=True)
        if output.exists():
            # Check the existing file without truncating its previous mapping.
            with output.open("a", encoding="utf-8"):
                pass
        with tempfile.TemporaryFile(dir=output.parent):
            pass
    except OSError as error:
        ap.error(f"cannot prepare output manifest: {error}")

    # Workers retain image bytes only until their private staged file is written.
    # Completed futures and the batch index keep paths and digests, not images.
    with tempfile.TemporaryDirectory(prefix=".favicon-fetch-", dir=output.parent) as staging:
        def fetch_staged(domain):
            domain, best = fetch_one(domain, args.min_px, not args.no_vector)
            if not best:
                return domain, None
            kind, payload = best
            path = Path(staging) / uuid.uuid4().hex
            path.write_bytes(payload)
            return domain, (kind, path, hashlib.sha256(payload).hexdigest())

        results = {}
        done = 0
        with futures.ThreadPoolExecutor(max_workers=args.workers) as pool:
            for domain, best in pool.map(fetch_staged, domains):
                done += 1
                if best:
                    results[domain] = best
                if done % 250 == 0:
                    print(f"  {done}/{len(domains)} fetched, {len(results)} usable", flush=True)

        # drop hosting placeholders: one icon shared by many unrelated domains
        counts = Counter(digest for _, _, digest in results.values())
        dropped = [d for d, (_, _, digest) in results.items() if counts[digest] > DEFAULT_SHARE_THRESHOLD]
        for d in dropped:
            results.pop(d, None)

        assets = Path(args.assets)
        assets.mkdir(parents=True, exist_ok=True)
        mapping = {}
        used = set(existing_slugs.values())
        written = Counter()
        for domain in sorted(results):
            kind, path, _ = results[domain]
            slug = existing_slugs.get(domain)
            if not slug:
                base = "fav-" + re.sub(r"[^a-z0-9]+", "-", domain.lower()).strip("-")
                slug = base
                n = 2
                while slug in used or any((assets / f"{slug}.{ext}").exists() for ext in ("svg", "png", "ico")):
                    slug = f"{base}-{n}"
                    n += 1
            used.add(slug)
            write_atomic(assets / f"{slug}.{kind}", path.read_bytes())
            for other in ("svg", "png", "ico"):
                if other != kind:
                    (assets / f"{slug}.{other}").unlink(missing_ok=True)
            mapping[domain] = slug
            written[kind] += 1

    write_atomic(output, json.dumps(mapping, ensure_ascii=False, indent=0).encode("utf-8"))
    print(json.dumps({
        "candidates": len(domains),
        "usable": len(results),
        "written_svg": written["svg"],
        "written_png": written["png"],
        "dropped_shared_icon": len(dropped),
    }, indent=1))
    if dropped:
        Path(args.out_json + ".shared-dropped.json").write_text(json.dumps(sorted(dropped), indent=0))


if __name__ == "__main__":
    main()
