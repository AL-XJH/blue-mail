# 发件人品牌图标

邮件列表和阅读页的发件人头像支持本地品牌图标。浏览器只请求本服务的
`/api/mail/sender-avatar`，不会向 Gmail、Google、Microsoft 或任何 CDN 发请求。

## 请求链路

```
发件人地址 -> domain / name
           -> sender_logo_map.json（域名优先，名称兜底）
           -> logos/<slug>.svg|png|ico
           -> 同源返回（SVG 清洗 + CSP + ETag）
           -> <img>；无命中则前端首字母头像
```

- `apps/api/internal/app/sender_logo_map.json`：已提交的映射表，当前覆盖
  16,707 个注册域和 11,169 个名称（2026-12 精简：去掉共用占位图、DNS 已失效、
  假 logo，以及 967 个体育队徽/联赛标与 4 个联盟标；一个品牌可挂多个注册域，
  别名经 DNS 存活 + 跳转/标题双规则校验后才收录）。
- `apps/api/internal/app/sender_avatar.go`：`GET /api/mail/sender-avatar?domain=&name=`，
  需要 `mail.access` + `mail.read`。
- `apps/web/src/components/sender-avatar.tsx`：列表 28px、详情 40px；图片加载失败或
  品牌未知时回退到 `accountInitial`。
- `apps/web/src/lib/sender-avatars.ts`：设置页「显示发件人图标」开关（默认开，按浏览器保存）。

## 数据与安全

- 图标文件在 `logos/`，不提交到 git（约 47.8MB / 16,557 个文件，`du` 约 89MB），按需同步到运行机。
  SVG 已按 viewBox 宽度自适应精度压过一遍（121.8MB -> 57.5MB，省 52.8%）。
- 只使用 LogoHub 元数据里带官方来源的域名；免费邮箱与 ESP（Gmail、Outlook、QQ、163、
  SendGrid、Amazon SES 等）直接跳过，避免把个人邮箱显示成品牌。
- 域名映射只保留注册域，解析时再逐级匹配父域；`accounts.google.com -> google.com`、
  `support.apple.com -> apple.com` 不会再被子域产品页误配。
- SVG 在服务端过 XML token 清洗：删除 `script`、`foreignObject`、`iframe`、`object`、
  `embed`、`on*` 事件属性和外部 `href`，并附带
  `CSP: default-src 'none'; style-src 'unsafe-inline'; sandbox`、`nosniff`。
- 返回 `ETag` + 30 天 immutable 缓存；未命中和免费邮箱返回 404，前端不额外请求。

## 更新映射表

映射生成脚本需要 LogoHub 的 `index.csv`、`llms-full.txt` 和解压后的 SVG 目录：

```bash
python3 scripts/build-sender-logo-map.py \
  --index /path/to/logohub/index.csv \
  --llms /path/to/logohub/llms-full.txt \
  --assets logos \
  --out apps/api/internal/app/sender_logo_map.json
```

脚本会丢弃没有本地文件的 slug，并给 GitHub、Google、Microsoft、腾讯云、DMIT、
Gate、AdsPower、Ciallo 等大牌做手工覆盖。新增品牌时优先改脚本里的
`MANUAL_DOMAINS` / `MANUAL_NAMES`，不要手改生成的 JSON。

## 同步图标

运行机（当前 US-搬瓦工 /opt/lanqin-email）本地已有 `logos/`；生产容器通过 compose 挂载该目录。后台「设置 → 基础 → 品牌图标库 → 从 GitHub 下载并应用」会把压缩包解到该目录，因此挂载必须可写，不能加 `:ro`：

```yaml
volumes:
  - ./logos:/app/logos
environment:
  LANQIN_SENDER_LOGO_DIR: /app/logos
```

部署新机器时把 `logos/` 放到 compose 同级目录即可，不需要打进镜像：

```bash
# 目标机有 rsync 时
rsync -a --delete logos/ user@host:/opt/lanqin-email/logos/

# BWG 生产机没有 rsync（2026-12-01 实测），用 tar 流
tar -C logos -cf - . | gzip -1 | \
  sshpass -e ssh ... 'tar -xzf - -C /opt/lanqin-email/logos'
```

## 验证

```bash
cd apps/api
go test ./internal/app -run 'TestResolveSenderLogoSlug|TestSanitizeSenderLogoSVG' -count=1

cd ../web
pnpm run check

# 浏览器 fixture（列表 28px / 详情 40px / 移动端 28px）
PLAYWRIGHT_MODULE=... CHROMIUM_PATH=... BASE_URL=http://127.0.0.1:18099 \
  node /root/.hermes/cache/scratch/verify-account-order-feedback.cjs
```

2026-12-01 Bero 实测：Go 定向用例通过，`pnpm run check` rc=0，Playwright 12/12；
临时 API 对 Microsoft、Google、GitHub、Apple 子域、腾讯云、DMIT、AdsPower、Gate
返回 200，免费邮箱 Gmail 返回 404。
