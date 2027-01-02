#!/usr/bin/env python3
"""Merge extra logo sources into the embedded sender-domain -> slug map.

The base map comes from logohub (scripts/build-sender-logo-map.py). This script
only ever *adds* entries: every domain that already resolves to a logo in the
base map keeps its value.

Sources
  vlz  VectorLogoZone checkout (src/content/logos/<slug>/index.md + svg assets).
       Square assets only (<slug>-icon.svg, <slug>-tile.svg, <slug>-official.svg);
       an ar21 wordmark at 28px is a smudge, so those brands are skipped and the
       domain falls through to the favicon pass instead.
  gb   gilbarbara/logos checkout (logos.json + logos/<shortname>.svg).
  si   Simple Icons data + curated domain table (monochrome glyph, tinted with
       the brand hex). Simple Icons `source` URLs are style guides, not home
       pages, so their domains are never trusted automatically.
  man  Hand verified big-brand domains (CN + global), matched to an asset that
       exists in one of the three libraries above.
  lg   logotyp.us: crawled brand pages state the brand's own website, so this
       source is domain-keyed like vlz/gb (see fetch-logotyp-logos.py).
  fav  favicon fallback when no vector candidate resolves (low resolution, last resort).

New assets are named with a source prefix (vlz-, gb-, si-, lg-, fav-) so they can
never collide with a logohub slug.

Usage:
  merge-sender-logo-sources.py --base-map apps/api/internal/app/sender_logo_map.json \
      --assets logos --vlz <dir> --gb <dir> --si-json <simple-icons.json> \
      --logotyp-json <logotyp.json> --favicons-json <favicon-map.json> \
      --upgrade-favicons --out apps/api/internal/app/sender_logo_map.json \
      [--apply] [--report FILE]
"""
from __future__ import annotations

import argparse
import filecmp
import json
import math
import os
import re
import runpy
import shutil
import tempfile
import urllib.request
import uuid
import xml.etree.ElementTree as ET
from collections import defaultdict
from contextlib import ExitStack, contextmanager
from http.client import HTTPException
from pathlib import Path

_base = runpy.run_path(str(Path(__file__).resolve().with_name("build-sender-logo-map.py")))
norm = _base["norm"]
host_suffixes = _base["host_suffixes"]

# Personal mailbox / ESP / shared-hosting domains never get a brand logo: the
# Go resolver has its own copy of the personal-mailbox set, absence here is the
# second half of the guard.
EXTRA_SKIP = {
    # more consumer mailbox providers
    "wo.cn", "139.com", "189.cn", "21cn.com", "sina.cn", "chinaren.com", "tom.com",
    "88.com", "yeah.net", "netease.com", "naver.com", "daum.net", "hanmail.net",
    "nate.com", "kakao.com", "daum.com", "zoho.com.cn", "zohomail.cn", "seznam.cz",
    "mail.com", "gmx.com", "gmx.at", "gmx.ch", "rambler.ru", "list.ru", "bk.ru",
    "inbox.ru", "internet.ru", "rediffmail.com", "rediff.com", "hushmail.com",
    "inbox.lv", "mail.bg", "abv.bg", "centrum.sk", "pobox.com", "fastmail.fm",
    "hey.com", "skiff.com", "tutanota.de", "tuta.com", "mailfence.com",
    # ESP / marketing platforms
    "sendinblue.com", "brevo.com", "mailerlite.com", "constantcontact.com",
    "exacttarget.com", "mailgun.org", "mailgun.net", "sparkpostmail.com",
    "postmarkapp.com", "mandrillapp.com", "klclick.com", "klaviyomail.com",
    "customeriomail.com", "intercom-mail.com", "amazonses.com", "pphosted.com",
    "mktomail.com", "eloqua.com", "cmail19.com", "cmail20.com", "createsend.com",
    "e2ma.net", "icptrack.com", "mailchimpapp.net", "list-manage.com",
    "bounces.google.com", "mail-pulse.com", "sfmc-content.com", "exacttarget.co",
    # shared hosting / code / page builders (anyone can be behind these)
    "github.io", "gitlab.io", "netlify.app", "vercel.app", "pages.dev",
    "herokuapp.com", "wordpress.com", "blogspot.com", "notion.site",
    "readthedocs.io", "rtfd.io", "js.org", "workers.dev", "web.app",
    "firebaseapp.com", "appspot.com", "azurewebsites.net", "cloudfront.net",
    "herokudns.com", "glitch.me", "repl.co", "replit.app", "railway.app",
    "fly.dev", "onrender.com", "pythonanywhere.com", "weebly.com", "wixsite.com",
    "squarespace.com", "webflow.io", "gitbook.io", "sourceforge.net",
    "codeberg.org", "gitee.io", "cnblogs.com", "oschina.net", "segmentfault.com",
    "typecho.org", "hexo.io", "gohugo.io", "jekyllrb.com", "ghost.io",
    "surge.sh", "now.sh", "deno.dev", "ngrok.io", "ngrok.app", "localtunnel.me",
    "servd.host", "vercel-dns.com", "amazonaws.com", "cloudapp.net",
    # static/CDN/assets hosts seen in logo library "website" fields
    "googleusercontent.com", "gstatic.com", "ggpht.com", "fbcdn.net",
    "twimg.com", "licdn.com", "akamaihd.net", "cloudinary.com", "imgix.net",
    "unsplash.com", "wikimedia.org", "wikipedia.org", "creativecommons.org",
    # library / directory sites that describe brands rather than being them
    "vectorlogo.zone", "worldvectorlogo.com", "seeklogo.com", "logohub.afengblog.com",
    "brandfetch.com", "clearbit.com", "simpleicons.org", "iconify.design",
    "logos.dev", "brandeps.com", "logotyp.us", "svgporn.com", "flaticon.com",
    "fontawesome.com", "thenounproject.com", "icons8.com", "iconduck.com",
    # generic infrastructure, never a brand identity
    "apache.org", "w3.org", "gnu.org", "gnome.org", "kde.org", "freedesktop.org",
    "linuxfoundation.org", "kernel.org", "creativecommons.net", "opensource.org",
    "osi.org", "ietf.org", "iana.org", "unicode.org", "json.org", "yaml.org",
    "cloudflare.net", "google.com", "goo.gl", "bit.ly", "t.co", "linktr.ee",
    "twitter.com", "x.com", "facebook.com", "instagram.com", "youtube.com",
    "linkedin.com", "reddit.com", "medium.com", "substack.com", "patreon.com",
    "behance.net", "dribbble.com", "producthunt.com", "crunchbase.com",
    "github.com", "gitlab.com", "bitbucket.org", "stackoverflow.com",
    "stackexchange.com", "quora.com", "angel.co", "wellfound.com", "g2.com",
    "capterra.com", "trustpilot.com", "glassdoor.com", "indeed.com",
    "amazon.co.uk", "amazon.de", "amazon.co.jp", "amazonaws.cn",
}

