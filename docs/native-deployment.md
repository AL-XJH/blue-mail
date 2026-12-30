# 非 Docker 完整邮件服务部署（Debian 13 / SQLite）

本指南说明在宿主机运行 Nginx、LapisMail API、Postfix、Dovecot 和 Rspamd，由 systemd 管理。入站链路为 Postfix → Rspamd → Dovecot LMTP → Maildir → API 同步；出站链路为 Webmail 或 API SMTP submission → API 队列 → 本机 Postfix → 收件服务器。

适用范围是**全新、专用的 Debian 13 主机和 SQLite 数据库**，配置基于仓库的 Debian trixie 镜像与 Dovecot 2.4。不要直接覆盖已有邮件服务器、宝塔/Hestia 邮件服务或生产数据库的配置。Ubuntu、旧版 Dovecot、MySQL/PostgreSQL 需要另行适配；外部数据库不能只修改 API 的 DSN，邮件映射和 DKIM 导出也必须同步修改。

本指南已对照仓库实现核查，尚未在真实 Debian 主机完成端到端验收。完成下文验收后再迁移正式 MX。

## 1. 域名、网络和工具

以下示例使用邮件域名 `example.com`、服务器主机名和网页地址 `mail.example.com`，请替换所有示例域名。需要固定公网 IP、可设置 PTR 的服务器、出入站 TCP 25，以及入站 80、443、465、587、993、995。仅使用 IMAP 时可不开放 995。保留 SSH 管理通道；下面不提供覆盖现有防火墙的命令。

- `mail.example.com` 的 A 记录指向服务器；只有 IPv6 路由、端口和 PTR 都可用时才添加 AAAA。
- 邮件主机记录必须使用 DNS-only，不能通过普通 Cloudflare HTTP 代理承载 SMTP/IMAP。
- 云厂商必须允许出入站 25；仅开放安全组不能解除运营商封禁。
- 建议先使用测试域名。正式域名的 MX 在验收通过后切换。

本文命令使用 **Bash**。软件安装、配置写入和服务管理命令以 root 执行；源码构建以普通用户执行。主机可只安装运行依赖，将同一版本的 API 二进制与 Web 静态文件在其他 Linux 构建机生成后上传。

在 Debian 13 安装依赖时，Postfix 安装向导选择 `Internet Site`，系统邮件名称填写 `mail.example.com`：

```bash
apt-get update
apt-get install -y ca-certificates curl gnupg
install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://rspamd.com/apt-stable/gpg.key | gpg --dearmor > /etc/apt/keyrings/rspamd.gpg
echo 'deb [signed-by=/etc/apt/keyrings/rspamd.gpg] https://rspamd.com/apt-stable/ trixie main' > /etc/apt/sources.list.d/rspamd.list
curl -fsSL https://repo.dovecot.org/DOVECOT-REPO-GPG-2.4 | gpg --dearmor > /etc/apt/keyrings/dovecot.gpg
echo 'deb [signed-by=/etc/apt/keyrings/dovecot.gpg] https://repo.dovecot.org/ce-2.4-latest/debian/trixie trixie main' > /etc/apt/sources.list.d/dovecot.list
apt-get update
apt-get install -y git openssl sqlite3 nginx certbot \
  postfix postfix-sqlite dovecot-core dovecot-imapd dovecot-pop3d \
  dovecot-lmtpd dovecot-sqlite dovecot-sieve rspamd dnsutils swaks
sqlite3 :memory: 'CREATE VIRTUAL TABLE test USING fts5(body);'
nginx -V 2>&1 | grep -- --with-http_gzip_static_module
# 配置完成前停止邮件监听，并在云防火墙限制邮件端口。
systemctl stop postfix dovecot rspamd
```

构建工具版本以所检出的源码为准：当前 `apps/api/go.mod` 要求 Go **1.27.5**，`apps/web/package.json` 使用 pnpm **12.29.0**，发布工作流使用 Node **26**。可用 `npm install -g pnpm@12.29.0` 安装 pnpm。Debian 默认的 Go/Node 软件包版本可能不足，请通过官方发行渠道安装并核验下载。运行阶段不需要 Go、Node 或 pnpm。

## 2. 构建同一版本的 API 与 Web

普通用户在源码根目录执行，先检出准备部署的发布 tag 或确定的提交；不要把不同版本的 API、Web 和邮件配置混用：

