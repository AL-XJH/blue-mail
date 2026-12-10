# Blue Mail

[![CI](https://github.com/AL-XJH/blue-mail/actions/workflows/ci.yml/badge.svg)](https://github.com/AL-XJH/blue-mail/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/AL-XJH/blue-mail)](https://github.com/AL-XJH/blue-mail/releases/latest)
[![License](https://img.shields.io/badge/License-GPLv3-blue.svg)](./LICENSE)
![Go](https://img.shields.io/badge/Go-1.27.4-00ADD8?logo=go)
![React](https://img.shields.io/badge/React-19.3.1-61DAFB?logo=react)
![TypeScript](https://img.shields.io/badge/TypeScript-6.0.2-3178C6?logo=typescript)
![SQLite](https://img.shields.io/badge/SQLite-003B57?logo=sqlite)
![Docker](https://img.shields.io/badge/Docker-2496ED?logo=docker)
![Postfix](https://img.shields.io/badge/Postfix-5E3C2B?logo=maildotru)
![Dovecot](https://img.shields.io/badge/Dovecot-4B8BBE)
![Rspamd](https://img.shields.io/badge/Rspamd-FFD045)

个人自建邮箱：网页客户端 + 管理后台 + 开放 API，单容器可完整跑起来（Web、API、Postfix、Dovecot、Rspamd、Redis、Unbound 递归 DNS 全在一个镜像里）。

- 前端：React 19 + TypeScript + Vite + Tailwind 4 + shadcn/ui + React Query + Tiptap
- 后端：Go + SQLite（单二进制，无外部数据库依赖）
- 部署：`deploy/all-in-one` 单容器镜像，或 `deploy/docker-compose*.yml` 拆分部署

## 功能

**收信与反垃圾**：Postfix 收信 → Rspamd 评分 → Dovecot 写 Maildir → API worker 同步进 SQLite。阈值以上直接进垃圾箱；发件人白名单 / 黑名单；验证码识别 chip 一键复制；HTML 邮件经 DOMPurify 消毒后进无脚本 sandbox iframe。

**阅读**：`cid:` 内嵌图直接显示；回复优先用 `Reply-To`；草稿与已发送副本保留 Bcc，对外邮件不泄露密送头；侧滑返回、紧凑模式键盘操作。

**写信与投递**：构造 MIME 后写 Sent 再提交 Postfix 或外部 SMTP；混合收件人按域拆分（本域直投 + 外域入队，两部分都成功才算成功）；`Idempotency-Key` 防重发；投递状态可查 delivery events 或签名 webhook。

**外部邮箱**：可挂 Gmail / Outlook / 普通 IMAP，本地镜像与远端直连二选一。

**开放 API**：`/api/open/v1`，带 scope 的 API Token（`*` 仅限管理员签发）。契约见 [`docs/API.md`](./docs/API.md) 与 [`docs/openapi.json`](./docs/openapi.json)。

## 一键安装

干净 Linux 主机，root 执行：

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
```

脚本会检查/安装 Docker、生成 `.env` 与各类密钥、拉取发布镜像、启动并等到 `/readyz` 通过，
最后打印访问地址与管理员账号密码。默认装到 `/opt/blue-mail`。

非交互示例：

```bash
BLUE_MAIL_HOSTNAME=mail.example.com \
BLUE_MAIL_ADMIN_EMAIL=admin@example.com \
BLUE_MAIL_ADMIN_PASSWORD='改成你的强密码' \
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
```

## 本地开发

```bash
# 前端
pnpm install
pnpm --dir apps/web dev          # http://localhost:5173

# 后端
cd apps/api
BLUE_MAIL_ADDR=:8080 \
BLUE_MAIL_DB_PATH=/tmp/bluemail/blue-mail.db \
BLUE_MAIL_DATA_DIR=/tmp/bluemail \
BLUE_MAIL_ADMIN_EMAIL=admin@local.test \
BLUE_MAIL_ADMIN_PASSWORD='DevPassword123!' \
BLUE_MAIL_PUBLIC_HOSTNAME=localhost \
BLUE_MAIL_PUBLIC_BASE_URL=http://localhost:5173 \
BLUE_MAIL_ALLOW_INSECURE_HTTP=true \
go run ./cmd/server            # 健康检查 GET /healthz，就绪 GET /readyz

# 或者整栈进容器
make dev-up                     # Web 5173 / API 8080
```

`BLUE_MAIL_PUBLIC_BASE_URL` 必须和浏览器实际访问的 Origin 一致，否则登录会被跨站防护拒掉（403）。本地 http 需同时开 `BLUE_MAIL_ALLOW_INSECURE_HTTP=true`。

## 门禁

```bash
# 前端：shadcn 结构检查 → eslint --max-warnings 0 → prettier --check → tsc + vite build
pnpm --dir apps/web run check

# 后端
cd apps/api && gofmt -l . && go build ./... && go vet ./... && TZ=UTC go test ./... -count=1
```

与 `.github/workflows/ci.yml` 相同。提交前全绿；规则细节见 [`AGENTS.md`](./AGENTS.md)。

## 部署

```bash
# 单容器
cp deploy/.env.example .env      # 填域名、管理员、TLS 证书路径
docker compose -f deploy/docker-compose.yml up -d
curl -sk https://<你的域名>/readyz
```

关键环境变量：`BLUE_MAIL_PUBLIC_HOSTNAME`、`BLUE_MAIL_PUBLIC_BASE_URL`、`BLUE_MAIL_ADMIN_EMAIL`、`BLUE_MAIL_ADMIN_PASSWORD`、`BLUE_MAIL_TLS_CERT_FILE` / `BLUE_MAIL_TLS_KEY_FILE`、`BLUE_MAIL_DATA_DIR`（默认 `/data`）。

对外只开 80/443、25、465、587、993、995；8080 与 DNS 端口留在容器内部。第三方客户端走 SMTP 465/587、IMAP 993、POP3 995，证书须匹配 `BLUE_MAIL_PUBLIC_HOSTNAME`。

备份与恢复、原生机部署、镜像构建分别见 [`deploy/README.md`](./deploy/README.md)、[`docs/native-deployment.md`](./docs/native-deployment.md)、[`docs/docker-release-build.md`](./docs/docker-release-build.md)。

## 运维要点

- 备份包含 SQLite 一致快照、`.env`、DKIM 私钥、Maildir、附件和 TOTP 种子，默认落 `/root/blue-mail-backups/<时间戳>/`，保留 14 天。
- 恢复前先停容器，并删掉 `data/blue-mail.db-wal` / `data/blue-mail.db-shm`，否则旧 WAL 会回放到恢复的库上。
- `/auth-policy` 用 `/data/auth-policy-secret` 共享密钥，secret 为空直接拒绝。
- 生产必须改掉默认管理员密码；`.env`、SQLite、Maildir、DKIM 私钥只给必要用户读权限。

## 文档

- [`docs/API.md`](./docs/API.md)、[`docs/openapi.json`](./docs/openapi.json)：开放 API
- [`docs/decisions.md`](./docs/decisions.md)：产品与技术决策（含明确不做的项）
- [`docs/audit/`](./docs/audit/)：缺陷审计记录与缺陷总表
- [`docs/native-deployment.md`](./docs/native-deployment.md)、[`docs/docker-release-build.md`](./docs/docker-release-build.md)：部署

## 许可

代码派生自 GPLv3 项目 BlueMail，按 [GNU GPL v3 only](./LICENSE) 发布；第三方组件保留各自许可证与版权声明。
