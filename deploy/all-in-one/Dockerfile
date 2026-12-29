# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm AS api-build
WORKDIR /src/apps/api
COPY apps/api/go.mod apps/api/go.sum ./
# Keep modules in the layer: registry cache does not persist cache mounts.
RUN go mod download
COPY apps/api ./
ARG TARGETOS
ARG TARGETARCH
# Omit DWARF and the symbol table in the shipped binaries. Go keeps runtime
# stack traces and build metadata. Local builds retain debugger support.
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/ ./cmd/server ./cmd/backup

FROM debian:trixie-slim AS sqlite-build
ARG SQLITE_VERSION=3540100
RUN --mount=type=cache,target=/var/cache/apt,sharing=locked \
    --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \
    apt-get update && apt-get install -y --no-install-recommends build-essential ca-certificates curl && \
    curl -fsSL "https://www.sqlite.org/2026/sqlite-autoconf-${SQLITE_VERSION}.tar.gz" -o /tmp/sqlite.tar.gz && \
    tar -xzf /tmp/sqlite.tar.gz -C /tmp && \
    cd "/tmp/sqlite-autoconf-${SQLITE_VERSION}" && \
    ./configure --prefix=/usr/local --enable-fts5 && \
    make -j"$(nproc)" && \
    make install && \
    rm -rf /tmp/sqlite.tar.gz "/tmp/sqlite-autoconf-${SQLITE_VERSION}"

FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS web-build
WORKDIR /src
COPY pnpm-lock.yaml pnpm-workspace.yaml ./
COPY apps/web/package.json apps/web/package.json
RUN npm install --global pnpm@12.29.0
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile --filter blue-mail-web...
COPY apps/web apps/web
ARG VITE_APP_VERSION=""
ARG VITE_RELEASE_URL=""
# ARG 只在构建阶段可见，Vite 只认进程环境变量；不转 ENV 的话
# import.meta.env.VITE_APP_VERSION 永远是空，「关于」页会显示「未发布版本」。
ENV VITE_APP_VERSION=$VITE_APP_VERSION
ENV VITE_RELEASE_URL=$VITE_RELEASE_URL
RUN pnpm --dir apps/web run build
RUN sh apps/web/scripts/precompress.sh apps/web/dist

FROM debian:trixie-slim
ENV DEBIAN_FRONTEND=noninteractive
# Rspamd 从官方仓库装；trixie 套件里是当前 4.x。
ARG RSPAMD_REPO=https://rspamd.com/apt-stable
# 单容器模式把 Redis 也塞进同一个镜像，省掉一个 sidecar 容器。
# 必须用 Redis 官方仓库：Debian trixie 自带的是 8.0.x，版本比之前的 8.12 旧，
# 会读不了旧数据里的新版 AOF/RDB（"Can't handle RDB format version 15"），
# 升级后 Redis 直接起不来。官方仓库的 GPG key 对象目前 403，改从
# keys.openpgp.org 按同一指纹（7D18B311…C45B649）取，仓库本身不变。
ARG REDIS_REPO=https://packages.redis.io/deb
# keys.openpgp.org 会剥掉自签名绑定，sqv 校验报 "key is not bound"，改用
# keyserver.ubuntu.com 的同一指纹完整公钥。
ARG REDIS_GPG_URL=https://keyserver.ubuntu.com/pks/lookup?op=get&search=0x7D18B3118601AE8E7164060C1DAFBC586C45B649
ARG NGINX_REPO=https://nginx.org/packages/mainline/debian
ARG DOVECOT_REPO=https://repo.dovecot.org/ce-2.4-latest/debian/trixie
RUN --mount=type=cache,target=/var/cache/apt,sharing=locked \
  --mount=type=cache,target=/var/lib/apt/lists,sharing=locked \
  rm -f /etc/apt/apt.conf.d/docker-clean && \
  apt-get update && \
  apt-get install -y --no-install-recommends ca-certificates curl gnupg && \
  mkdir -p /etc/apt/keyrings && \
  curl -fsSL "$RSPAMD_REPO/gpg.key" | gpg --dearmor > /etc/apt/keyrings/rspamd.gpg && \
  echo "deb [signed-by=/etc/apt/keyrings/rspamd.gpg] $RSPAMD_REPO/ trixie main" > /etc/apt/sources.list.d/rspamd.list && \
  curl -fsSL "$REDIS_GPG_URL" | gpg --dearmor > /etc/apt/keyrings/redis.gpg && \
  echo "deb [signed-by=/etc/apt/keyrings/redis.gpg] $REDIS_REPO trixie main" > /etc/apt/sources.list.d/redis.list && \
  curl -fsSL "https://nginx.org/keys/nginx_signing.key" | gpg --dearmor > /etc/apt/keyrings/nginx.gpg && \
  echo "deb [signed-by=/etc/apt/keyrings/nginx.gpg] $NGINX_REPO trixie nginx" > /etc/apt/sources.list.d/nginx.list && \
  curl -fsSL "https://repo.dovecot.org/DOVECOT-REPO-GPG-2.4" | gpg --dearmor > /etc/apt/keyrings/dovecot.gpg && \
  echo "deb [signed-by=/etc/apt/keyrings/dovecot.gpg] $DOVECOT_REPO trixie main" > /etc/apt/sources.list.d/dovecot.list && \
  apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates tzdata curl sqlite3 supervisor nginx util-linux \
    postfix postfix-sqlite \
    dovecot-core dovecot-imapd dovecot-pop3d dovecot-lmtpd dovecot-sieve dovecot-sqlite ssl-cert \
    rspamd \
    redis-server redis-tools unbound dns-root-data