```bash
git clone https://github.com/AL-XJH/blue-mail.git
cd blue-mail
# 首次构建前：git checkout <发布 tag 或提交>
git rev-parse HEAD
go version
node --version
npm install -g pnpm@12.29.0
pnpm install --frozen-lockfile --filter blue-mail-web...
pnpm --dir apps/web run check
(cd apps/web && node --test scripts/*.test.mjs)
sh apps/web/scripts/precompress.sh apps/web/dist
mkdir -p build
(
  cd apps/api
  go mod download
  go vet ./...
  go test ./...
  CGO_ENABLED=0 go build -trimpath -o ../../build/blue-mail-api ./cmd/server
)
```

前端产物是 `apps/web/dist/`。在 Linux 目标架构上构建 API，或明确设置匹配目标的 `GOOS=linux` 和 `GOARCH=amd64` / `arm64`；不能把 Windows 可执行文件装到 Linux。

后续 root 命令均假设已进入同一份源码根目录。记录 `git rev-parse HEAD`，保留旧产物和配置供升级回滚使用。

## 3. 用户、目录和 SQLite 权限

Dovecot 的 SQL user query 固定使用 UID/GID **5000**，API 写入的 Maildir 文件权限为 `0600`。API 也以 `vmail` 运行，保证 Webmail 与 IMAP 可以读取彼此创建的邮件。先确认 UID/GID 没有被其他账号占用：

```bash
getent passwd 5000 || true
getent group 5000 || true
getent passwd vmail || true
getent group vmail || true
```

全新服务器上应没有以上账号；若有结果，先核实身份，不能继续创建冲突账号或改动其他服务的 UID。确认后执行一次：

```bash
groupadd --gid 5000 vmail
useradd --uid 5000 --gid vmail --system --home-dir /var/mail/vhosts \
  --no-create-home --shell /usr/sbin/nologin vmail
install -d -o vmail -g postfix -m 2770 /data
install -d -o vmail -g vmail -m 0700 /data/attachments
install -d -o vmail -g vmail -m 0700 /var/mail/vhosts
install -d -o root -g root -m 0755 /opt/blue-mail/web /etc/blue-mail
install -d -o root -g postfix -m 0750 /etc/blue-mail/tls
install -o root -g root -m 0755 build/blue-mail-api /usr/local/bin/blue-mail-api
cp -a apps/web/dist/. /opt/blue-mail/web/
chown -R root:root /opt/blue-mail/web
find /opt/blue-mail/web -type d -exec chmod 0755 {} +
find /opt/blue-mail/web -type f -exec chmod 0644 {} +
```

保留 `/data/blue-mail.db` 和 `/var/mail/vhosts`，现有 SQLite 映射及 Dovecot 配置使用这些固定路径。SQLite 采用 WAL，Postfix 需要访问数据库及其 `-wal` / `-shm` 文件。Postfix 降权时清除附加组，因此这里使用它的主组 `postfix`，不能依赖 `usermod -aG` 给 Postfix 增加数据库权限。`2770` 目录及 API 的 `UMask=0007` 使数据库文件和 WAL 继承该组；附件目录单独限制为 `0700`。`postfix` 组成员可访问数据库和 TLS 私钥，API 仅通过下文 systemd 单元取得该组权限；不能加入交互用户或无关服务。不要使用 `chmod 777` 或把数据库放入 Web 根目录。

## 4. 获取并安装真实 TLS 证书

确保 A/AAAA 解析正确且公网可访问 80。先停止 Nginx，使用 HTTP-01 获取证书；有其他站点时应改用既有 ACME 客户端或 DNS-01，不能停用已有生产站点：

```bash
systemctl stop nginx
certbot certonly --standalone -d mail.example.com
install -o root -g postfix -m 0644 \
  /etc/letsencrypt/live/mail.example.com/fullchain.pem /etc/blue-mail/tls/fullchain.pem
install -o root -g postfix -m 0640 \
  /etc/letsencrypt/live/mail.example.com/privkey.pem /etc/blue-mail/tls/privkey.pem
```

API、Postfix 和 Dovecot 使用同一份证书副本；Nginx 也引用该目录。不要全局放宽 `/etc/letsencrypt` 私钥权限。第 9 节配置自动续期和副本更新。

## 5. API 环境变量与 systemd

