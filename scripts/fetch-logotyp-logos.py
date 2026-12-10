#!/usr/bin/env python3
"""Crawl logotyp.us brand pages and collect their official website domain.

logotyp.us is brand-indexed, not domain-indexed, but every /logo/<slug>/ page
states the brand's own website in its JSON-LD and in the "Website" table row:

    "author":{"@type":"Organization","name":"Aon","url":"https://aon.com"}
    <a href="https://aon.com?ref=logotyp.us" target=_blank itemprop=url ...>aon.com</a>

So one crawl yields an authoritative domain -> brand+svg mapping, which is what
our sender-logo map needs. Output is resumable: rerun with the same --out and it
skips pages already recorded.

Usage:
  fetch-logotyp-logos.py --out /root/.hermes/cache/scratch/logotyp.json [--workers 8]
"""
from __future__ import annotations

import argparse
import json
import re
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from urllib.parse import urlparse

import requests

UA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
SITEMAP = "https://logotyp.us/sitemap.xml"
RE_PAGE = re.compile(r"<loc>https://logotyp\.us(/logo/[^<]+)</loc>")
RE_DOMAIN_URL = re.compile(r'href="(https?://[^"?]+)\?ref=logotyp\.us"')
RE_DOMAIN_LD = re.compile(r'\\?"url\\?":\\?"(https?://[^"\\?]+)\\?"')
RE_BRAND = re.compile(r'itemprop=name content="([^"]+?) Logo')
RE_SVG = re.compile(r'https://logotyp\.us/file/([a-z0-9._-]+)\.svg')


def load(out: Path) -> dict:
    if out.exists():
        return json.loads(out.read_text(encoding="utf-8"))
    return {"rows": {}, "cands": {}, "done": [], "failed": []}


def fetch_page(sess: requests.Session, path: str) -> dict | None:
    url = "https://logotyp.us" + path
    for attempt in range(3):
        try:
            r = sess.get(url, timeout=(8, 20), headers={"User-Agent": UA})
            if r.status_code == 404:
                return None
            if r.status_code != 200:
                time.sleep(1 + attempt * 2)
                continue
            body = r.text
            m = RE_DOMAIN_URL.search(body) or RE_DOMAIN_LD.search(body)
            if not m:
                return None
            raw = m.group(1).strip()
            host = urlparse(raw).netloc.lower()
            if host.startswith("www."):
                host = host[4:]
            if not host or "." not in host or "logotyp.us" in host:
                return None
            bm = RE_BRAND.search(body)
            sm = RE_SVG.search(body)
            return {
                "domain": host,
                "brand": bm.group(1) if bm else "",
                "svg": f"https://logotyp.us/file/{sm.group(1)}.svg" if sm else "",
                "slug": path.strip("/").split("/")[-1],
            }
        except Exception:  # noqa: BLE001
            time.sleep(1 + attempt * 2)
    return None


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True)
    ap.add_argument("--workers", type=int, default=8)
    args = ap.parse_args()
    out = Path(args.out)
    state = load(out)
    done = set(state["done"])

    sess0 = requests.Session()
    sm = sess0.get(SITEMAP, timeout=(10, 60), headers={"User-Agent": UA}).text
    pages = sorted(set(RE_PAGE.findall(sm)))
    todo = [p for p in pages if p not in done]
    print(f"sitemap pages={len(pages)} done={len(done)} todo={len(todo)}", flush=True)

    lock = threading.Lock()
    local = threading.local()

    def work(path: str):
        if not hasattr(local, "s"):
            local.s = requests.Session()
        row = fetch_page(local.s, path)
        with lock:
            state["done"].append(path)
            if row is None:
                state["failed"].append(path)
            else:
                state.setdefault("cands", {}).setdefault(row["domain"], []).append(
                    {"slug": row["slug"], "brand": row["brand"], "svg": row["svg"]})
                state["rows"][row["domain"]] = row
        return row

    t0 = time.time()
    n = 0
    with ThreadPoolExecutor(max_workers=args.workers) as pool:
        for _ in pool.map(work, todo):
            n += 1
            if n % 250 == 0:
                rate = n / max(1e-9, time.time() - t0)
                eta = (len(todo) - n) / max(1e-9, rate)
                print(f"  {n}/{len(todo)} rows={len(state['rows'])} {rate:.1f}/s eta {eta/60:.1f}m", flush=True)
                # checkpoint so a crash keeps the progress
                out.write_text(json.dumps(state, ensure_ascii=False), encoding="utf-8")

    out.write_text(json.dumps(state, ensure_ascii=False), encoding="utf-8")
    print(json.dumps({"pages": len(pages), "rows": len(state["rows"]),
                      "failed": len(state["failed"]), "secs": round(time.time() - t0)}))
    return 0


if __name__ == "__main__":
    sys.exit(main())