COPY --from=api-build /out/server /usr/local/bin/blue-mail-api
COPY --from=api-build /out/backup /usr/local/bin/blue-mail-backup
COPY --from=sqlite-build /usr/local/bin/sqlite3 /usr/local/bin/sqlite3
COPY --from=web-build /src/apps/web/dist /usr/share/nginx/html

COPY deploy/all-in-one/supervisord.conf /etc/supervisor/conf.d/blue-mail.conf
# nginx 配置按「有没有证书」在启动时二选一，模板放 /etc/nginx/templates，
# 由 blue-mail-tls-apply 渲染到 conf.d/default.conf。
COPY deploy/all-in-one/nginx-http.conf /etc/nginx/templates/nginx-http.conf
COPY deploy/all-in-one/nginx-https.conf /etc/nginx/templates/nginx-https.conf
COPY deploy/all-in-one/nginx-app.conf /etc/nginx/snippets/nginx-app.conf
COPY deploy/all-in-one/nginx-map.conf /etc/nginx/conf.d/00-map.conf
COPY deploy/all-in-one/security-headers.conf /etc/nginx/snippets/security-headers.conf
COPY deploy/all-in-one/redis.conf /etc/redis-blue-mail.conf
COPY deploy/all-in-one/unbound.conf /etc/unbound/blue-mail.conf
COPY deploy/all-in-one/dns-check.py /usr/local/bin/blue-mail-dns-check
COPY deploy/rspamd/mail-lookup-indexes.sql /usr/local/share/blue-mail/mail-lookup-indexes.sql
COPY deploy/all-in-one/entrypoint.sh /entrypoint.sh
COPY deploy/all-in-one/tls-apply.sh /usr/local/bin/blue-mail-tls-apply
COPY deploy/all-in-one/healthcheck.sh /usr/local/bin/blue-mail-healthcheck

COPY deploy/postfix/main.cf /etc/postfix/main.cf
COPY deploy/postfix/master.cf /etc/postfix/master.cf
COPY deploy/postfix/sqlite-*.cf /etc/postfix/
COPY deploy/postfix/configure-db.sh /usr/local/bin/blue-mail-postfix-configure-db
COPY deploy/dovecot/auth-policy-credentials.sh /usr/local/bin/blue-mail-auth-policy-credentials
COPY deploy/dovecot/configure-auth-policy.sh /usr/local/bin/blue-mail-configure-auth-policy
COPY deploy/dovecot/dovecot.conf /etc/dovecot/dovecot.conf
COPY deploy/dovecot/dovecot-sql.conf.ext /etc/dovecot/dovecot-sql.conf.ext
COPY deploy/dovecot/configure-db.sh /usr/local/bin/blue-mail-dovecot-configure-db
COPY deploy/rspamd/local.d/ /etc/rspamd/local.d/
COPY deploy/rspamd/override.d/ /etc/rspamd/override.d/
COPY deploy/dovecot/sieve/ /etc/dovecot/sieve/
COPY deploy/rspamd/sync-dkim.sh /usr/local/bin/blue-mail-rspamd-sync-dkim

RUN sievec /etc/dovecot/sieve/spam.sieve && \
    chmod 644 /etc/dovecot/sieve/spam.sieve /etc/dovecot/sieve/spam.svbin

RUN chmod +x /entrypoint.sh /usr/local/bin/blue-mail-tls-apply /usr/local/bin/blue-mail-healthcheck /usr/local/bin/blue-mail-dns-check /usr/local/bin/blue-mail-rspamd-sync-dkim /usr/local/bin/blue-mail-postfix-configure-db /usr/local/bin/blue-mail-dovecot-configure-db && mkdir -p /run/nginx /etc/nginx/templates /run/rspamd /var/mail/vhosts /data /var/lib/rspamd/dkim

# 规则「日期」条件按用户时区解释；容器进程时区是 UTC，不设会把凌晨邮件算到前一天。
ENV BLUE_MAIL_RULE_TIMEZONE=Asia/Shanghai

EXPOSE 80 443 25 465 587 993 995
HEALTHCHECK --interval=10s --timeout=8s --start-period=30s --retries=6 \
  CMD ["/usr/local/bin/blue-mail-healthcheck"]
CMD ["/entrypoint.sh"]