创建 `/etc/blue-mail/blue-mail.env`，owner 为 `root:root`、权限 `0600`，填写以下内容。API 只读取进程环境变量，**不会自动加载源码目录或 deploy 下的 `.env`**，这里由 systemd 的 `EnvironmentFile` 注入。文件不是 shell 脚本，不写 `export` 或命令替换；密码和密钥填写实际值。

```ini
BLUE_MAIL_ADDR=127.0.0.1:8080
BLUE_MAIL_DATA_DIR=/data
BLUE_MAIL_DB_DRIVER=sqlite
BLUE_MAIL_DB_PATH=/data/blue-mail.db
BLUE_MAIL_PUBLIC_HOSTNAME=mail.example.com
BLUE_MAIL_PUBLIC_BASE_URL=https://mail.example.com
BLUE_MAIL_ADMIN_EMAIL=admin@example.com
BLUE_MAIL_ADMIN_PASSWORD=REPLACE_WITH_A_UNIQUE_STRONG_PASSWORD
BLUE_MAIL_ALLOW_INSECURE_HTTP=false
BLUE_MAIL_TRUSTED_PROXY_COUNT=1
BLUE_MAIL_OPEN_REGISTRATION=false
BLUE_MAIL_SMTP_HOST=127.0.0.1
BLUE_MAIL_SMTP_PORT=25
BLUE_MAIL_SMTP_REQUIRE_TLS=false
BLUE_MAIL_SUBMISSION_ADDR=:587
BLUE_MAIL_SUBMISSION_TLS_ADDR=:465
BLUE_MAIL_SUBMISSION_MAX_MESSAGE_MB=35
BLUE_MAIL_TLS_CERT_FILE=/etc/blue-mail/tls/fullchain.pem
BLUE_MAIL_TLS_KEY_FILE=/etc/blue-mail/tls/privkey.pem
BLUE_MAIL_MAILDIR_ROOT=/var/mail/vhosts
BLUE_MAIL_MAILDIR_SCAN_SECONDS=5
BLUE_MAIL_AUTH_POLICY_SECRET=REPLACE_WITH_AN_INDEPENDENT_RANDOM_HEX_SECRET
BLUE_MAIL_NOTIFICATION_SECRET_KEY=REPLACE_WITH_A_RANDOM_PERSISTENT_SECRET
BLUE_MAIL_EXTERNAL_IMAP_ENABLED=false
```

使用 `openssl rand -hex 32` 分别生成认证策略共享密钥（原样填入十六进制值）和通知/TOTP 加密主密钥，妥善保存并备份；启用外部 IMAP 时另行生成 `BLUE_MAIL_EXTERNAL_IMAP_SECRET_KEY`。不要重复生成已有部署的密钥。管理员初始密码只用于首次建库，后续通过应用修改；已有数据库中的系统设置会覆盖部分环境配置，应同时在管理后台核对 SMTP、Maildir 和站点设置。

创建 `/etc/systemd/system/blue-mail-api.service`：

```ini
[Unit]
Description=LapisMail API and SMTP submission
Wants=network-online.target
After=network-online.target

[Service]
User=vmail
Group=vmail
SupplementaryGroups=postfix
WorkingDirectory=/opt/blue-mail
EnvironmentFile=/etc/blue-mail/blue-mail.env
ExecStart=/usr/local/bin/blue-mail-api
Restart=on-failure
RestartSec=5
TimeoutStopSec=30
UMask=0007
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/data /var/mail/vhosts

[Install]
WantedBy=multi-user.target
```

API 只获准绑定低端口，不以 root 运行。8080 只监听回环，Nginx 只代理 `/api/` 和健康检查；`/auth-policy` 不对公网代理，Dovecot 通过回环地址携带同一 `BLUE_MAIL_AUTH_POLICY_SECRET` 访问此接口。代理层数 `1` 对应直接连接的 Nginx；增加其他代理时必须重新核对真实客户端 IP 的信任链。

```bash
chown root:root /etc/blue-mail/blue-mail.env
chmod 0600 /etc/blue-mail/blue-mail.env
systemctl daemon-reload
systemctl enable --now blue-mail-api
curl --fail --silent --show-error http://127.0.0.1:8080/readyz
stat -c '%U %G %a %n' /data /data/blue-mail.db /data/blue-mail.db-wal /data/blue-mail.db-shm
```

只有 `/readyz` 返回 200 后继续配置邮件服务。数据库文件预期为 `vmail:postfix` 且没有 other 权限；WAL/SHM 可能在进程退出后消失。首次启动会自动迁移表、创建管理员域名、邮箱和 DKIM 材料。若 API 启动失败，用 `journalctl -u blue-mail-api -n 100` 定位，不要清空数据库重新尝试。