# Hand verified domains for brands the automatic domain extraction misses
# (Chinese consumer brands, regional carriers, airlines, payment networks).
# Value is the target slug inside one of the three libraries; entries whose slug
# has no asset are reported and dropped, never mapped to a 404.
MANUAL_DOMAINS = {
    # --- CN consumer / internet ---
    "tmall.com": "tmall", "tmall.hk": "tmall",
    "pinduoduo.com": "pinduoduo", "yangkeduo.com": "pinduoduo",
    "ctrip.com": "ctrip", "ctripcorp.com": "ctrip", "trip.com": "trip-com",
    "ele.me": "eleme", "eleme.cn": "eleme",
    "unionpay.com": "unionpay", "unionpayintl.com": "unionpay",
    "163.com": "netease",  # free mail, kept out of the map on purpose
    "netease.com": "netease", "neteasegames.com": "neteasegames",
    "sina.com.cn": "sina", "weibo.com": "weibo", "weibo.cn": "weibo",
    "sohu.com.cn": "sohu", "gree.com.cn": "gree",
    "midea.com": "midea", "midea.com.cn": "midea", "haier.com": "haier",
    "realme.com": "realme", "realmemobile.com": "realme",
    "suning.com": "suning", "suning.cn": "suning",
    "vip.com": "vipshop", "vipshop.com": "vipshop",
    "dangdang.com": "dangdang",
    "dianping.com": "dianping", "meituan.com": "meituan", "meituan.net": "meituan",
    "sf-express.com": "sfexpress", "sfexpress.com": "sfexpress", "sf.cn": "sfexpress",
    "cainiao.com": "cainiao", "cainiao.com.cn": "cainiao",
    "zto.com": "zto", "yto.net.cn": "yto", "ytoexp.com": "yto",
    "sto.cn": "sto", "stoexpress.com": "sto", "chinapost.com.cn": "chinapost",
    "deppon.com": "deppon", "jdl.cn": "jd-wuliu",
    "didiglobal.com": "didi", "didi.cn": "didi", "xiaojukeji.com": "didi",
    "12306.cn": "china-railway", "rails.com.cn": "china-railway",
    "airchina.com.cn": "air-china", "csair.com": "china-southern-airlines",
    "ceair.com": "china-eastern-airlines", "hainanairlines.com": "hainan-airlines",
    "springairlines.com": "spring-airlines", "ch.com": "spring-airlines",
    "cosco.com": "cosco", "coscoshipping.com": "cosco",
    "yamato.com": "yamato", "kuronekoyamato.co.jp": "yamato",
    "chinamobile.com": "chinamobile", "10086.cn": "chinamobile",
    "chinaunicom.com": "chinaunicom", "chinaunicom.com.cn": "chinaunicom",
    "chinatelecom.com.cn": "chinatelecom", "chinatelecom.com": "chinatelecom",
    "189.cn": "chinatelecom", "wo.cn": "chinaunicom",
    "icbc.com.cn": "icbc", "ccb.com": "ccb", "abchina.com": "abc",
    "boc.cn": "boc", "bankofchina.com": "boc", "cmbchina.com": "cmb",
    "spdb.com.cn": "spdbank", "psbc.com": "psbc", "cebbank.com": "ceb",
    "citicbank.com": "citicbank", "pingan.com": "pingan", "bankcomm.com": "bocom",
    "cmbchina.com.cn": "cmb", "95559.com.cn": "bocom",
    # --- CN/TW/HK tech & platforms ---
    "jd.com": "jd", "jd.hk": "jd", "jdcloud.com": "jdcloud", "360buy.com": "jd",
    "alibaba.com": "alibaba", "alibabagroup.com": "alibaba",
    "aliyun.com": "aliyun", "alibabacloud.com": "alibabacloud",
    "tmall.net": "tmall", "1688.com": "alibaba-1688",
    "taobao.com": "taobao", "alipay.com": "alipay", "alipay.hk": "alipay",
    "antgroup.com": "ant-group", "tenpay.com": "tenpay",
    "tencent.com": "tencent", "qq.com": "qq", "weixin.qq.com": "wechat",
    "wechat.com": "wechat", "tencentcloud.com": "tencentcloud",
    "tencentcloudapi.com": "tencentcloud", "weiyun.com": "weiyun",
    "douyin.com": "douyin", "tiktok.com": "tiktok", "bytedance.com": "bytedance",
    "toutiao.com": "toutiao", "jinritemai.com": "jinritemai",
    "xiaohongshu.com": "xiaohongshu", "xhscdn.com": "xiaohongshu",
    "bilibili.com": "bilibili", "hdslb.com": "bilibili",
    "zhihu.com": "zhihu", "zhimg.com": "zhihu",
    "kuaishou.com": "kuaishou", "douban.com": "douban",
    "iqiyi.com": "iqiyi", "youku.com": "youku", "mgtv.com": "mgtv",
    "baidu.com": "baidu", "bdstatic.com": "baidu", "baiducloud.com": "baiducloud",
    "xiaomi.com": "xiaomi", "mi.com": "xiaomi", "miui.com": "xiaomi",
    "huawei.com": "huawei", "huaweicloud.com": "huaweicloud",
    "honor.com": "honor", "oppo.com": "oppo", "vivo.com": "vivo",
    "oneplus.com": "oneplus", "realme.com.cn": "realme",
    "lenovo.com": "lenovo", "lenovo.com.cn": "lenovo",
    "zte.com.cn": "zte", "zte.com": "zte",
    "h3c.com": "h3c", "ruijie.com.cn": "ruijie", "tp-link.com": "tplink",
    "tp-link.com.cn": "tplink", "tplink.cn": "tplink",
    "hikvision.com": "hikvision", "dahuasecurity.com": "dahua",
    "dji.com": "dji", "anjuke.com": "anjuke", "ke.com": "ke",
    "lianjia.com": "lianjia", "fang.com": "fang", "ke.com.cn": "ke",
    "51job.com": "51job", "zhaopin.com": "zhaopin", "lagou.com": "lagou",
    "bosszhipin.com": "boss", "liepin.com": "liepin",
    "qunar.com": "qunar", "ly.com": "ly", "tuniu.com": "tuniu",
    "mafengwo.cn": "mafengwo", "fliggy.com": "fliggy", "taobao.net": "taobao",
    "hexun.com": "hexun", "eastmoney.com": "eastmoney", "xueqiu.com": "xueqiu",
    "10jqka.com.cn": "ths", "cninfo.com.cn": "cninfo",
    "docin.com": "docin",
        "iflytek.com": "iflytek", "kuaishou.net": "kuaishou",
    "dingtalk.com": "dingtalk", "dingding.hk": "dingtalk",
    "feishu.cn": "feishu", "larksuite.com": "larksuite", "larkoffice.com": "feishu",
    "wps.cn": "wps", "kdocs.cn": "wps", "kingsoft.com": "kingsoft",
    "yonyou.com": "yonyou", "seeyon.com": "seeyon", "weaver.com.cn": "weaver",
    "cnblogs.net": "cnblogs", "csdn.net": "csdn", "jianshu.com": "jianshu",
    "oschina.cn": "oschina", "gitee.com": "gitee",
    "vipkid.com": "vipkid", "zuoyebang.com": "zuoyebang", "yuanfudao.com": "yuanfudao",
    "17zuoye.com": "17zuoye", "xdf.cn": "xdf", "xdf.com": "xdf",
    "haodf.com": "haodf", "dxy.cn": "dxy", "dxy.com": "dxy",
    "yicai.com": "yicai", "caixin.com": "caixin", "36kr.com": "36kr",
    "huxiu.com": "huxiu", "tmtpost.com": "tmtpost", "jiemian.com": "jiemian",
    "thepaper.cn": "thepaper", "cctv.com": "cctv", "xinhuanet.com": "xinhua",
    "people.com.cn": "peoples-daily", "chinadaily.com.cn": "china-daily",
    # --- global brands commonly seen as senders ---
    "amazon.cn": "amazon", "amazon.com.cn": "amazon", "aws.amazon.com": "aws",
    "booking.com": "booking-com", "agoda.com": "agoda", "expedia.com": "expedia",
    "hotels.com": "hotels-com", "hyatt.com": "hyatt", "marriott.com": "marriott",
    "hilton.com": "hilton", "ihg.com": "ihg", "accor.com": "accor",
    "airbnb.com": "airbnb", "uber.com": "uber", "lyft.com": "lyft",
    "dhl.com": "dhl", "fedex.com": "fedex", "ups.com": "ups", "usps.com": "usps",
    "maersk.com": "maersk",
    "paypal.com": "paypal", "stripe.com": "stripe", "visa.com": "visa",
    "mastercard.com": "mastercard", "amex.com": "americanexpress",
    "shopee.com": "shopee", "lazada.com": "lazada", "aliexpress.com": "aliexpress",
    "shein.com": "shein", "temu.com": "temu", "walmart.com": "walmart",
    "target.com": "target", "bestbuy.com": "bestbuy", "costco.com": "costco",
    "ikea.com": "ikea", "nike.com": "nike", "adidas.com": "adidas",
    "starbucks.com": "starbucks", "mcdonalds.com": "mcdonalds",
    "coca-cola.com": "coca-cola", "pepsi.com": "pepsi", "nestle.com": "nestle",
    "unilever.com": "unilever", "pg.com": "procter-gamble",
    "google.com": "google", "microsoft.com": "microsoft", "apple.com": "apple",
    "meta.com": "meta", "netflix.com": "netflix", "spotify.com": "spotify",
    "steampowered.com": "steam", "epicgames.com": "epic-games",
    "playstation.com": "playstation", "xbox.com": "xbox", "nintendo.com": "nintendo",
    "twitch.tv": "twitch", "discord.com": "discord", "telegram.org": "telegram",
    "openai.com": "openai", "anthropic.com": "anthropic", "nvidia.com": "nvidia",
    "intel.com": "intel", "amd.com": "amd", "qualcomm.com": "qualcomm",
    "cisco.com": "cisco", "dell.com": "dell", "hp.com": "hp", "ibm.com": "ibm",
    "oracle.com": "oracle", "sap.com": "sap", "salesforce.com": "salesforce",
    "adobe.com": "adobe", "vmware.com": "vmware", "atlassian.com": "atlassian",
    "slack.com": "slack", "zoom.us": "zoom", "dropbox.com": "dropbox",
    "box.com": "box", "notion.so": "notion", "figma.com": "figma",
    "canva.com": "canva", "miro.com": "miro", "airtable.com": "airtable",
    "github.com": "github", "gitlab.com": "gitlab", "cloudflare.com": "cloudflare",
    "digitalocean.com": "digitalocean", "vultr.com": "vultr", "linode.com": "linode",
    "akamai.com": "akamai", "fastly.com": "fastly", "vercel.com": "vercel",
    "netlify.com": "netlify", "heroku.com": "heroku", "mongodb.com": "mongodb",
    "sentry.io": "sentry", "datadog.com": "datadog", "newrelic.com": "newrelic",
    "splunk.com": "splunk", "elastic.co": "elastic", "docker.com": "docker",
    "jetbrains.com": "jetbrains", "postman.com": "postman",
    "twilio.com": "twilio", "sendgrid.com": "sendgrid", "mailchimp.com": "mailchimp",
    "hubspot.com": "hubspot", "zendesk.com": "zendesk", "intercom.com": "intercom",
    "shopify.com": "shopify", "woocommerce.com": "woocommerce", "bigcommerce.com": "bigcommerce",
    "squarespace.com": "squarespace", "wix.com": "wix", "godaddy.com": "godaddy",
    "namecheap.com": "namecheap", "gandi.net": "gandi", "cloudns.net": "cloudns",
    "bandwagonhost.com": "bandwagonhost", "digitaloceanspaces.com": "digitalocean",
    "hetzner.com": "hetzner", "ovh.com": "ovh", "scaleway.com": "scaleway",
    "contabo.com": "contabo", "hostinger.com": "hostinger", "ionos.com": "ionos",
    "office.com": "microsoft-office", "live.com": "microsoft",
}

