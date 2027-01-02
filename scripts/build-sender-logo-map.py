#!/usr/bin/env python3
"""Build the sender-domain -> local logo slug map.

Inputs:
  --index   logohub index.csv (name, name_en, slug, ...)
  --llms    logohub llms-full.txt (official source URLs)
  --out     JSON map embedded by the Go API

The map is intentionally conservative: a free-mail domain must never resolve
to a brand logo, and only official source URLs are used for domain keys.
"""
from __future__ import annotations

import argparse
import csv
import json
import re
import uuid
from collections import defaultdict
from pathlib import Path
from urllib.parse import urlparse

# Manual fixes for brands whose official URL is missing from the index or whose
# domain collides with a large parent brand in the library.
MANUAL_DOMAINS = {
    "google.com": "Google",
    "github.com": "GitHub",
    "gitlab.com": "GitLab",
    "amazon.com": "Amazon",
    "aws.amazon.com": "AWS",
    "amazonaws.com": "AWS",
    "apple.com": "Apple",
    "cloudflare.com": "Cloudflare",
    "openai.com": "OpenAI",
    "telegram.org": "Telegram",
    "discord.com": "Discord",
    "paypal.com": "PayPal",
    "stripe.com": "Stripe",
    "alibaba.com": "Alibaba",
    "aliyun.com": "aliyun",
    "jd.com": "jd",
    "bilibili.com": "Bilibili",
    "netflix.com": "netflix-icon",
    "spotify.com": "Spotify",
    "adobe.com": "Adobe",
    "figma.com": "Figma",
    "notion.so": "Notion",
    "vercel.com": "Vercel",
    "linear.app": "Linear",
    "microsoftonline.com": "Microsoft",
    "office.com": "microsoft-office",
    "gate.com": "gate-io",
    "gate.io": "gate-io",
    "dmit.io": "dmit",
    "dmit.com": "dmit",
    "adspower.com": "adspower",
    "adspower.net": "adspower",
    "ciallonetworks.com": "ciallo",
    "ciallo.network": "ciallo",
    "ciallo.io": "ciallo",
    "tencent.com": "tencentcloud",
    "cloud.tencent.com": "tencentcloud",
}

MANUAL_NAMES = {
    "gate": "gate-io",
    "gate io": "gate-io",
    "dmit": "dmit",
    "adspower": "adspower",
    "ciallo": "ciallo",
    "ciallo networks": "ciallo",
    "tencent cloud": "tencentcloud",
    "tencentcloud": "tencentcloud",
    "腾讯云": "tencentcloud",
    "github": "GitHub",
    "gitlab": "GitLab",
    "amazon": "Amazon",
    "aws": "AWS",
    "apple": "Apple",
    "cloudflare": "Cloudflare",
    "openai": "OpenAI",
    "telegram": "Telegram",
    "discord": "Discord",
    "paypal": "PayPal",
    "stripe": "Stripe",
    "alibaba": "Alibaba",
    "aliyun": "aliyun",
    "alibaba cloud": "alibaba-cloud",
    "jd": "jd",
    "bilibili": "Bilibili",
    "netflix": "netflix-icon",
    "spotify": "Spotify",
    "adobe": "Adobe",
    "figma": "Figma",
    "notion": "Notion",
    "vercel": "Vercel",
    "linear": "Linear",
    "microsoft online": "Microsoft",
    "office": "microsoft-office",
    "microsoft office": "microsoft-office",
}

# Free mailbox / ESP domains are deliberately absent from the domain map.
SKIP_DOMAINS = {
    "gmail.com", "googlemail.com", "outlook.com", "hotmail.com", "live.com",
    "qq.com", "foxmail.com", "163.com", "126.com", "yeah.net", "sina.com",
    "sohu.com", "aliyun.com", "proton.me", "protonmail.com", "icloud.com",
    "me.com", "yahoo.com", "sendgrid.net", "amazonses.com", "mailchimp.com",
    "mcsv.net", "rsgsv.net", "hubspotemail.net", "salesforce.com",
    "github.io", "gitlab.io", "netlify.app", "vercel.app", "pages.dev",
    "herokuapp.com", "wordpress.com", "blogspot.com", "notion.site",
}

NAME_RE = re.compile(r"(.+?) \(([^)]+)\)\s*$")


def norm(value: str) -> str:
    value = value.casefold().strip()
    value = re.sub(r"[（(].*?[）)]", "", value)
    value = re.sub(r"[^0-9a-z\u4e00-\u9fff]+", " ", value)
    return re.sub(r"\s+", " ", value).strip()


SECOND_LEVEL_SUFFIXES = {
    "co.uk", "org.uk", "ac.uk", "com.cn", "net.cn", "org.cn", "com.hk",
    "com.tw", "com.jp", "co.jp", "com.au", "net.au", "co.nz", "com.br",
    "com.mx", "com.sg", "com.my", "co.in", "co.kr", "com.tr", "com.sa",
    "com.ae", "co.za", "com.ar", "com.co", "com.pe", "com.vn", "co.th",
    # edu/gov second-level suffixes: without these ahu.edu.cn collapses to
    # "edu.cn" and every university would claim the same domain
    "edu.cn", "gov.cn", "ac.cn", "edu.hk", "edu.tw", "edu.mo", "edu.au",
    "edu.sg", "edu.my", "edu.pk", "edu.vn", "ac.th", "ac.jp", "ac.kr",
    "or.jp", "ne.jp", "go.jp", "ac.nz", "edu.nz", "ac.za",
}