## 6. Postfix：25 入站和本机投递

在专用新服务器复制同版本配置；下列命令覆盖目标文件：

```bash
install -o root -g root -m 0644 deploy/postfix/main.cf /etc/postfix/main.cf
install -o root -g root -m 0644 deploy/postfix/master.cf /etc/postfix/master.cf
for mapping in deploy/postfix/sqlite-*.cf; do
  install -o root -g postfix -m 0640 "$mapping" "/etc/postfix/$(basename "$mapping")"
done
postconf -e 'myhostname = mail.example.com'
postconf -e 'myorigin = $myhostname'
postconf -e 'mydestination = localhost'
postconf -e 'mynetworks = 127.0.0.0/8 [::1]/128'
postconf -e 'virtual_transport = lmtp:inet:127.0.0.1:24'
postconf -e 'smtpd_milters = inet:127.0.0.1:11332'
postconf -e 'non_smtpd_milters = inet:127.0.0.1:11332'
postconf -e 'smtpd_tls_cert_file = /etc/blue-mail/tls/fullchain.pem'
postconf -e 'smtpd_tls_key_file = /etc/blue-mail/tls/privkey.pem'
postconf -X maillog_file
postconf -e 'message_size_limit = 37748736'
postfix check
```

`master.cf` 已将需要数据库和网络连接的进程设为不 chroot，避免 Debian 默认 chroot 环境看不到 `/data`。仅信任回环源地址，不能把公网/VPC 网段加入 `mynetworks`；本机进程属于受信投递方。保留 `reject_unauth_destination`、`recipient_bcc_maps` 和现有地址映射。邮件域名属于虚拟域，不能添加到 `mydestination`。

**Postfix 不监听 465/587，也不负责 SMTP AUTH**；这些端口由 API 完成认证、发件身份和配额检查后进入队列。Webmail relay 到本机 25 时 `SMTP Require TLS=false`，这是受限的回环连接，不是允许公网客户端明文认证。

## 7. Dovecot：IMAPS、POP3S 和本机 LMTP

使用仓库的 2.4 配置，保留内嵌 SQLite 查询、配额、LMTP 回环监听和认证策略失败时拒绝登录的设置。关闭明文端口和未用的 Postfix AUTH 监听。首次生成独立的策略哈希 nonce，后续沿用。

```bash
install -m 0600 deploy/dovecot/dovecot.conf /etc/dovecot/dovecot.conf
sed -i '
  s|^ssl = .*|ssl = required|
  s|^ssl_server_cert_file = .*|ssl_server_cert_file = /etc/blue-mail/tls/fullchain.pem|
  s|^ssl_server_key_file = .*|ssl_server_key_file = /etc/blue-mail/tls/privkey.pem|
  s|^log_path = .*|log_path = syslog|
  /^info_log_path = /d
  /^service imap-login {/a\  inet_listener imap {\n    port = 0\n  }
  /^service pop3-login {/a\  inet_listener pop3 {\n    port = 0\n  }
  /^service auth {/,$d
' /etc/dovecot/dovecot.conf
nonce=/etc/blue-mail/auth-policy-nonce
test -s "$nonce" || (umask 077; openssl rand -hex 32 > "$nonce")
BLUE_MAIL_AUTH_POLICY_SECRET="$(sed -n 's/^BLUE_MAIL_AUTH_POLICY_SECRET=//p' /etc/blue-mail/blue-mail.env)" \
  AUTH_POLICY_HASH_NONCE="$(cat "$nonce")" sh deploy/dovecot/configure-auth-policy.sh
install -D -m 0644 deploy/dovecot/sieve/spam.sieve /etc/dovecot/sieve/spam.sieve
sievec /etc/dovecot/sieve/spam.sieve
doveconf -n >/dev/null
```

生成的 `auth_policy_server_url` 含密钥，不要公开配置或带查询参数的日志。变更共享密钥时同步更新两端并重启服务。

## 8. Rspamd 和 DKIM 导出

