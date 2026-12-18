<div align="center">

<img src="assets/brand/blue-mail-logo.svg" width="96" alt="Blue Mail logo">

<h1>Blue Mail</h1>

个人自建邮箱：网页客户端、管理后台和开放 API。单个容器内含 Web、Postfix、Dovecot、Rspamd、Redis 与 Unbound 递归 DNS。

<a href="https://github.com/AL-XJH/blue-mail/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/AL-XJH/blue-mail/actions/workflows/ci.yml/badge.svg"></a>
<a href="https://github.com/AL-XJH/blue-mail/releases/latest"><img alt="Release" src="https://img.shields.io/github/v/release/AL-XJH/blue-mail"></a>
<a href="./LICENSE"><img alt="License" src="https://img.shields.io/badge/License-GPLv3-blue.svg"></a>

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

</div>

## 界面预览

<table>
<tr>
<td align="center"><img src="docs/screenshots/webmail-inbox.png" width="480" alt="收件箱：未读邮件加粗并带蓝点，已读邮件保持常规字重"><br>收件箱：未读与已读混排</td>
<td align="center"><img src="docs/screenshots/webmail-detail.png" width="480" alt="邮件详情：正文与附件"><br>邮件详情与附件</td>
</tr>
<tr>
<td align="center"><img src="docs/screenshots/webmail-folder.png" width="480" alt="自定义文件夹：财务"><br>自定义文件夹</td>
<td align="center"><img src="docs/screenshots/webmail-label.png" width="480" alt="标签筛选：重要"><br>标签筛选</td>
</tr>
<tr>
<td align="center"><img src="docs/screenshots/webmail-external-settings.png" width="480" alt="个人设置中的外部 IMAP 接入"><br>外部 IMAP 接入（个人设置 · 邮箱管理）</td>
<td align="center"><img src="docs/screenshots/admin-overview.png" width="480" alt="管理后台概览"><br>管理后台概览</td>
</tr>
</table>

截图由预览实例生成，数据为示例邮件，域名为保留的 `.test`。

## 功能

**收信与反垃圾**：Postfix 收信，Rspamd 评分，Dovecot 写入 Maildir，API worker 同步到 SQLite。超过阈值的邮件直接进垃圾箱。支持发件人白名单与黑名单。验证码识别结果可一键复制。HTML 邮件先经 DOMPurify 消毒，再放进无脚本的 sandbox iframe 显示。

**阅读**：`cid:` 内嵌图直接显示。回复优先使用 `Reply-To`。草稿与已发送副本保留 Bcc，对外发出的邮件不泄露密送头。支持侧滑返回与紧凑模式键盘操作。

**写信与投递**：先构造 MIME 并写入 Sent，再提交给 Postfix 或外部 SMTP。混合收件人按域拆分：本域直投，外域入队，两部分都成功才算发送成功。`Idempotency-Key` 防止重复发送。投递状态可通过 delivery events 查询，或接收签名 webhook。

**外部邮箱**：可接入 Gmail、Outlook 或普通 IMAP 邮箱，本地镜像与远端直连二选一。

**开放 API**：路径 `/api/open/v1`。API Token 带 scope，`*` 仅管理员可签发。契约见 [docs/API.md](docs/API.md) 与 [docs/openapi.json](docs/openapi.json)。

## 快速安装

要求：干净的 Linux 主机，以 root 执行。域名不是必填——装完先用 `http://<服务器IP>` 访问并登录，域名与证书在后台 `/admin` 的「域名证书」里配置。对外需放行 80、443、25、465、587、993、995。签好证书后网页与邮件端口共用同一份 TLS 证书，不用再单独配置。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
```

安装器会安装缺失的 Docker，生成 `.env`（权限 600）和各类密钥，拉取镜像，等待 `/readyz` 通过，最后打印访问地址与管理员账号密码。默认安装到 `/opt/blue-mail`。

非交互安装时，把变量放在 `bash` 前面，让它们进入安装脚本的环境：

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | \
  BLUE_MAIL_HOSTNAME=mail.example.com \
  BLUE_MAIL_ADMIN_EMAIL=admin@example.com \
  BLUE_MAIL_ADMIN_PASSWORD='改成你的强密码' \
  bash
```

可选变量：`BLUE_MAIL_DIR`（安装目录）、`BLUE_MAIL_VERSION`（默认脚本内置版本）、`BLUE_MAIL_HTTP_PORT`（默认 80）、`BLUE_MAIL_HTTPS_PORT`（默认 443）、`BLUE_MAIL_PUBLIC_HOSTNAME`（可选，配好域名后填写）。宿主 80/443 被别的服务占用时改这两个端口，脚本会生成 override 覆盖端口映射。

## 升级

重复跑安装脚本就是升级：保留 `.env`，自动把 `.env`、`docker-compose*.yml` 备份到 `~/blue-mail-backup-<时间>`，下载目标版本的 compose，拉新镜像并重建容器，最后等 `/readyz` 通过。直接带 `upgrade` 子命令即可，版本号不填则用脚本内置的最新版本：

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash -s -- upgrade
# 指定版本
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash -s -- upgrade v1.1.13
```

也可以手动改 `.env` 里的 `BLUE_MAIL_IMAGE=ghcr.io/al-xjh/blue-mail:<版本>` 后执行 `docker compose pull && docker compose up -d`。回滚就是把 `BLUE_MAIL_IMAGE` 改回旧版本再 `up -d`。

## 手动部署（Docker Compose）

```bash
git clone https://github.com/AL-XJH/blue-mail.git
cd blue-mail
cp deploy/.env.example deploy/.env      # 填管理员账号与密码；域名与证书可在后台配置
docker compose -f deploy/docker-compose.yml up -d
curl -s http://<服务器IP>/readyz
```

变量文件必须放在 `deploy/.env`。`deploy/docker-compose.yml` 的 `env_file: .env` 按 compose 文件所在目录读取。

关键环境变量：`BLUE_MAIL_ADMIN_EMAIL`、`BLUE_MAIL_ADMIN_PASSWORD`、`BLUE_MAIL_HTTP_PORT`（默认 80）、`BLUE_MAIL_HTTPS_PORT`（默认 443）、`BLUE_MAIL_PUBLIC_BASE_URL`（浏览器访问地址，IP 访问写 `http://<IP>`）、`BLUE_MAIL_DATA_DIR`（默认 `/data`）。

