<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/readme/cover-dark.svg">
    <img src="docs/readme/cover.svg" width="100%" alt="LapisMail">
  </picture>
</p>

<p align="center">
  <strong>自建域名邮箱</strong><br>
  网页客户端、管理后台与开放 API 一体化提供
</p>

<p align="center">
  <a href="#快速开始"><strong>快速开始</strong></a> · <a href="#部署与运维">部署运维</a> · <a href="docs/backup.md">备份指南</a> · <a href="docs/API.md">API</a> · <a href="https://github.com/AL-XJH/blue-mail/releases/latest">发布页</a>
</p>

<p align="center">
  <a href="https://github.com/AL-XJH/blue-mail/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/AL-XJH/blue-mail"></a>
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/License-GPLv3-blue.svg"></a>
</p>

<p align="center">
  <img alt="Go" src="https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go">
  <img alt="React" src="https://img.shields.io/badge/React-19.3.1-61DAFB?logo=react">
  <img alt="TypeScript" src="https://img.shields.io/badge/TypeScript-7.1.2-3178C6?logo=typescript">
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
      <img src="docs/readme/webmail.png" width="100%" alt="LapisMail 网页邮箱，左侧切换文件夹，中间查看收件箱，右侧阅读正文和下载附件">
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

LapisMail 适合部署在一台干净的 Linux 服务器上。首次安装不需要准备域名，先用服务器地址登录，之后再在后台完成域名和证书配置。

### 一键安装

确认服务器已经安装 Docker。没有安装时，脚本会在交互过程中提示你完成安装。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
```

安装过程会询问邮箱访问地址和管理员邮箱。根据终端提示完成设置即可。

### 安装完成后

1. **保存登录信息**　安装结束时，终端会显示网页地址、管理员账号和初始密码。请立即复制并妥善保存初始密码，关闭终端后系统不会再次显示它。
2. **登录网页邮箱**　用浏览器打开安装程序显示的地址，使用管理员账号登录。首次登录后，建议马上修改初始密码。
3. **配置域名和证书**　进入管理后台的「域名证书」页面，添加你的域名，然后上传证书或申请 Let's Encrypt 证书。页面会告诉你需要添加哪些 DNS 记录。
4. **验证邮件收发**　按照「域名管理」页面的提示配置 MX、SPF、DKIM 和 DMARC。配置完成后，点击页面上的检测按钮，再与其他邮箱互发邮件确认结果。

> **第一次使用建议**　如果暂时没有域名，可以先通过服务器 IP 登录并熟悉界面。正式对公网开放前，请先启用 HTTPS。需要与外部邮件服务器直接收发时，还要确认服务器提供商允许 TCP 25 端口通信。

<details>
<summary><strong>端口与证书</strong>　部署前需要了解的网络设置</summary>

| 用途 | 默认 TCP 端口 |
| --- | --- |
| 网页邮箱、管理后台与 API | `80`、`443` |
| 邮件服务器之间的投递 | `25` |
| 邮件客户端发信 | `465`、`587` |
| 邮件客户端收信 | `993` IMAP、`995` POP3 |

安装器会检查宿主机的 TCP 端口。如果 `80` 或 `443` 已被占用，会分别从 `8080–8179` 和 `8443–8542` 选取可用端口。请按安装结果显示的地址访问，并按需放行实际使用的端口。即使宿主机选中了 `8080`，流量也会转到容器的网页入口 `80`。容器内的 API 和 DNS 服务无需单独发布。

申请 Let's Encrypt 证书时，HTTP-01 方式要求域名已经解析到这台服务器，并且公网可以访问 `80` 端口。需要通配符证书，或无法开放 `80` 端口时，可以使用 DNS-01。系统支持 Cloudflare、阿里云 DNS 和腾讯云 DNSPod。

</details>

<details>
<summary><strong>自定义安装</strong>　指定版本、修改端口或进行自动化部署</summary>

安装器默认将 LapisMail 放在 `/opt/blue-mail`。需要脚本化部署时，可以把配置项放在命令前面传给安装脚本。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | \
  BLUE_MAIL_HOSTNAME=mail.example.com \
  BLUE_MAIL_PUBLIC_BASE_URL=https://mail.example.com \
  BLUE_MAIL_ADMIN_EMAIL=admin@example.com \
  BLUE_MAIL_ADMIN_PASSWORD="${BLUE_MAIL_ADMIN_PASSWORD:?请先设置管理员密码}" \
  bash
```