```bash
install -D -m 0644 deploy/rspamd/override.d/milter_headers.conf /etc/rspamd/override.d/milter_headers.conf
install -d -o _rspamd -g _rspamd -m 0750 /var/lib/rspamd/dkim
install -o root -g root -m 0644 deploy/rspamd/local.d/dkim_signing.conf /etc/rspamd/local.d/dkim_signing.conf
install -o root -g root -m 0644 deploy/rspamd/local.d/actions.conf /etc/rspamd/local.d/actions.conf
install -o root -g root -m 0644 deploy/rspamd/local.d/worker-proxy.inc /etc/rspamd/local.d/worker-proxy.inc
install -o root -g root -m 0755 deploy/rspamd/sync-dkim.sh /usr/local/bin/blue-mail-rspamd-sync-dkim
```

Debian 13 软件包使用 `_rspamd`；先用 `id _rspamd` 确认。编辑 `/etc/rspamd/local.d/worker-proxy.inc`，将 `bind_socket` 改为 `"127.0.0.1:11332"`。创建 `/etc/rspamd/local.d/worker-normal.inc`，内容为 `bind_socket = "127.0.0.1:11333";`；创建 `/etc/rspamd/local.d/worker-controller.inc`，内容为 `bind_socket = "127.0.0.1:11334";`。这些端口不开放到公网。

创建 `/etc/rspamd/local.d/sign_networks.map`，仅包含两行 `127.0.0.0/8` 和 `::1`，不要复用容器示例中宽泛的私网信任网段。现有 `actions.conf` 以垃圾邮件标记和 DKIM 签名为主，不直接拒收垃圾邮件；需要更严格策略时应独立测试后配置。

创建 `/etc/systemd/system/blue-mail-dkim-sync.service`：

```ini
[Unit]
Description=Export LapisMail DKIM keys for Rspamd
After=blue-mail-api.service

[Service]
Type=oneshot
User=root
Environment=BLUE_MAIL_DB_DRIVER=sqlite
Environment=BLUE_MAIL_DB_PATH=/data/blue-mail.db
ExecStart=/usr/local/bin/blue-mail-rspamd-sync-dkim --once
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/data /var/lib/rspamd/dkim
```

导出程序需要读取 SQLite WAL，并把私钥属主改为 `_rspamd`，该独立任务以 root 执行，不向它注入 API 的密码或加密密钥。

创建 `/etc/systemd/system/blue-mail-dkim-sync.timer`：

```ini
[Unit]
Description=Periodically export LapisMail DKIM keys

[Timer]
OnBootSec=30s
OnUnitActiveSec=60s
Unit=blue-mail-dkim-sync.service

[Install]
WantedBy=timers.target
```

```bash
systemctl daemon-reload
systemctl start blue-mail-dkim-sync.service
systemctl enable --now blue-mail-dkim-sync.timer
rspamadm configtest
systemctl enable --now rspamd dovecot postfix
```

应在 API 建库并返回 ready 后首次导出，再启动邮件服务。新增域名后等一次定时导出或手动启动该 service；确认 key 文件存在、owner 为 `_rspamd`、权限为 `0640`，不要输出私钥内容。定时任务失败查看 journal，不能只依据 timer 为 active 判定 DKIM 正常。

## 9. Nginx、HTTPS 和证书续期

以下按 Nginx 直连公网、标准 80/443 配置。保留模板的安全头、日志脱敏、静态资源和 API 流式代理设置，覆盖客户端传入的转发头。仅取命名域名跳转和 HTTPS 两个 server，固定跳转主机名。如发布 AAAA，还须在相应 server 块加入 `listen [::]:80;` 和 `listen [::]:443 ssl;` 并验证 IPv6 访问。

```bash
install -d /var/www/letsencrypt /etc/nginx/snippets
install -m 0644 deploy/all-in-one/nginx-map.conf /etc/nginx/conf.d/00-map.conf
install -m 0644 deploy/all-in-one/security-headers.conf /etc/nginx/snippets/
sed -e 's|/usr/share/nginx/html|/opt/blue-mail/web|g' \
    -e 's|/dev/stdout|/var/log/nginx/blue-mail-access.log|g' \
    -e 's|/dev/stderr|/var/log/nginx/blue-mail-error.log|g' \
    -e 's/[$]proxy_add_x_forwarded_for/$remote_addr/g' \
    -e 's/[$]blue_mail_proto/$scheme/g' \
    deploy/all-in-one/nginx-app.conf > /etc/nginx/snippets/nginx-app.conf
sed -n '/^# BEGIN BLUE-MAIL-REDIRECT/,$p' deploy/all-in-one/nginx-https.conf | sed \
  -e 's|__BLUE_MAIL_HOSTNAME__|mail.example.com|g' \
  -e 's|__BLUE_MAIL_ACME_ROOT__|/var/www/letsencrypt|g' \
  -e 's|[$]{host}__BLUE_MAIL_HTTPS_SUFFIX__|mail.example.com|g' \
  -e 's|__BLUE_MAIL_CERT__|/etc/blue-mail/tls/fullchain.pem|g' \
  -e 's|__BLUE_MAIL_KEY__|/etc/blue-mail/tls/privkey.pem|g' \
  > /etc/nginx/conf.d/blue-mail.conf
# 仅在此专用新服务器禁用发行版默认站点。
rm -f /etc/nginx/sites-enabled/default
nginx -t && systemctl enable --now nginx
```