第三方客户端使用 SMTP 465 或 587、IMAP 993、POP3 995；TLS 证书与网页是同一份（`/data/tls/`），在 `/admin` 申请或上传后自动生效，无需重启容器。

## 本地开发

前端：

```bash
cd apps/web
pnpm install --frozen-lockfile
pnpm run dev                            # http://localhost:5173
```

后端：

```bash
cd apps/api
mkdir -p /tmp/bluemail
BLUE_MAIL_ADDR=:8080 \
BLUE_MAIL_DB_PATH=/tmp/bluemail/blue-mail.db \
BLUE_MAIL_DATA_DIR=/tmp/bluemail \
BLUE_MAIL_ADMIN_EMAIL=admin@local.test \
BLUE_MAIL_ADMIN_PASSWORD='DevPassword123!' \
BLUE_MAIL_PUBLIC_HOSTNAME=localhost \
BLUE_MAIL_PUBLIC_BASE_URL=http://localhost:5173 \
BLUE_MAIL_ALLOW_INSECURE_HTTP=true \
go run ./cmd/server
```

后端端口 8080 提供 `GET /healthz` 与 `GET /readyz`。

整栈容器：`make dev-up` 启动后，Web 在 http://localhost:5173，API 在 http://localhost:8080。`docker-compose.dev.yml` 另外提供开发用的 SMTP（1025）与 Web UI（8025）。`make dev-down` 停止环境。

`BLUE_MAIL_PUBLIC_BASE_URL` 必须与浏览器访问的 Origin 一致，否则登录会被跨站防护拒绝（403）。本地 http 需设置 `BLUE_MAIL_ALLOW_INSECURE_HTTP=true`。

## 门禁

提交前门禁需全部通过，细则见 [AGENTS.md](AGENTS.md)。CI（`.github/workflows/ci.yml`）执行同一套检查。

```bash
# 前端
cd apps/web && pnpm install --frozen-lockfile && pnpm run check

# 后端
cd apps/api
gofmt -l .                              # 无输出为通过
go build ./... && go vet ./...
TZ=UTC go test ./... -count=1

# 镜像（在仓库根目录执行）
docker build -f deploy/all-in-one/Dockerfile -t blue-mail:test .
```

镜像门禁还要求容器内 `nginx -t`、`postfix check` 和 `doveconf -n` 全部通过。

## 运维要点

- 备份：`BACKUP_DIR=/root/blue-mail-backups KEEP_DAYS=14 /usr/local/bin/blue-mail-backup`，默认保留 14 天。备份集合包含明文密钥与全部邮件，应整体复制到受保护的异机位置。同机副本无法防御宿主磁盘丢失。
- 恢复：恢复到一个新目录，不覆盖旧目录。步骤见 [deploy/README.md](deploy/README.md) 的「丢主机后恢复到新目录」。
- `/auth-policy` 共享密钥默认读取 `/data/auth-policy-secret`，可用 `BLUE_MAIL_AUTH_POLICY_SECRET` 或 `BLUE_MAIL_AUTH_POLICY_SECRET_FILE` 覆盖。密钥为空时，SMTP 提交与 IMAP 认证全部拒绝（fail-closed）。
- 对外默认开放 80、443（Web 与 ACME 验证）、25、465、587、993、995。8080 与 DNS 端口留在容器内部。
- 域名与证书：后台 `/admin` 的「域名证书」页配置。自动签发支持 HTTP-01（80 端口文件验证，无需 DNS 凭据）与 DNS-01（Cloudflare、阿里云、DNSPod），证书同时用于网页、SMTP、IMAP、POP3；换证书后 nginx 与邮件服务自动 reload，提交端口 465/587 热载新证书。
- 生产环境必须修改默认管理员密码。`.env`、SQLite 数据库、Maildir 与 DKIM 私钥只授予必要用户读权限。
- 已知取舍：DKIM 私钥与 TOTP 种子以明文存储，见 [docs/decisions.md](docs/decisions.md) 的 D9、D10。

## 文档

- [docs/API.md](docs/API.md) 与 [docs/openapi.json](docs/openapi.json)：开放 API
- [docs/DOMAIN_COLLECTION.md](docs/DOMAIN_COLLECTION.md)：统一收件
- [docs/sender-avatars.md](docs/sender-avatars.md)：发件人品牌图标
- [docs/native-deployment.md](docs/native-deployment.md)：原生机部署
- [docs/docker-release-build.md](docs/docker-release-build.md)：镜像构建与发布
- [deploy/README.md](deploy/README.md)：备份与恢复
- [docs/decisions.md](docs/decisions.md)：决策记录，含明确不做的项
- [docs/audit/](docs/audit/)：缺陷审计记录与缺陷总表

## 许可

本仓库派生自 [LanQin996/LanQin-Email](https://github.com/LanQin996/LanQin-Email)。原项目版权归 LanQin996 所有。本仓库的修改同样按 [GNU GPL v3 only](./LICENSE) 发布。第三方组件保留各自的许可证与版权声明。