| 配置项 | 作用 |
| --- | --- |
| `BLUE_MAIL_DIR` | 安装目录，默认 `/opt/blue-mail` |
| `BLUE_MAIL_VERSION` | 指定安装版本，默认使用脚本内的版本 |
| `BLUE_MAIL_HTTP_PORT` / `BLUE_MAIL_HTTPS_PORT` | 网页使用的端口，默认 `80` 和 `443` |
| `BLUE_MAIL_HOSTNAME` | 邮件服务使用的域名 |
| `BLUE_MAIL_PUBLIC_BASE_URL` | 用户在浏览器中访问的完整地址 |

</details>

## 功能一览

| 场景 | 你可以使用 |
| --- | --- |
| **日常收信** | 用文件夹和标签整理邮件，一键复制验证码，直接查看邮件中的图片。在手机上支持侧滑返回，也可以使用紧凑模式和键盘操作。 |
| **多邮箱管理** | 接入 Gmail、Outlook 和其他 IMAP 邮箱，按需选择本地保存副本或直接连接远端邮箱。多个自建域名也可以[统一收进一个邮箱](docs/DOMAIN_COLLECTION.md)。 |
| **垃圾邮件过滤** | 自动识别可疑邮件，并通过发件人白名单和黑名单调整过滤结果。 |
| **写信与投递** | 自动保存草稿和已发送邮件，支持附件、密送和外部 SMTP。通过投递记录或签名 Webhook 了解邮件状态。 |
| **应用集成** | 通过[开放 API](docs/API.md)收发邮件、管理域名和邮箱，为不同应用分配独立权限，并避免重复发送。 |

<details>
<summary><strong>邮件处理方式</strong>　从接收、阅读到发送</summary>

- **接收邮件**　系统接收邮件后会进行垃圾邮件检查，再保存到邮箱中并同步到网页端。
- **安全阅读**　网页端会清理邮件中的危险内容，并在隔离环境中显示正文。邮件里的内嵌图片可以正常查看。
- **发送邮件**　系统会先保存已发送副本，再向收件人投递。多域名收件人会分别处理，避免一封邮件影响另一封的投递。
- **开放接口**　`/api/open/v1` 提供带权限控制的 API。完整接口定义见 [OpenAPI 文档](docs/openapi.json)。

</details>

## 部署与运维

### 升级与回滚

升级前请先备份邮件和数据。安装器会自动保留配置文件，但不会替你备份全部邮件。

使用安装脚本部署的实例，可以运行下面的命令升级。脚本会保留现有设置，下载新版本并重新启动服务。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash -s -- upgrade
```

- **升级到指定版本**　在 `upgrade` 后加版本号，例如 `upgrade v1.1.52`。
- **使用自定义安装目录**　执行升级时，同时传入原来的 `BLUE_MAIL_DIR`。
- **手动切换版本**　修改安装目录中的 `BLUE_MAIL_IMAGE`，然后运行 `docker compose pull && docker compose up -d`。
- **回滚版本**　把 `BLUE_MAIL_IMAGE` 改回升级前的镜像版本，再运行 `docker compose up -d`。切换版本不会回退已经写入数据库的数据。

升级会沿用已选端口。升级完成后，用汇总显示的地址登录，确认邮箱、域名和邮件收发都正常，再删除旧版本的临时文件。需要恢复默认端口或处理启动失败时，参见[端口与配置回退](deploy/README.md#端口与配置回退)。

### 备份与恢复

邮件、附件、账号配置和密钥都保存在服务器上。正式使用前请设置定期备份，并把备份复制到另一台安全的主机。

LapisMail 提供两种备份方式，按你的恢复目标选择即可。

#### 加密备份与远端存储

推荐使用[加密备份命令行指南](docs/backup.md)。它支持创建 SQLite 在线快照，将备份上传到 S3、WebDAV 或 Google Drive，再回读校验并解包到隔离目录，适合定期备份和恢复演练。备份地点的配置格式见[示例文件](docs/backup-destinations.example.json)。

在线快照不包含部署密钥、Postfix 队列，也不包含尚未同步到本机的远端 IMAP 邮件。需要整机恢复时，还要另外保管部署配置和密钥。

#### 宿主机完整恢复集

如果需要迁移整台服务器，请使用[Docker 部署指南中的完整备份流程](deploy/README.md#备份与恢复宿主-cron-完整恢复集)。它会收集 Compose 配置、证书、DKIM 私钥、Maildir 和运行数据，适合在新主机上重建完整实例。该流程与加密备份命令行工具使用不同的备份格式，不能混用。

下面的命令会保留最近 14 天的备份。备份内容包含敏感配置，请在传输或长期保存前加密备份目录。

```bash
APP_DIR=/opt/blue-mail CONTAINER=blue-mail-blue-mail-1 \
  BACKUP_DIR=/root/blue-mail-backups KEEP_DAYS=14 /usr/local/bin/blue-mail-backup