初次证书使用 standalone，切换续期到 webroot，先演练：

```bash
certbot reconfigure --cert-name mail.example.com --webroot -w /var/www/letsencrypt
certbot renew --dry-run
```

Debian 的 Certbot 版本若不支持 `reconfigure`，使用 `certbot certonly --webroot -w /var/www/letsencrypt -d mail.example.com --cert-name mail.example.com --force-renewal` 完成一次更新并保存认证方式；避免反复强制签发触发 CA 限额。`dry-run` 不会默认执行 deploy hook，不能据此认定证书副本已更新。

创建可执行的 `/etc/letsencrypt/renewal-hooks/deploy/blue-mail.sh`（root owner、`0700`）：

```bash
#!/bin/sh
set -eu
[ "${RENEWED_LINEAGE:-}" = /etc/letsencrypt/live/mail.example.com ] || exit 0
install -o root -g postfix -m 0644 "$RENEWED_LINEAGE/fullchain.pem" /etc/blue-mail/tls/fullchain.pem.new
install -o root -g postfix -m 0640 "$RENEWED_LINEAGE/privkey.pem" /etc/blue-mail/tls/privkey.pem.new
mv /etc/blue-mail/tls/fullchain.pem.new /etc/blue-mail/tls/fullchain.pem
mv /etc/blue-mail/tls/privkey.pem.new /etc/blue-mail/tls/privkey.pem
nginx -t
systemctl reload nginx
systemctl reload postfix
systemctl reload dovecot
```

API 在新 TLS 握手时重新读取证书，无需为了证书续期重启。用以下命令实际执行一次 hook，随后比对公网 443/465/587/993/995 的证书，而不是只检查磁盘文件：

```bash
RENEWED_LINEAGE=/etc/letsencrypt/live/mail.example.com \
  /etc/letsencrypt/renewal-hooks/deploy/blue-mail.sh
systemctl enable --now certbot.timer
```

## 10. DNS 与完整验收

登录 `https://mail.example.com`，核对管理员账号、站点设置及 SMTP `127.0.0.1:25`、TLS=false、Maildir `/var/mail/vhosts`。创建合成测试邮箱 `alice@example.com` 和 `bob@example.com`；新增域名时确认 DKIM 导出成功。配置以下记录，值以后台显示的实际密钥和 IP 为准：

| 记录 | 示例或要求 |
| --- | --- |
| `example.com MX` | `10 mail.example.com.` |
| `mail.example.com A/AAAA` | 实际可用公网地址 |
| IP 的 PTR | `mail.example.com`，由服务器供应商设置，并能正向解析回该 IP |
| `example.com TXT` SPF | 仅本机发信时可使用 `v=spf1 mx -all`；已有发信服务需合并为一个 SPF 记录 |
| `mail.example.com TXT` HELO SPF | 按后台建议填写实际 IPv4/IPv6，不能保留示例 IP |
| `blue-mail._domainkey.example.com TXT` | 后台生成的 DKIM 公钥，不能发布私钥 |
| `_dmarc.example.com TXT` | 先监控并确认 SPF/DKIM 对齐，再逐步收紧到 quarantine/reject |

检查服务及监听范围：

```bash
systemctl --no-pager --full status blue-mail-api postfix dovecot rspamd blue-mail-dkim-sync.timer
curl --fail --silent --show-error https://mail.example.com/readyz
ss -lntp
postconf -n
doveconf -n >/dev/null
rspamadm configtest
postmap -q example.com sqlite:/etc/postfix/sqlite-domains.cf
postmap -q alice@example.com sqlite:/etc/postfix/sqlite-mailboxes.cf
runuser -u postfix -- postmap -q example.com sqlite:/etc/postfix/sqlite-domains.cf
```