def host_suffixes(url: str) -> list[str]:
    try:
        host = (urlparse(url).hostname or "").lower().removesuffix(".")
    except ValueError:
        return []
    labels = host.split(".")
    # Reject empty labels and address literals before taking the suffix. An
    # IPv4 address, for example, would otherwise become a two-number domain.
    if len(labels) < 2 or not all(labels) or ":" in host or labels[-1].isdecimal():
        return []
    # Keep only the registrable domain. Mapping every subdomain makes product
    # pages (support.apple.com -> QuickTime) hijack the parent brand; the Go
    # resolver already walks parent suffixes for real sender subdomains.
    size = 3 if ".".join(labels[-2:]) in SECOND_LEVEL_SUFFIXES else 2
    return [".".join(labels[-size:])] if len(labels) >= size else []


def rank_key(slug: str, root: str | None = None) -> tuple:
    slug_norm = norm(slug).replace(" ", "")
    root_norm = norm(root).replace(" ", "") if root else ""
    exact = 0 if root_norm and slug_norm == root_norm else 1
    return (exact, len(slug), slug.casefold())


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--index", required=True)
    parser.add_argument("--llms", required=True)
    parser.add_argument("--out", required=True)
    parser.add_argument("--assets", required=True)
    args = parser.parse_args()

    asset_dir = Path(args.assets)
    assets = {}
    for entry in asset_dir.iterdir():
        if entry.is_file() and entry.suffix.lower() in {".svg", ".png", ".ico"}:
            assets[entry.stem.casefold()] = entry.stem

    def canonical(slug: str) -> str | None:
        # The index already stores the on-disk spelling for each folded key.
        return assets.get(slug.casefold())

    def preferred(slugs: set[str], root: str) -> str | None:
        if len(slugs) == 1:
            return canonical(next(iter(slugs)))
        for slug in sorted(slugs, key=lambda slug: rank_key(slug, root)):
            if resolved := canonical(slug):
                return resolved
        return None

    names: dict[str, set[str]] = defaultdict(set)
    with open(args.index, newline="", encoding="utf-8-sig") as fh:
        for row in csv.DictReader(fh):
            slug = (row.get("slug") or "").strip()
            if not slug:
                continue
            for field in ("name", "name_en"):
                value = (row.get(field) or "").strip()
                if value:
                    names[norm(value)].add(slug)

    sources: dict[str, set[str]] = defaultdict(set)
    text = Path(args.llms).read_text(encoding="utf-8", errors="replace")
    blocks = re.split(r"(?m)^### ", text)[1:]
    for block in blocks:
        first, _, body = block.partition("\n")
        match = NAME_RE.match(first.strip())
        if not match:
            continue
        name, slug = match.groups()
        slug = slug.strip()
        names[norm(name)].add(slug)
        # Add the common short form and the parenthesized Chinese/English alias.
        for alias in re.split(r"[()（）]", name):
            alias = alias.strip()
            if alias:
                names[norm(alias)].add(slug)
        source = re.search(r"(?m)^- 官方来源链接:\s*(\S+)", body)
        if not source:
            continue
        for domain in host_suffixes(source.group(1)):
            if domain not in SKIP_DOMAINS:
                sources[domain].add(slug)

    domains: dict[str, str] = {}
    for domain, slugs in sources.items():
        if resolved := preferred(slugs, domain.split(".")[0]):
            domains[domain] = resolved
    for domain, slug in MANUAL_DOMAINS.items():
        resolved = canonical(slug)
        if resolved:
            domains[domain] = resolved

    name_map: dict[str, str] = {}
    for name, slugs in names.items():
        if not name:
            continue
        if resolved := preferred(slugs, name):
            name_map[name] = resolved
    for name, slug in MANUAL_NAMES.items():
        resolved = canonical(slug)
        if resolved:
            name_map[norm(name)] = resolved

    payload = {
        "version": 1,
        "domains": dict(sorted(domains.items())),
        "names": dict(sorted(name_map.items())),
    }
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    staged = out.with_name(f".logo-{uuid.uuid4().hex}.tmp")
    try:
        staged.write_text(json.dumps(payload, ensure_ascii=False, separators=(",", ":")), encoding="utf-8")
        staged.replace(out)
    finally:
        staged.unlink(missing_ok=True)
    print(f"assets={len(assets)} domains={len(domains)} names={len(name_map)} bytes={out.stat().st_size}")
    for probe in ("microsoft.com", "google.com", "tencent.com", "gate.com", "dmit.io", "adspower.com", "ciallonetworks.com"):
        print(f"{probe} -> {domains.get(probe)}")


if __name__ == "__main__":
    main()
