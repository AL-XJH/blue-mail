<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/readme/cover-dark.svg">
    <img src="docs/readme/cover.svg" width="100%" alt="Blue Mail">
  </picture>
</p>

<p align="center">
  <strong>用一个 Docker 容器搭建域名邮箱</strong><br>
  自带网页客户端、管理后台和开放 API
</p>

<p align="center">
  <a href="#快速开始"><strong>快速开始</strong></a> · <a href="#部署与运维">部署运维</a> · <a href="docs/API.md">API</a> · <a href="https://github.com/AL-XJH/blue-mail/releases/latest">发布页</a>
</p>

<p align="center">
  <a href="https://github.com/AL-XJH/blue-mail/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/AL-XJH/blue-mail"></a>
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/License-GPLv3-blue.svg"></a>
</p>

<p align="center">
  <img alt="Go" src="https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go">
  <img alt="React" src="https://img.shields.io/badge/React-19.3.1-61DAFB?logo=react">
  <img alt="TypeScript" src="https://img.shields.io/badge/TypeScript-7.0.2-3178C6?logo=typescript">
  <img alt="SQLite" src="https://img.shields.io/badge/SQLite-003B57?logo=sqlite">
  <img alt="Docker" src="https://img.shields.io/badge/Docker-2496ED?logo=docker">
  <img alt="Nginx" src="https://img.shields.io/badge/Nginx-009639?logo=nginx">
  <img alt="Postfix" src="https://img.shields.io/badge/Postfix-5E3C2B">
  <img alt="Dovecot" src="https://img.shields.io/badge/Dovecot-4B8BBE?logo=dovecot">
  <img alt="Rspamd" src="https://img.shields.io/badge/Rspamd-FFD045">
  <img alt="Redis" src="https://img.shields.io/badge/Redis-DC382D?logo=redis">
</p>

<p align="center">
  <a href="docs/screenshots/webmail-detail.png">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="docs/readme/webmail-dark.png">
      <img src="docs/readme/webmail.png" width="100%" alt="Blue Mail 网页邮箱，左侧切换文件夹，中间查看收件箱，右侧阅读正文和下载附件">
    </picture>
  </a>
</p>

<details>
<summary><strong>查看全部截图</strong>　邮箱与后台 · 6 张</summary>

点击图片查看原图。截图来自预览实例，邮件和账号均为示例数据。

| 收件箱 · 已读与未读 | 邮件详情 · 正文与附件 |
| :---: | :---: |
| [![收件箱](docs/screenshots/webmail-inbox.png)](docs/screenshots/webmail-inbox.png) | [![邮件详情](docs/screenshots/webmail-detail.png)](docs/screenshots/webmail-detail.png) |
| **自定义文件夹** | **标签筛选** |
| [![财务文件夹](docs/screenshots/webmail-folder.png)](docs/screenshots/webmail-folder.png) | [![筛选重要邮件](docs/screenshots/webmail-label.png)](docs/screenshots/webmail-label.png) |
| **外部邮箱 · IMAP 接入** | **管理后台 · 系统概览** |
| [![外部邮箱管理](docs/screenshots/webmail-external-settings.png)](docs/screenshots/webmail-external-settings.png) | [![管理后台](docs/screenshots/admin-overview.png)](docs/screenshots/admin-overview.png) |

</details>

## 快速开始

**首次安装无需域名。** 在干净的 Linux 主机上以 root 身份运行[安装脚本](install.sh)。如果还没装 Docker，按提示安装即可。已有 Docker 的主机需提供 Compose v2。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
```

1. **登录邮箱**　按提示填写访问地址和管理员邮箱。等 `/readyz` 检查通过，保存终端显示的访问地址和初始账号。自动生成的密码只显示一次。
2. **绑定域名**　在 `/admin` 的「域名证书」中添加域名，上传证书或开启自动签发。网页和邮件客户端共用这份 TLS 证书。
3. **验证收发**　按「域名管理」里的提示配置 [MX、SPF、DKIM 和 DMARC](deploy/README.md#dns)，点击「检测」，再与站外邮箱互发一封邮件。

> 首次用 `http://<服务器IP>` 登录时，请使用可信网络或安全隧道。对公网开放前先启用 HTTPS。需要与外部邮件服务器直接收发时，确认服务商允许 TCP 25 端口入站和出站。