8080、24、11332/11333/11334 必须只监听回环；143、110、12345 不应监听。443/465/587/993/995 使用匹配域名的有效证书，25 可 STARTTLS；不要开放 Rspamd 控制台、数据库或 `/auth-policy`。验证策略 URL 在公网不返回 API JSON。

从**另一台非受信公网主机**验证 25 不能把第三方发件域转发给第三方收件域，不发送 DATA：

```bash
swaks --server mail.example.com --port 25 \
  --from sender@example.net --to recipient@example.org --quit-after RCPT
```

RCPT 必须被拒绝（例如 Relay access denied）；不能在同服务器或回环上做此检查，因为回环是允许 relay 的来源。再检查 465/587 未认证提交被拒绝、错误密码被拒绝、正常用户不能冒用其他邮箱发件、停用用户不能通过 SMTP/IMAP 登录。

用真实外部邮箱和合成正文测试完整链路：

1. 外部发到 `alice@example.com`：Postfix 接收、Dovecot LMTP 投递、Maildir 文件出现、Webmail 同步显示；使用 IMAPS 993 再读取同一封邮件。
2. Webmail 发到外部：API 队列 relay 成功、Postfix 队列最终处理完成、外部实际收到且 SPF/DKIM/DMARC 通过。API `relayed` 仅表示 Postfix 接受，不代表最终送达。
3. 邮件客户端经 465（隐式 TLS）和 587（STARTTLS）认证发信，确认已发送在 Webmail/IMAP 可见；如启用 POP3，再检查 995。
4. 同域、跨域、地址别名、加号地址、域名收集、配额及附件测试；确认未知地址按设置拒绝或兜底，BCC 目标没有出现在 To/Cc。共享邮箱和外部邮箱另按实际启用功能验证。
5. 在 Webmail 和 IMAP 分别标记已读、移动、删除，并检查另一端同步；确认 vmail 可以读取两端创建的 Maildir 文件。
6. 重启主机后重复健康、监听、收发和 DKIM 检查，并验证 ACME 续期 hook。

常用排查命令为 `journalctl -u blue-mail-api -u dovecot -u rspamd -u blue-mail-dkim-sync -n 100`、`journalctl --since '10 minutes ago' | grep postfix` 和 `postqueue -p`。根据主机日志配置，Postfix/Dovecot 也可能写入 `/var/log/mail.log`；不要把真实邮件、账号密码、DSN、密钥或完整数据库查询结果复制到公开 Issue。

## 11. 备份、升级与回滚

备份必须同时包括 `/data`（数据库及附件）、`/var/mail/vhosts`、`/var/lib/rspamd/dkim`、`/etc/blue-mail`（加密主密钥和 TLS 副本）、ACME 配置、邮件/Nginx/systemd 配置以及 Postfix 未投递队列 `/var/spool/postfix`。备份含私密数据，限制访问并加密异地保存；制定保留策略并演练恢复。

为了得到数据库、附件和 Maildir 一致的快照，在维护窗口先停止接受新请求和投递，再停 API、Dovecot、Rspamd 及 DKIM timer；可从以下顺序开始安排：

```bash
systemctl stop nginx postfix blue-mail-dkim-sync.timer blue-mail-dkim-sync.service
systemctl stop blue-mail-api dovecot rspamd
```

确认服务已退出后再做文件系统快照/备份，包括可能尚存的 SQLite WAL/SHM；不能在运行中只复制 `blue-mail.db`。不停机的数据库备份需使用 SQLite backup API，并另行协调附件/Maildir 快照。恢复或维护完成后先启动 API，等待 `/readyz`，导出 DKIM，再启动 Rspamd、Dovecot、Postfix、Nginx 和 timer。

升级前记录旧提交并备份完整状态，在隔离环境构建和验证新版本；维护窗口安装同版本 API/Web/邮件配置，不运行容器 entrypoint，也不在宿主机运行 `supervisord`。API 启动会自动迁移数据库，**不能假设换回旧二进制即可回滚 schema**。需要退回时恢复配套数据库、Maildir、附件、密钥和配置的快照；明确快照后的新邮件与排队邮件如何保留/重放，避免丢信或重复发送。上线前确认回滚窗口和数据保留方案。

切换版本前停止处理同一出站队列的所有 API 实例。回滚前用当前版本处理仍在投递的任务，并核对投递结果未知的任务，见[升级说明](../deploy/README.md)。
