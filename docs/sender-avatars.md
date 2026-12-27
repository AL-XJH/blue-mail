# 发件人品牌图标

邮件列表和阅读页的发件人头像支持本地品牌图标。浏览器只请求本服务的
`/api/mail/sender-avatar`，不会向 Gmail、Google、Microsoft 或任何 CDN 发请求。

## 请求链路

```
发件人地址 -> domain / name
           -> sender_logo_map.json（仅域名为空时按名称查找）
           -> logos/<slug>.svg|png|ico
           -> 同源返回（SVG 清洗 + CSP + ETag）
           -> <img>；无命中则前端首字母头像
```

- `apps/api/internal/app/sender_logo_map.json`：随 API 编译嵌入。修改映射需重新构建、部署 API，下载图标包只更新文件。
- `apps/api/internal/app/sender_avatar.go`：`GET /api/mail/sender-avatar?domain=&name=`，
  需要 `mail.access` + `mail.read`。
- `apps/web/src/components/sender-avatar.tsx`：列表 28px、详情 40px；图片加载失败或
  品牌未知时回退到 `accountInitial`。
- `apps/web/src/lib/sender-avatars.ts`：设置页「显示发件人图标」开关（默认开，按浏览器保存）。

## 数据与安全

- 按域名逐级尝试父域。免费邮箱、未知域名、非法输入或缺少可用文件返回 404，不能靠显示名覆盖已提供的域名。`domain` 最长 253 字节，`name` 最长 256 字节。
- Web 有域名才发请求。失败的 URL 在当前页面内跨组件记忆，更新图标后可刷新页面重试。
- SVG 在服务端过 XML token 清洗：删除 `script`、`foreignObject`、`iframe`、`object`、
  `embed`、`on*` 事件属性和外部 `href`，并附带
  `CSP: default-src 'none'; style-src 'unsafe-inline'; sandbox`、`nosniff`。
- SVG 不可用时继续尝试 PNG、ICO。API 设置 `Cross-Origin-Resource-Policy: same-origin`、`Cache-Control: private, no-cache` 和 `ETag`，条件请求可返回 304。一体化 Nginx 对 API 另加 `no-store`。

## 更新映射表

映射生成脚本需要 LogoHub 的 `index.csv`、`llms-full.txt` 和解压后的 SVG 目录：

```bash
python3 scripts/build-sender-logo-map.py \
  --index /path/to/logohub/index.csv \
  --llms /path/to/logohub/llms-full.txt \
  --assets logos \
  --out /tmp/blue-mail-base-map.json
```

上面仅生成基础表。额外来源可用 `scripts/fetch-sender-favicons.py`（`--domains --assets --out-json`）和 `scripts/fetch-logotyp-logos.py`（`--out`）采集。用 `scripts/merge-sender-logo-sources.py` 的 `--base-map --assets --out --favicons-json --logotyp-json` 指定输入和输出，先检查合并结果，再决定是否加 `--apply`。不要直接用基础表覆盖现有映射。

## 同步图标

Compose 将 `./logos` 可写挂载到 `/app/logos`，并设置 `BLUE_MAIL_SENDER_LOGO_DIR=/app/logos`。原生部署默认使用数据目录下的 `logos/`。后台「设置 → 基础 → 品牌图标库」可下载并应用图标包。

- `GET /api/admin/settings/sender-logos` 需要 `admin.settings.view`，返回 `dir/source/installed/files`。
- `POST /api/admin/settings/sender-logos` 需要 `admin.settings.update`。默认从 GitHub 主分支读取[清单](../assets/logos/manifest.json)，可用 `BLUE_MAIL_LOGO_MANIFEST_URL` 指定清单。图标包下载限制在允许的 GitHub HTTPS 主机，校验 SHA-256、文件数和大小（压缩 128 MiB，解包 512 MiB）。应用会清理旧图标并写入 `.pack.json`，请单独备份自定义图标。
- 成功返回 `ok/version/files/bytes/durationMs`。并发更新返回 409，下载失败 502，应用失败 500。

## 验证

```bash
cd apps/api
go test ./internal/app -run 'TestResolveSenderLogoSlug|TestSanitizeSenderLogoSVG|TestApplyLogoPack' -count=1

cd ../web
pnpm run check
```