<details>
<summary><strong>端口与证书</strong>　防火墙放行哪些端口？</summary>

| 用途 | 默认 TCP 端口 |
| --- | --- |
| 网页邮箱、管理后台与 API | `80` HTTP、`443` HTTPS |
| 邮件服务器之间的 SMTP 投递 | `25` |
| 邮件客户端发信 | `465`、`587` |
| 邮件客户端收信 | `993` IMAP、`995` POP3 |

按需开放客户端端口。单容器部署时，Go API 的 `8080` 和内置 DNS 端口留在容器内。

申请 Let's Encrypt 证书时，HTTP-01 要求域名解析到本机且公网可访问 80 端口。需要通配符证书或无法开放 80 时，可改用 DNS-01，支持 Cloudflare、阿里云 DNS 和腾讯云 DNSPod。证书生效后，Nginx 会重新加载配置，邮件服务同步使用新证书。

</details>

<details>
<summary><strong>自定义安装</strong>　更改端口、指定版本或非交互部署</summary>

默认安装到 `/opt/blue-mail`。安装器会生成权限为 `600` 的 `.env`，配置密钥并拉取镜像。使用管道时，把环境变量传给 `bash`。以下示例假设 Docker 和 Compose v2 已经就绪，管理员密码由部署环境提供。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | \
  BLUE_MAIL_HOSTNAME=mail.example.com \
  BLUE_MAIL_PUBLIC_BASE_URL=http://mail.example.com \
  BLUE_MAIL_ADMIN_EMAIL=admin@example.com \
  BLUE_MAIL_ADMIN_PASSWORD="${BLUE_MAIL_ADMIN_PASSWORD:?请先设置管理员密码}" \
  bash
```

| 变量 | 用途 |
| --- | --- |
| `BLUE_MAIL_DIR` | 安装目录，默认 `/opt/blue-mail` |
| `BLUE_MAIL_VERSION` | 目标版本，默认使用脚本内指定的版本 |
| `BLUE_MAIL_HTTP_PORT` / `BLUE_MAIL_HTTPS_PORT` | 宿主机端口，默认 `80` / `443`。修改后脚本生成 Compose 覆盖文件 |
| `BLUE_MAIL_PUBLIC_HOSTNAME` | 对外主机名，安装时优先使用 `BLUE_MAIL_HOSTNAME` |
| `BLUE_MAIL_PUBLIC_BASE_URL` | 浏览器实际使用的地址，需包含协议和非默认端口 |

</details>

## 功能一览

| 场景 | 可以做什么 |
| --- | --- |
| **日常收信** | 用文件夹和标签整理邮件，一键复制验证码，直接查看内嵌图片。在手机上侧滑返回，或在紧凑模式下用键盘操作。 |
| **多邮箱管理** | 接入 Gmail、Outlook 和其他 IMAP 邮箱，选择本地镜像或远端直连。也可以把多个自建域名的来信[统一收进一个邮箱](docs/DOMAIN_COLLECTION.md)。 |
| **垃圾邮件过滤** | 按 Rspamd 评分自动分拣邮件，用发件人白名单和黑名单调整过滤结果。 |
| **写信与投递** | 回复时优先采用 `Reply-To`。草稿和已发送副本保留密送信息，外发邮件移除密送头。通过投递事件或签名 Webhook 跟踪结果。 |
| **应用集成** | 通过 [开放 API](docs/API.md) 收发邮件、管理域名和邮箱。为每个应用分配独立的访问权限，用 `Idempotency-Key` 避免重试时重复发信。 |

<details>
<summary><strong>邮件如何收发？</strong>　单容器内的处理流程</summary>

- **收信**　Postfix 接收邮件，Rspamd 评分，Dovecot 写入 Maildir。Go 后台任务将邮件同步到 SQLite，网页端通过 API 读取。
- **阅读**　网页端先用 DOMPurify 清理 HTML，再把正文放入禁用脚本的沙箱 iframe 中。邮件里的 `cid:` 图片可以直接显示。
- **发信**　系统构造 MIME 邮件并保存已发送副本，随后通过 Postfix 或外部 SMTP 投递。混合收件人按域拆分，本域直投和外域入队均成功后才返回成功。
- **接口**　`/api/open/v1` 使用带权限范围的 API 令牌。只有管理员可以签发 `*` 范围的令牌。接口定义见 [OpenAPI 3.1](docs/openapi.json)。
- **运行环境**　同一镜像还包含 React 网页端、Nginx、Redis 和 Unbound 递归 DNS。

</details>

## 部署与运维

### 升级与回滚

> **升级前请先备份邮件和数据。** 安装器只备份 `.env` 和 Compose 配置文件，保存在当前用户主目录的 `blue-mail-backup-<时间戳>.*` 下。完整备份请按[备份与恢复](#备份与恢复)操作。

使用安装脚本部署的实例，运行下面的命令即可保留现有配置，拉取目标镜像并重建容器。脚本会等待 `/readyz` 检查通过。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash -s -- upgrade
```