```

恢复到新服务器时，请使用新的安装目录，并按照[恢复指南](deploy/README.md#丢主机后恢复到新目录)操作。确认新实例运行正常后，再处理旧服务器上的数据。

<details>
<summary><strong>手动部署</strong>　自己管理 Docker Compose 配置</summary>

如果希望自己维护配置文件，可以直接使用仓库中的 Compose 文件。

```bash
git clone https://github.com/AL-XJH/blue-mail.git
cd blue-mail/deploy
cp .env.example .env
chmod 600 .env
```

编辑 `deploy/.env`，至少设置管理员邮箱、管理员密码和网页访问地址。其他密钥请参考[配置模板](deploy/.env.example)分别设置。需要在后台保存证书时，还必须配置 `BLUE_MAIL_NOTIFICATION_SECRET_KEY`。

```bash
docker compose pull
docker compose up -d
docker compose ps
```

当容器状态显示为运行中时，用浏览器打开 `BLUE_MAIL_PUBLIC_BASE_URL` 对应的地址即可。

</details>

<details>
<summary><strong>安全配置</strong>　部署后建议完成的设置</summary>

- 首次登录后修改管理员密码，并限制 `.env`、数据库、Maildir、DKIM 私钥和备份目录的访问权限。
- 生产环境建议启用磁盘加密，并把备份保存在独立主机。
- `/auth-policy` 使用 `/data/auth-policy-secret` 中的密钥。也可以通过 `BLUE_MAIL_AUTH_POLICY_SECRET` 或 `BLUE_MAIL_AUTH_POLICY_SECRET_FILE` 指定密钥。
- 配置 `BLUE_MAIL_NOTIFICATION_SECRET_KEY` 后，新创建的 TOTP 双重验证种子会加密保存。请单独备份这个密钥，丢失或更换它会使已经加密的种子无法读取。

</details>

## 本地开发

本节面向需要修改代码或参与开发的人员。准备好 Go、Node.js 和 pnpm 后，在仓库根目录打开两个终端。

**终端一 · 启动 API 服务**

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

**终端二 · 启动网页端**

```bash
cd apps/web
pnpm install --frozen-lockfile
pnpm run dev
```

打开 [http://localhost:5173](http://localhost:5173) 查看网页端。API 服务运行在 `8080` 端口。本地开发使用 HTTP 时，需要保留 `BLUE_MAIL_ALLOW_INSECURE_HTTP=true`。如果登录失败，请确认 `BLUE_MAIL_PUBLIC_BASE_URL` 与浏览器地址完全一致。

<details>
<summary><strong>提交前检查</strong>　运行项目的质量检查</summary>

```bash
cd apps/web
pnpm install --frozen-lockfile
pnpm run check
```

```bash
cd apps/api
gofmt -l .
go build ./... && go vet ./...
TZ=UTC go test ./... -count=1
```

构建镜像后，再确认 Nginx、Postfix 和 Dovecot 的配置检查全部通过。

```bash
docker build -f deploy/all-in-one/Dockerfile -t blue-mail:test .
```

</details>

## 文档

| 主题 | 相关指南 |
| --- | --- |
| 安装与维护 | [Docker 部署](deploy/README.md) · [Debian 原生部署](docs/native-deployment.md) |
| 备份与恢复 | [加密备份指南](docs/backup.md) · [备份地点示例](docs/backup-destinations.example.json) · [维护计划示例](deploy/maintenance-plan.example.json) |
| 邮箱管理 | [跨域统一收件](docs/DOMAIN_COLLECTION.md) · [发件人品牌图标](docs/sender-avatars.md) |
| API 与接口 | [API 使用指南](docs/API.md) · [OpenAPI 规范](docs/openapi.json) |
| 开发与发布 | [镜像构建与发布](docs/docker-release-build.md) · [前端组件规则](apps/web/SHADCN_RULES.md) · [Web 脚本说明](apps/web/scripts/README.md) |

## 许可与致谢

LapisMail 派生自 [LanQin996/LanQin-Email](https://github.com/LanQin996/LanQin-Email)，原项目版权归 LanQin996 所有。本仓库的修改同样按 [GNU GPL v3 only](LICENSE) 发布。第三方组件保留各自的许可证与版权声明。

<p align="center">
  <a href="#快速开始">快速开始 ↑</a>　·　<a href="assets/brand/blue-mail-logo.svg">查看 LapisMail 标志</a>
</p>