MANUAL_NAMES = {
    # Chinese display names -> slug (logohub already covers most; these fill the
    # brands that only exist in the new sources).
    "天猫": "tmall", "拼多多": "pinduoduo", "携程": "ctrip", "去哪儿": "qunar",
    "同程": "ly", "途牛": "tuniu", "马蜂窝": "mafengwo", "飞猪": "fliggy",
    "饿了么": "eleme", "银联": "unionpay", "云闪付": "unionpay",
    "网易": "netease", "网易游戏": "neteasegames", "新浪": "sina", "微博": "weibo",
    "搜狐": "sohu", "格力": "gree", "美的": "midea", "海尔": "haier",
    "真我": "realme", "苏宁": "suning", "唯品会": "vipshop", "当当": "dangdang",
    "大众点评": "dianping", "美团": "meituan", "美团外卖": "meituan",
    "顺丰": "sfexpress", "顺丰速运": "sfexpress", "菜鸟": "cainiao",
    "中通": "zto", "圆通": "yto", "申通": "sto", "韵达": "yunda",
    "中国邮政": "chinapost", "德邦": "deppon", "京东物流": "jd-wuliu",
    "滴滴": "didi", "滴滴出行": "didi", "中国铁路": "china-railway",
    "12306": "china-railway", "中国国航": "air-china", "南方航空": "china-southern-airlines",
    "东方航空": "china-eastern-airlines", "海南航空": "hainan-airlines",
    "春秋航空": "spring-airlines", "中远海运": "cosco", "雅玛多": "yamato",
    "中国移动": "chinamobile", "中国联通": "chinaunicom", "中国电信": "chinatelecom",
    "工商银行": "icbc", "建设银行": "ccb", "农业银行": "abc", "中国银行": "boc",
    "招商银行": "cmb", "浦发银行": "spdbank", "邮储银行": "psbc",
    "光大银行": "ceb", "中信银行": "citicbank", "平安银行": "pingan",
    "交通银行": "bocom", "支付宝": "alipay", "蚂蚁集团": "ant-group",
    "财付通": "tenpay", "腾讯": "tencent", "腾讯云": "tencentcloud",
    "微信": "wechat", "企业微信": "wecom", "抖音": "douyin", "今日头条": "toutiao",
    "字节跳动": "bytedance", "小红书": "xiaohongshu", "哔哩哔哩": "bilibili",
    "知乎": "zhihu", "快手": "kuaishou", "豆瓣": "douban", "爱奇艺": "iqiyi",
    "优酷": "youku", "芒果tv": "mgtv", "百度": "baidu", "百度云": "baiducloud",
    "小米": "xiaomi", "华为": "huawei", "华为云": "huaweicloud", "荣耀": "honor",
    "欧珀": "oppo", "维沃": "vivo", "一加": "oneplus", "联想": "lenovo",
    "中兴": "zte", "新华三": "h3c", "锐捷": "ruijie", "普联": "tplink",
    "海康威视": "hikvision", "大华": "dahua", "大疆": "dji", "安居客": "anjuke",
    "贝壳": "ke", "链家": "lianjia", "前程无忧": "51job", "智联招聘": "zhaopin",
    "拉勾": "lagou", "boss直聘": "boss", "猎聘": "liepin",
    "东方财富": "eastmoney", "雪球": "xueqiu", "同花顺": "ths",
    "科大讯飞": "iflytek", "钉钉": "dingtalk", "飞书": "feishu",
    "金山办公": "wps", "用友": "yonyou", "致远": "seeyon", "泛微": "weaver",
    "博客园": "cnblogs", "csdn": "csdn", "简书": "jianshu", "开源中国": "oschina",
    "码云": "gitee", "新东方": "xdf", "作业帮": "zuoyebang", "猿辅导": "yuanfudao",
    "丁香园": "dxy", "第一财经": "yicai", "财新": "caixin", "36氪": "36kr",
    "虎嗅": "huxiu", "钛媒体": "tmtpost", "界面": "jiemian", "澎湃": "thepaper",
    "央视": "cctv", "新华社": "xinhua", "人民日报": "peoples-daily",
    "中国日报": "china-daily", "亚马逊": "amazon", "贝索斯": "amazon",
    "微软": "microsoft", "谷歌": "google", "苹果": "apple", "脸书": "meta",
    "奈飞": "netflix", "声田": "spotify", "蒸汽平台": "steam",
    "爱彼迎": "airbnb", "优步": "uber", "来福车": "lyft",
    "联邦快递": "fedex", "联合包裹": "ups", "美国邮政": "usps",
}
MANUAL_NAMES = {k: v for k, v in MANUAL_NAMES.items()}

