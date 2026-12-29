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
from collections import Counter
from pathlib import Path

import requests
from PIL import Image

UA = {"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"}
DEFAULT_SHARE_THRESHOLD = 25
FAVICONS_PAGE = "https://favicons.page/color/{domain}"
MAX_ICON_BYTES = 2_000_000
MAX_ICON_SIDE = 2048  # Bound pixel allocations across concurrent favicon decoders.


def raster_sources(domain: str):
    yield f"https://www.google.com/s2/favicons?domain={domain}&sz=128"
    yield f"https://icons.duckduckgo.com/ip3/{domain}.ico"
    yield f"https://{domain}/favicon.ico"


def download_icon(url: str, timeout: int) -> bytes | None:
    with requests.get(url, headers=UA, timeout=(6, timeout), stream=True) as response:
        if response.status_code != 200 or response.headers.get("x-icon-fallback", "").lower() == "true":
            return None
        # Count decoded bytes, including chunked and gzip responses. Slicing
        # response.content buffers the full download and can publish a prefix.
        data = bytearray()
        for chunk in response.iter_content(64 * 1024):
            if len(data) + len(chunk) > MAX_ICON_BYTES:
                return None
            data.extend(chunk)
        return bytes(data)


def fetch_vector(domain: str, min_bytes: int = 200):
    """Return SVG bytes from favicons.page, or None when it only has a placeholder."""
    try:
        raw = download_icon(FAVICONS_PAGE.format(domain=domain), 20)
        if not raw or len(raw) < min_bytes or b"<svg" not in raw[:600]:
            return None
        return raw
    except requests.RequestException:
        return None


def fetch_raster(domain: str, min_px: int):
    best = None  # (side, png_bytes)
    for url in raster_sources(domain):
        try:
            raw = download_icon(url, 12)
            if not raw or len(raw) < 100:
                continue
            with Image.open(io.BytesIO(raw)) as im:
                side = min(im.size)
                if side < min_px or max(im.size) > MAX_ICON_SIDE or (best and side <= best[0]):
                    continue
                buf = io.BytesIO()
                im.convert("RGBA").save(buf, format="PNG", optimize=True)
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

    results = {}
    done = 0
    with futures.ThreadPoolExecutor(max_workers=args.workers) as pool:
        for domain, best in pool.map(lambda d: fetch_one(d, args.min_px, not args.no_vector), domains):
            done += 1
            if best:
                results[domain] = best
            if done % 250 == 0:
                print(f"  {done}/{len(domains)} fetched, {len(results)} usable", flush=True)

    # drop hosting placeholders: one icon shared by many unrelated domains
    digests = {d: hashlib.sha256(payload).hexdigest() for d, (_, payload) in results.items()}
    counts = Counter(digests.values())
    dropped = [d for d, h in digests.items() if counts[h] > DEFAULT_SHARE_THRESHOLD]
    for d in dropped:
        results.pop(d, None)

    assets = Path(args.assets)
    assets.mkdir(parents=True, exist_ok=True)
    mapping = {}
    used = set()
    written = Counter()
    for domain in sorted(results):
        kind, payload = results[domain]
        slug = existing_slugs.get(domain)
        if not slug:
            base = "fav-" + re.sub(r"[^a-z0-9]+", "-", domain.lower()).strip("-")
            slug = base
            n = 2
            while slug in used or (assets / f"{slug}.svg").exists() or (assets / f"{slug}.png").exists():
                slug = f"{base}-{n}"
                n += 1
        used.add(slug)
        (assets / f"{slug}.{kind}").write_bytes(payload)
        for other in ("svg", "png", "ico"):
            if other != kind:
                (assets / f"{slug}.{other}").unlink(missing_ok=True)
        mapping[domain] = slug
        written[kind] += 1

    Path(args.out_json).write_text(json.dumps(mapping, ensure_ascii=False, indent=0), encoding="utf-8")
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