- **指定版本**　在 `upgrade` 后加版本号，例如 `upgrade v1.1.52`。自定义安装目录时，记得将原来的 `BLUE_MAIL_DIR` 传给 `bash`。
- **手动升级**　在安装目录的 `.env` 中将 `BLUE_MAIL_IMAGE` 改为 `ghcr.io/al-xjh/blue-mail:<目标版本>`，运行 `docker compose pull && docker compose up -d`。
- **回滚镜像**　确认当前数据与旧版本兼容，再把 `BLUE_MAIL_IMAGE` 改回升级前的值并运行 `docker compose up -d`。切换镜像不会还原数据库。

### 备份与恢复

先按[部署指南](deploy/README.md#安装并手动跑一份)安装备份和恢复脚本。以下示例使用默认安装目录和容器名，备份保留 14 天。

```bash
APP_DIR=/opt/blue-mail CONTAINER=blue-mail-blue-mail-1 \
  BACKUP_DIR=/root/blue-mail-backups KEEP_DAYS=14 /usr/local/bin/blue-mail-backup
```

备份包含全部邮件和明文密钥。校验完成后，将整套备份加密保存到另一台主机。恢复时使用**新目录**，保留原始数据，详见[丢主机后恢复到新目录](deploy/README.md#丢主机后恢复到新目录)。

<details>
<summary><strong>手动部署</strong>　使用 Docker Compose 管理配置</summary>

```bash
git clone https://github.com/AL-XJH/blue-mail.git
cd blue-mail/deploy
cp .env.example .env
chmod 600 .env
```

编辑 `deploy/.env`，设置 `BLUE_MAIL_ADMIN_EMAIL`、`BLUE_MAIL_ADMIN_PASSWORD` 和 `BLUE_MAIL_PUBLIC_BASE_URL`。请替换示例值，并按[配置模板](deploy/.env.example)设置各用途的独立密钥。保存证书需要 `BLUE_MAIL_NOTIFICATION_SECRET_KEY`。容器内的数据目录 `BLUE_MAIL_DATA_DIR` 默认为 `/data`。

在同一个 `deploy/` 目录启动并检查服务。若修改了 HTTP 端口，请同步修改检查地址。

```bash
docker compose pull
docker compose up -d
curl -fsS http://127.0.0.1/readyz
```

</details>

<details>
<summary><strong>安全配置</strong>　管理员密码、认证策略与双重验证</summary>

- 首次登录后更换初始密码。限制 `.env`、SQLite 数据库、Maildir、DKIM 私钥和备份的访问权限，建议启用磁盘加密。
- `/auth-policy` 默认从 `/data/auth-policy-secret` 读取共享密钥。可通过 `BLUE_MAIL_AUTH_POLICY_SECRET` 直接配置，或用 `BLUE_MAIL_AUTH_POLICY_SECRET_FILE` 指定文件。密钥为空时，SMTP 提交和 IMAP 认证都会被拒绝。
- 配置 `BLUE_MAIL_NOTIFICATION_SECRET_KEY` 后，系统会加密新写入的 TOTP 种子。未配置时种子以明文保存，已有明文记录仍可读取。请单独妥善备份该密钥，丢失或更换它会导致已加密的种子无法读取。

</details>

## 本地开发

准备 Go、Node.js 和 pnpm。Go 和 pnpm 版本见 [go.mod](apps/api/go.mod) 和 [package.json](apps/web/package.json)。在仓库根目录打开两个终端，分别启动后端与前端。

**终端一 · Go API（Bash）**

```bash
cd apps/api
mkdir -p /tmp/bluemail
read -rsp '本地管理员密码：' BLUE_MAIL_ADMIN_PASSWORD
echo
export BLUE_MAIL_ADMIN_PASSWORD
BLUE_MAIL_ADDR=:8080 \
BLUE_MAIL_DB_PATH=/tmp/bluemail/blue-mail.db \
BLUE_MAIL_DATA_DIR=/tmp/bluemail \
BLUE_MAIL_ADMIN_EMAIL=admin@local.test \
BLUE_MAIL_PUBLIC_HOSTNAME=localhost \
BLUE_MAIL_PUBLIC_BASE_URL=http://localhost:5173 \
BLUE_MAIL_ALLOW_INSECURE_HTTP=true \
go run ./cmd/server
```

**终端二 · 网页端**

```bash
cd apps/web
pnpm install --frozen-lockfile
pnpm run dev
```

打开 [localhost:5173](http://localhost:5173)。后端在 `8080` 提供 `GET /healthz` 和 `GET /readyz`。若登录返回 `403`，请检查 `BLUE_MAIL_PUBLIC_BASE_URL` 的协议、主机名和端口是否与浏览器地址一致。本地开发服务仅供可信网络使用，使用 HTTP 时需开启 `BLUE_MAIL_ALLOW_INSECURE_HTTP`。

<details>
<summary><strong>提交前检查</strong>　前端、后端与容器镜像</summary>

以下命令分别从仓库根目录执行。

```bash
(cd apps/web && pnpm install --frozen-lockfile && pnpm run check)
```

```bash
cd apps/api
gofmt -l .
go build ./... && go vet ./...
TZ=UTC go test ./... -count=1
```

`gofmt -l .` 应无输出。构建镜像后，在运行中的测试容器内执行 `nginx -t`、`postfix check` 和 `doveconf -n`，确认三项均通过。

```bash
docker build -f deploy/all-in-one/Dockerfile -t blue-mail:test .
```

</details>

## 文档

| 主题 | 相关指南 |
| --- | --- |
| 安装与维护 | [Docker 部署、备份与恢复](deploy/README.md) · [Debian 原生部署](docs/native-deployment.md) |
| 邮箱管理 | [跨域统一收件](docs/DOMAIN_COLLECTION.md) · [发件人品牌图标](docs/sender-avatars.md) |
| 开发与发布 | [API 使用指南](docs/API.md) · [OpenAPI 规范](docs/openapi.json) · [镜像构建与发布](docs/docker-release-build.md) |

## 许可与致谢

Blue Mail 派生自 [LanQin996/LanQin-Email](https://github.com/LanQin996/LanQin-Email)，原项目版权归 LanQin996 所有。本仓库的修改同样按 [GNU GPL v3 only](LICENSE) 发布。第三方组件保留各自的许可证与版权声明。

<p align="center">
  <a href="#快速开始">快速开始 ↑</a>　·　<a href="assets/brand/blue-mail-logo.svg">查看 Blue Mail 标志</a>
</p>