# Domains whose home page no longer belongs to the brand in the source library
# (parked, sold, redirected to an unrelated business, or a personal site used as
# the brand's "website"). Verified by fetching each page title; see the QA pass in
# scripts/README or the merge report. Keeping them would attach a wrong logo to
# real mail, so they are dropped rather than remapped.
BLOCK_DOMAINS = {
    "aminopay.com",        # -> Integral Ad Science
    "blacksquare.io",      # -> colatv betting site
    "caicloud.io",         # -> 8xbet betting site
    "codebarrel.io",       # -> Atlassian
    "fast.co",             # -> Markmonitor domain inquiry
    "gitstore.app",        # -> parking page
    "goodmoney.com",       # -> 404 unknown site
    "heatmap.tv",          # -> hitclub betting site
    "openbundle.io",       # -> keonhacai betting site
    "qasymphony.com",      # -> "site is frozen"
    "statsbot.co",         # -> Cube analytics (rebranded)
    "bbt.com",             # -> Truist (brand retired)
    "antfu.me",            # -> personal blog carrying the UnoCSS entry
    "daringfireball.net",  # -> personal blog carrying the Markdown entry
    "godoc.org",           # -> Go docs, library metadata pointed at a GitHub repo
    "hermesengine.dev",    # -> GitHub rate-limit page
    "freenom.world",       # -> connection check page
    # Source libraries carry a different company (or a wordless mark) for these
    # domains; a stranger's brand on real mail is worse than no logo.
    "gree.com.cn",         # logotyp's GREE is the Japanese game studio, not 格力
    "orix.co.jp",          # red flag device does not belong to ORIX
    "relic.com",           # badge mark, not Relic Entertainment
    "assat.com",           # abstract disc with no wordmark
}

SVG_ASPECT_OK = 1.75  # largest long-to-short-side ratio that still reads at 28px
MAX_SVG_BYTES = 8 * 1024 * 1024
SVG_ROOTS = ("svg", "{http://www.w3.org/2000/svg}svg")


def read_svg(stream) -> bytes | None:
    # An error page can contain an inline SVG icon. A partial download can
    # contain a valid opening tag. Require one complete SVG document.
    data = stream.read(MAX_SVG_BYTES + 1)
    if len(data) > MAX_SVG_BYTES:
        return None
    try:
        root = ET.fromstring(data)
    except (ET.ParseError, ValueError, LookupError):
        return None
    return data if root.tag in SVG_ROOTS else None


def svg_ratio(path: Path) -> float | None:
    """Return the viewport's long-to-short-side ratio, regardless of orientation."""
    # Only the root defines the viewport. A nested rect or symbol may have
    # completely different dimensions. Keep metadata reads bounded.
    try:
        parser = ET.XMLPullParser(events=("start",))
        with path.open("rb") as svg:
            parser.feed(svg.read(800))
        _, root = next(parser.read_events(), (None, None))
        if root is None or root.tag not in SVG_ROOTS:
            return None
        if "viewBox" in root.attrib:
            _, _, width, height = map(float, root.attrib["viewBox"].replace(",", " ").split())
        else:
            width, height = (float(root.get(key, "").strip().removesuffix("px")) for key in ("width", "height"))
    except (OSError, ET.ParseError, ValueError, LookupError):
        return None
    if not all(math.isfinite(value) and value > 0 for value in (width, height)):
        return None
    return max(width, height) / min(width, height)


def manual_asset_targets(asset_plan: dict[str, Path], wanted: set[str]) -> dict[str, str]:
    """Prefer exact brands with or without a source prefix before partial names."""
    targets = {slug: slug for slug in wanted if slug in asset_plan}
    for stem in asset_plan:
        source, separator, brand = stem.partition("-")
        if separator and source in ("vlz", "gb", "lg", "sv", "ts", "tsvg", "svgl", "si") and brand in wanted:
            targets.setdefault(brand, stem)
    for stem in asset_plan:
        for i, char in enumerate(stem):
            if char == "-":
                for slug in (stem[:i], stem[i + 1:]):
                    if slug in wanted:
                        targets.setdefault(slug, stem)
    return targets


def si_slug(title: str) -> str:
    return re.sub(r"[^a-z0-9]+", "-", title.casefold()).strip("-")


def vlz_website(text: str) -> str | None:
    """Decode the single-line website scalars used by VectorLogoZone."""
    field = re.search(r"(?m)^website:[ \t]*([^\r\n]*)", text)
    if not field:
        return None
    value = field.group(1).strip()
    if value.startswith('"'):
        try:
            website, end = json.JSONDecoder().raw_decode(value)
        except json.JSONDecodeError:
            return None
        trailing = value[end:].strip()
        return website if not trailing or trailing.startswith("#") else None
    if value.startswith("'"):
        quoted = re.fullmatch(r"'((?:[^']|'')*)'[ \t]*(?:#.*)?", value)
        return quoted.group(1).replace("''", "'") if quoted else None
    return re.split(r"[ \t]+#", value, maxsplit=1)[0].strip()


def ts_field(block: str, key: str) -> str | None:
    m = re.search(rf'(?m)^\s*{key}:\s*("(?:[^"\\]|\\.)*")', block)
    return json.loads(m.group(1)) if m else None


@contextmanager
def atomic_output(dest: Path):
    # A reader may still have the old file open. Do not truncate it or write
    # through an installed link, even if a copy fails partway through.
    staged = dest.with_name(f".logo-{uuid.uuid4().hex}.tmp")
    stream = staged.open("xb")
    try:
        with stream:
            yield stream
        staged.replace(dest)
    finally:
        staged.unlink(missing_ok=True)


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--base-map", required=True)
    ap.add_argument("--assets", required=True)
    ap.add_argument("--vlz")
    ap.add_argument("--gb")
    ap.add_argument("--si-json")
    ap.add_argument("--favicons-json", help="domain -> slug map from fetch-sender-favicons.py")
    ap.add_argument("--logotyp-json", help="crawl output from fetch-logotyp-logos.py (domain -> brand/svg)")
    ap.add_argument("--svglogo", help="local clone of github.com/HeyHuazi/SVGLOGO (src/data/svgs.ts + static/library)")
    ap.add_argument("--thesvg-json", help="src/data/icons.json from github.com/glincker/thesvg")
    ap.add_argument("--thesvg-remote",
                    default="https://raw.githubusercontent.com/glincker/thesvg/main/public")
    ap.add_argument("--svgl-ts", help="src/data/svgs.ts from github.com/pheralb/svgl")
    ap.add_argument("--svgl-remote",
                    default="https://raw.githubusercontent.com/pheralb/svgl/main/static")
    ap.add_argument("--reuse-downloaded", action="store_true",
                    help="reuse installed logotyp, thesvg and svgl SVGs by slug for unchanged sources; "
                         "omit to refresh upstream artwork")
    ap.add_argument("--upgrade-favicons", action="store_true",
                    help="replace a base-map fav-* entry when a vector source covers the same domain")
    ap.add_argument("--out", required=True)
    ap.add_argument("--report")
    ap.add_argument("--apply", action="store_true")
    args = ap.parse_args()
    # A dry run must not modify installed assets. Separate invocations must
    # never publish or remove one another's partially downloaded artwork.
    with ExitStack() as stack:
        if args.apply and os.name == "posix":
            import fcntl

            # Read the base map only after the previous merge finished publishing
            # and pruning. An obsolete plan could otherwise delete its new logos.
            fd = os.open(args.assets, os.O_RDONLY | os.O_DIRECTORY)
            stack.callback(os.close, fd)
            fcntl.flock(fd, fcntl.LOCK_EX)
            if not os.path.samestat(os.fstat(fd), os.stat(args.assets)):
                ap.error("asset directory changed while waiting for the merge lock")
        staging = stack.enter_context(tempfile.TemporaryDirectory(prefix="blue-mail-logos-"))
        merge(args, Path(staging))


def merge(args: argparse.Namespace, incoming: Path) -> None:
    base = json.loads(Path(args.base_map).read_text(encoding="utf-8"))
    base_domains: dict[str, str] = dict(base.get("domains") or {})
    base_names: dict[str, str] = dict(base.get("names") or {})
    assets_dir = Path(args.assets)
    existing_assets = {p.stem for p in assets_dir.iterdir() if p.is_file() and p.suffix.lower() in {".svg", ".png", ".ico"}}

    # Direct domain maps (favicon and Logotyp) bypass host_suffixes.
    skip = set(_base["SKIP_DOMAINS"]) | _base["SECOND_LEVEL_SUFFIXES"] | EXTRA_SKIP | BLOCK_DOMAINS

    # logotyp ships a few SVG files byte-identical under two unrelated brands, so
    # at least one of them shows the wrong company. No logo beats a wrong logo.
    LG_DROP_SLUGS = {"air-arabia", "air-india-express"}

    # claims[domain] = list of dict(source, slug, brand, score)
    claims: dict[str, list[dict]] = defaultdict(list)
    asset_plan: dict[str, Path] = {}  # destination stem -> source file
    names_claims: dict[str, set[str]] = defaultdict(set)

    def download_svg(stem: str, urls: list[str]) -> tuple[Path | None, bool]:
        if Path(stem).name != stem:
            return None, False
        dest = incoming / f"{stem}.svg"
        installed = assets_dir / dest.name

        def cached():
            if stem in existing_assets and not installed.is_symlink() and installed.is_file():
                with installed.open("rb") as stream:
                    return read_svg(stream) is not None
            return False

        if args.reuse_downloaded and cached():
            return installed, True
        for url in urls:
            try:
                req = urllib.request.Request(url, headers={"User-Agent": "blue-mail logo sync"})
                with urllib.request.urlopen(req, timeout=25) as resp:
                    data = read_svg(resp)
            except (OSError, HTTPException, ValueError):
                continue
            if data is not None:
                # Local I/O failures must abort before publishing or pruning.
                dest.write_bytes(data)
                return dest, False
        # A failed refresh must not silently remove a previously working logo.
        if not args.reuse_downloaded and cached():
            return installed, True
        return None, False

    # ---- VectorLogoZone ----
    vlz_stats = {"brands": 0, "square": 0, "skipped_wide": 0, "no_website": 0}
    if args.vlz:
        root = Path(args.vlz)
        for brand_dir in sorted(root.iterdir()):
            md = brand_dir / "index.md"
            if not md.is_file():
                continue
            vlz_stats["brands"] += 1
            text = md.read_text(encoding="utf-8", errors="replace")
            title = re.search(r"(?m)^title:\s*(.+?)\s*$", text)
            site = vlz_website(text)
            title = title.group(1).strip() if title else brand_dir.name
            if not site:
                vlz_stats["no_website"] += 1
                continue
            cand = None
            for suffix in ("-icon.svg", "-tile.svg", "-official.svg"):
                f = brand_dir / f"{brand_dir.name}{suffix}"
                if not f.is_file():
                    continue
                ratio = svg_ratio(f)
                if ratio is not None and ratio > SVG_ASPECT_OK:
                    continue
                cand = f
                break
            if cand is None:
                vlz_stats["skipped_wide"] += 1
                continue
            vlz_stats["square"] += 1
            slug = f"vlz-{brand_dir.name}"
            asset_plan[slug] = cand
            for dom in host_suffixes(site):
                claims[dom].append({"source": "vlz", "slug": slug, "brand": title, "asset": cand})
            names_claims[norm(title)].add(slug)

    # ---- gilbarbara/logos ----
    gb_stats = {"brands": 0, "usable": 0, "skipped_wide": 0}
    if args.gb:
        gb_root = Path(args.gb)
        data = json.loads((gb_root / "logos.json").read_text(encoding="utf-8"))
        for brand in data:
            gb_stats["brands"] += 1
            if not brand["shortname"] or Path(brand["shortname"]).name != brand["shortname"]:
                continue
            f = gb_root / "logos" / f"{brand['shortname']}.svg"
            if not f.is_file():
                continue
            ratio = svg_ratio(f)
            if ratio is not None and ratio > SVG_ASPECT_OK:
                gb_stats["skipped_wide"] += 1
                continue
            gb_stats["usable"] += 1
            slug = f"gb-{brand['shortname']}"
            asset_plan[slug] = f
            for dom in host_suffixes(brand.get("url") or ""):
                claims[dom].append({"source": "gb", "slug": slug, "brand": brand["name"], "asset": f})
            names_claims[norm(brand["name"])].add(slug)

    # ---- logotyp.us (crawled brand pages carry the brand's own website) ----
    lg_stats = {"rows": 0, "picked": 0, "downloaded": 0, "cached": 0,
                "covered_by_base": 0, "unrelated_brand": 0, "skipped_wide": 0, "failed": 0}

    def logotyp_pick(dom: str, cands: list[dict]) -> dict | None:
        """Pick the page whose brand actually is this domain.

        logotyp is brand-indexed and every product page of a company points at the
        same website (apple.com is claimed by Safari, iPhone, ...), so a blind
        last-wins pick lands the wrong logo. Require the brand to match the domain
        root; when nothing does, leave the domain to the favicon pass.
        """
        root = re.sub(r"[^a-z0-9]", "", dom.split(".")[0])
        best, best_score, best_key = None, 0, None
        for c in cands:
            if not c.get("svg") or c["slug"] in LG_DROP_SLUGS:
                continue
            brand = re.sub(r"[^a-z0-9]", "", norm(c.get("brand") or ""))
            slug = re.sub(r"[^a-z0-9]", "", c["slug"])
            score = 0
            if brand and brand == root:
                score = 3
            elif brand and min(len(brand), len(root)) >= 4 and (
                brand.startswith(root) or root.startswith(brand)
            ):
                score = 2
            elif slug == root:
                score = 2
            # Resume checkpoints can append an earlier sitemap page last.
            # Resolve equal scores independently of checkpoint insertion order.
            key = (c["slug"], c["svg"], c.get("brand") or "")
            if score > best_score or (score == best_score and (best_key is None or key < best_key)):
                best, best_score, best_key = c, score, key
        return best if best_score >= 2 else None

    if args.logotyp_json:
        from concurrent.futures import ThreadPoolExecutor

        raw = json.loads(Path(args.logotyp_json).read_text(encoding="utf-8"))
        cands: dict[str, list[dict]] = raw.get("cands") or {
            dom: [row] for dom, row in (raw.get("rows") or {}).items()
        }
        lg_stats["rows"] = sum(len(v) for v in cands.values())

        # Multiple domains may use one mark. Schedule one writer per staging file.
        pending: dict[str, list[tuple[str, dict]]] = defaultdict(list)
        for dom, cl in cands.items():
            dom = dom.strip().lower()
            if dom in skip or "." not in dom:
                continue
            base_hit = base_domains.get(dom)
            if base_hit and not base_hit.startswith("fav-"):
                # a real vector logo already covers this domain
                lg_stats["covered_by_base"] += 1
                continue
            pick = logotyp_pick(dom, cl)
            if pick is None or not pick.get("svg"):
                lg_stats["unrelated_brand"] += 1
                continue
            if pick["slug"] in LG_DROP_SLUGS:
                lg_stats["unrelated_brand"] += 1
                continue
            slug = f"lg-{pick['slug']}"
            pending[slug].append((dom, pick))

        def download(item):
            slug, rows = item
            urls = list(dict.fromkeys(row["svg"] for _, row in rows))
            return slug, rows, *download_svg(slug, urls)

        with ThreadPoolExecutor(max_workers=16) as pool:
            for slug, rows, dest, cached in pool.map(download, pending.items()):
                if dest is None:
                    lg_stats["failed"] += len(rows)
                    continue
                ratio = svg_ratio(dest)
                if ratio is not None and ratio > SVG_ASPECT_OK:
                    lg_stats["skipped_wide"] += len(rows)
                    continue
                asset_plan[slug] = dest
                lg_stats["cached" if cached else "downloaded"] += 1
                for dom, row in rows:
                    if dom not in claims:
                        lg_stats["picked"] += 1
                    brand = row.get("brand") or row["slug"]
                    claims.setdefault(dom, [{"source": "lg", "slug": slug, "brand": brand, "asset": dest}])
                    names_claims[norm(brand)].add(slug)


    # ---- svglogo.top (github.com/HeyHuazi/SVGLOGO, MIT) ----
    # The site is client-rendered, but its source of truth is a generated metadata
    # file (src/data/svgs.ts) that carries title + official website per mark, so a
    # local clone is a proper domain-keyed source: no scraping, no guessing the
    # brand->domain link. 227 of 912 entries have no website (schools, mostly) and
    # are skipped; the assets next to them are the real 校徽 marks.
    sv_stats = {"entries": 0, "no_website": 0, "usable": 0, "covered_by_base": 0,
                "skipped_wide": 0, "missing_file": 0}
    if args.svglogo:
        repo = Path(args.svglogo)
        body = (repo / "src/data/svgs.ts").read_text(encoding="utf-8").split("export const svgs", 1)[1]
        for chunk in body.split("\n  {\n")[1:]:
            blk = chunk.split("\n  },", 1)[0]
            title = ts_field(blk, "title") or ""
            url = ts_field(blk, "url")
            route = ts_field(blk, "route")
            if not route:
                continue
            sv_stats["entries"] += 1
            if not url:
                sv_stats["no_website"] += 1
                continue
            src = repo / "static" / route.lstrip("/")
            if not src.is_file():
                sv_stats["missing_file"] += 1
                continue
            targets = []
            for dom in host_suffixes(url):
                if dom in skip:
                    continue
                hit = base_domains.get(dom)
                if hit and not hit.startswith("fav-"):
                    # logohub already ships a real vector for this domain
                    sv_stats["covered_by_base"] += 1
                    continue
                targets.append(dom)
            if not targets:
                continue
            ratio = svg_ratio(src)
            if ratio is not None and ratio > SVG_ASPECT_OK:
                sv_stats["skipped_wide"] += 1
                continue
            stem = Path(route).stem
            slug = f"sv-{stem}"
            if slug in asset_plan and asset_plan[slug] != src:
                slug = f"sv-{Path(route).parent.name.lower()}-{stem}"
            asset_plan[slug] = src
            sv_stats["usable"] += 1
            for dom in targets:
                claims[dom].append({"source": "sv", "slug": slug, "brand": title, "asset": src})
            names_claims[norm(title)].add(slug)

    # ---- thesvg (github.com/glincker/thesvg, MIT) ----
    # Brand index ships the official site per entry (src/data/icons.json), so the
    # domain link is metadata instead of a name guess. Marks live under
    # public/icons/<slug>/default.svg in the repo; we pull them over raw HTTPS.
    ts_stats = {"entries": 0, "no_website": 0, "usable": 0, "covered_by_base": 0,
                "skipped_wide": 0, "failed": 0}
    if args.thesvg_json:
        from concurrent.futures import ThreadPoolExecutor

        ts_stats["cached"] = 0
        entries = json.loads(Path(args.thesvg_json).read_text(encoding="utf-8"))
        ts_plan = {}
        for e in entries:
            ts_stats["entries"] += 1
            brand = e.get("title") or e.get("slug") or ""
            slug = e.get("slug") or ""
            rel = f"icons/{slug}/default.svg" if slug else ""
            if not e.get("url") or not rel:
                ts_stats["no_website"] += 1
                continue
            targets = []
            for dom in host_suffixes(e["url"]):
                if dom in skip:
                    continue
                hit = base_domains.get(dom)
                if hit and not hit.startswith("fav-"):
                    ts_stats["covered_by_base"] += 1
                    continue
                targets.append(dom)
            if not targets:
                continue
            _, rows = ts_plan.setdefault(rel.lstrip("/"), (f"ts-{slug}", []))
            rows.append((brand, targets))

        def download_ts(item):
            rel, (stem, rows) = item
            # Some icons only ship the color variant.
            variants = (rel, rel.replace("/default.svg", "/color.svg"))
            urls = [f"{args.thesvg_remote}/{path}" for path in variants]
            return stem, rows, *download_svg(stem, urls)

        with ThreadPoolExecutor(max_workers=16) as pool:
            for stem, rows, dest, cached in pool.map(download_ts, ts_plan.items()):
                if dest is None:
                    ts_stats["failed"] += 1
                    continue
                ratio = svg_ratio(dest)
                if ratio is not None and ratio > SVG_ASPECT_OK:
                    ts_stats["skipped_wide"] += 1
                    continue
                asset_plan[stem] = dest
                ts_stats["usable"] += 1
                if cached:
                    ts_stats["cached"] += 1
                claimed = set()
                for brand, targets in rows:
                    for dom in targets:
                        if dom not in claimed:
                            claims[dom].append({"source": "ts", "slug": stem, "brand": brand, "asset": dest})
                            claimed.add(dom)
                    names_claims[norm(brand)].add(stem)

    # ---- svgl (github.com/pheralb/svgl, MIT) ----
    # Same shape as thesvg: src/data/svgs.ts carries title + official url per entry,
    # marks under static/library/. Dev/AI heavy, so most domains are already covered.
    svgl_stats = {"entries": 0, "no_website": 0, "usable": 0, "covered_by_base": 0,
                  "skipped_wide": 0, "failed": 0}
    if args.svgl_ts:
        from concurrent.futures import ThreadPoolExecutor

        svgl_stats["cached"] = 0
        body = Path(args.svgl_ts).read_text(encoding="utf-8")
        svgl_plan = defaultdict(list)
        svgl_paths = defaultdict(set)
        for chunk in body.split("\n  {\n")[1:]:
            blk = chunk.split("\n  },", 1)[0]
            title = ts_field(blk, "title") or ""
            url = ts_field(blk, "url")
            if not title or not url:
                continue
            m = re.search(r'(?m)^\s*route:\s*(\{[^}]*\}|"(?:[^"\\]|\\.)*")', blk)
            if not m:
                continue
            route = None
            if m.group(1).startswith("{"):
                lm = re.search(r'light:\s*("(?:[^"\\]|\\.)*")', m.group(1))
                route = json.loads(lm.group(1)) if lm else None
            else:
                route = json.loads(m.group(1))
            if not route:
                continue
            svgl_stats["entries"] += 1
            rel = route.lstrip("/")
            stem = f"svgl-{Path(rel).stem}"
            # Covered domains still identify files that must not share a cache.
            svgl_paths[stem].add(rel)
            targets = []
            for dom in host_suffixes(url):
                if dom in skip:
                    continue
                hit = base_domains.get(dom)
                if hit and not hit.startswith("fav-"):
                    svgl_stats["covered_by_base"] += 1
                    continue
                targets.append(dom)
            if not targets:
                continue
            svgl_plan[rel].append((title, targets))

        svgl_stems = {}
        allocated = set(svgl_paths)
        for rel in sorted(svgl_plan):
            stem = f"svgl-{Path(rel).stem}"
            if len(svgl_paths[stem]) > 1:
                # Keep identifiers independent of metadata order and base coverage.
                stem = f"{stem}-{uuid.uuid5(uuid.NAMESPACE_URL, rel).hex}"
                while stem in allocated:
                    stem += "-"
                allocated.add(stem)
            svgl_stems[rel] = stem

        def download_svgl(item):
            rel, rows = item
            stem = svgl_stems[rel]
            return stem, rows, *download_svg(stem, [f"{args.svgl_remote}/{rel}"])

        with ThreadPoolExecutor(max_workers=16) as pool:
            for stem, rows, dest, cached in pool.map(download_svgl, svgl_plan.items()):
                if dest is None:
                    svgl_stats["failed"] += 1
                    continue
                ratio = svg_ratio(dest)
                if ratio is not None and ratio > SVG_ASPECT_OK:
                    svgl_stats["skipped_wide"] += 1
                    continue
                asset_plan[stem] = dest
                svgl_stats["usable"] += 1
                if cached:
                    svgl_stats["cached"] += 1
                claimed = set()
                for title, targets in rows:
                    for dom in targets:
                        if dom not in claimed:
                            claims[dom].append({"source": "svgl", "slug": stem, "brand": title, "asset": dest})
                            claimed.add(dom)
                    names_claims[norm(title)].add(stem)

    # ---- Simple Icons (assets + tint only; domains come from MANUAL_DOMAINS) ----
    si_stats = {"icons": 0}
    if args.si_json:
        si_data = json.loads(Path(args.si_json).read_text(encoding="utf-8"))
        si_by_slug = {si_slug(x["title"]): x for x in si_data}
        pending_si = {}
        for dom, slug in MANUAL_DOMAINS.items():
            if slug in si_by_slug and not (
                f"vlz-{slug}" in asset_plan or f"gb-{slug}" in asset_plan or slug in existing_assets
            ):
                pending_si[slug] = si_by_slug[slug]
        si_stats["icons"] = len(pending_si)
        for slug, icon in pending_si.items():
            url = f"https://raw.githubusercontent.com/simple-icons/simple-icons/develop/icons/{slug}.svg"
            try:
                with urllib.request.urlopen(url, timeout=20) as resp:
                    svg = resp.read().decode("utf-8", "replace")
            except Exception as exc:  # noqa: BLE001
                print(f"  ! simple-icons fetch failed {slug}: {exc}")
                continue
            color = "#" + (icon.get("hex") or "000000")
            svg = svg.replace("<path ", f'<path fill="{color}" ', 1)
            tmp = incoming / f"si-{slug}.svg"
            tmp.write_text(svg, encoding="utf-8")
            asset_plan[f"si-{slug}"] = tmp

    # ---- manual domains ----
    targets_by_slug = manual_asset_targets(asset_plan, set(MANUAL_DOMAINS.values()))
    manual_rejected = []
    for dom, slug in MANUAL_DOMAINS.items():
        norm_dom = dom.strip().lower()
        if "." not in norm_dom:
            continue
        if norm_dom in skip:
            continue
        target = targets_by_slug.get(slug)
        if target is None:
            for cand_slug in (slug, f"vlz-{slug}", f"gb-{slug}", f"si-{slug}"):
                if cand_slug in existing_assets:
                    target = cand_slug
                    break
        if target is None:
            manual_rejected.append((dom, slug))
            continue
        claims[norm_dom] = [{"source": "man", "slug": target, "brand": slug, "asset": None}]

    # ---- resolve domains ----
    added: dict[str, str] = {}
    upgraded: dict[str, str] = {}
    conflicts = []
    ambiguous = []
    for dom in sorted(claims):
        if dom in base_domains:
            existing = base_domains[dom]
            if not existing.startswith("fav-"):
                continue
            if not args.upgrade_favicons:
                continue
        if dom in skip:
            continue
        if len(dom.split(".")) < 2:
            continue
        cl = claims[dom]
        manual = [c for c in cl if c["source"] == "man"]
        if manual:
            added[dom] = manual[0]["slug"]
            continue
        root = dom.split(".")[0].replace("-", "")
        # two libraries describing the brand of the same site are not a conflict:
        # collapse them by brand name and prefer the most specific asset.
        brands = {norm(c["brand"] or c["slug"]) for c in cl}
        if len(brands) > 1:
            # svglogo is domain-keyed straight from the brand's own metadata, while
            # vlz/gb/logotyp are brand-keyed guesses; when they disagree the
            # metadata wins (tsinghua.edu.cn: sv-THU vs lg-tsinghua-university).
            sv_only = [c for c in cl if c["source"] in ("sv", "ts", "svgl")]
            if len(sv_only) == 1:
                added[dom] = sv_only[0]["slug"]
                continue
            best = [c for c in cl if c["slug"].split("-", 1)[-1].replace("-", "") == root]
            if len({b["slug"] for b in best}) == 1 and best:
                added[dom] = best[0]["slug"]
            else:
                ambiguous.append((dom, sorted({c["slug"] for c in cl})))
            continue
        order = {"vlz": 0, "sv": 1, "ts": 2, "svgl": 3, "gb": 4, "si": 5}
        best = sorted(cl, key=lambda c: order.get(c["source"], 9))[0]
        added[dom] = best["slug"]
        if len({c["slug"] for c in cl}) > 1:
            conflicts.append((dom, best["slug"], sorted({c["source"] for c in cl})))

    # A vector claim may remain ambiguous. Fill only unresolved domains, and
    # retain the installed fallback asset when publishing and pruning.
    if args.favicons_json:
        fav = json.loads(Path(args.favicons_json).read_text(encoding="utf-8"))
        for dom, slug in fav.items():
            if dom in base_domains or dom in added or dom in skip or "." not in dom:
                continue
            if slug in existing_assets:
                added[dom] = slug

    # ---- resolve names ----
    upgraded = {d: s for d, s in added.items() if d in base_domains}
    added_names: dict[str, str] = {}
    name_ambiguous = 0
    for name, slugs in names_claims.items():
        if not name or name in base_names:
            continue
        real = {s for s in slugs if s in asset_plan or s in existing_assets}
        if len(real) != 1:
            name_ambiguous += 1
            continue
        if len(name) < 3:
            continue
        added_names[name] = real.pop()
    for name, slug in MANUAL_NAMES.items():
        key = norm(name)
        if not key or key in base_names:
            continue
        target = None
        for cand_slug in (slug, f"vlz-{slug}", f"gb-{slug}", f"si-{slug}"):
            if cand_slug in asset_plan or cand_slug in existing_assets:
                target = cand_slug
                break
        if target:
            added_names[key] = target

    domains = dict(sorted({**base_domains, **added}.items()))
    names = dict(sorted({**base_names, **added_names}.items()))
    payload = {"version": 2, "domains": domains, "names": names}

    # only ship assets that some domain or name actually points at
    used_slugs = set(domains.values()) | set(names.values())
    to_copy = {s: p for s, p in asset_plan.items() if s in used_slugs}

    report = {
        "base": {"domains": len(base_domains), "names": len(base_names)},
        "added": {"domains": len(added), "names": len(added_names), "assets": len(to_copy),
                  "upgraded_from_favicon": len(upgraded)},
        "sources": {"vlz": vlz_stats, "gb": gb_stats, "si": si_stats, "logotyp": lg_stats,
                    "svglogo": sv_stats, "thesvg": ts_stats, "svgl": svgl_stats},
        "total": {"domains": len(domains), "names": len(names)},
        "conflicts_same_brand": len(conflicts),
        "ambiguous_skipped": len(ambiguous),
        "manual_rejected": manual_rejected,
        "name_ambiguous_skipped": name_ambiguous,
        "ambiguous_sample": ambiguous[:40],
        "added_sample": dict(list(added.items())[:40]),
    }
    print(json.dumps(report, ensure_ascii=False, indent=1))
    if args.report:
        Path(args.report).write_text(json.dumps({**report, "ambiguous_all": ambiguous,
                                                 "manual_rejected": manual_rejected,
                                                 "added_all": added,
                                                 "added_names_all": added_names}, ensure_ascii=False, indent=1), encoding="utf-8")

    if not args.apply:
        print("dry run: nothing written")
        return

    copied = 0
    for slug, src in to_copy.items():
        dest = assets_dir / f"{slug}{src.suffix}"
        # SVG color or path changes often preserve both size and checkout time.
        if src == dest or (not dest.is_symlink() and dest.is_file() and filecmp.cmp(src, dest, shallow=False)):
            continue
        with src.open("rb") as source, atomic_output(dest) as target:
            shutil.copyfileobj(source, target)
        copied += 1

    # Keep the previous map and all its dependencies usable until publication.
    out = Path(args.out)
    with atomic_output(out) as target:
        target.write(json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8"))

    # A favicon PNG replaced by a proper vector logo (or a library asset that lost
    # its last domain) must not linger in the image. Only prefixed names are ours
    # to delete; logohub slugs never carry a source prefix.
    pruned = 0
    for p in assets_dir.iterdir():
        if not p.is_file() or p.stem in used_slugs:
            continue
        if p.suffix.lower() not in {".svg", ".png", ".ico"}:
            continue
        if not p.stem.startswith(("vlz-", "sv-", "ts-", "svgl-", "gb-", "si-", "fav-", "lg-")):
            continue
        p.unlink()
        pruned += 1
    print(f"pruned {pruned} unused generated assets")

    print(f"wrote {out} ({out.stat().st_size} bytes), copied {copied} assets, map domains={len(domains)} names={len(names)}")


if __name__ == "__main__":
    main()
