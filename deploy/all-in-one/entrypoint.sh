#!/bin/sh
set -eu

: "${BLUE_MAIL_PUBLIC_HOSTNAME:=}"
: "${BLUE_MAIL_DATA_DIR:=/data}"
: "${BLUE_MAIL_DB_PATH:=/data/blue-mail.db}"
: "${BLUE_MAIL_DB_DRIVER:=sqlite}"
: "${BLUE_MAIL_ADDR:=127.0.0.1:8080}"
: "${BLUE_MAIL_SMTP_HOST:=127.0.0.1}"
: "${BLUE_MAIL_SMTP_PORT:=25}"
: "${BLUE_MAIL_SUBMISSION_ADDR:=}"
: "${BLUE_MAIL_SUBMISSION_TLS_ADDR:=}"
: "${BLUE_MAIL_SUBMISSION_MAX_MESSAGE_MB:=35}"
: "${BLUE_MAIL_MAILDIR_ROOT:=/var/mail/vhosts}"
: "${BLUE_MAIL_TLS_CERT_FILE:=}"
: "${BLUE_MAIL_TLS_KEY_FILE:=}"
# 默认使用同容器 Unbound 的真正递归解析，不依赖宿主或公共 DNS 转发。
: "${BLUE_MAIL_RSPAMD_DNS:=127.0.0.1:5353}"
# Rspamd 的后端存储（Bayes / 灰名单 / ratelimit）。留空则这些模块保持禁用。
: "${BLUE_MAIL_REDIS_ADDR:=127.0.0.1:6379}"

export BLUE_MAIL_RSPAMD_DNS BLUE_MAIL_REDIS_ADDR
export BLUE_MAIL_DATA_DIR BLUE_MAIL_DB_PATH BLUE_MAIL_DB_DRIVER BLUE_MAIL_ADDR BLUE_MAIL_SMTP_HOST BLUE_MAIL_SMTP_PORT BLUE_MAIL_SUBMISSION_ADDR BLUE_MAIL_SUBMISSION_TLS_ADDR BLUE_MAIL_SUBMISSION_MAX_MESSAGE_MB BLUE_MAIL_MAILDIR_ROOT BLUE_MAIL_TLS_CERT_FILE BLUE_MAIL_TLS_KEY_FILE

addgroup --system --gid 5000 vmail 2>/dev/null || true
adduser --system --uid 5000 --gid 5000 --home /var/mail/vhosts --no-create-home vmail 2>/dev/null || true
mkdir -p /data /var/mail/vhosts /var/lib/rspamd/dkim /run/rspamd /var/spool/postfix /var/run/dovecot /data/redis
# 信任锚来自镜像的 dns-root-data；仅运行期 RFC5011 状态放在可重建目录。
mkdir -p /run/unbound
if [ ! -s /run/unbound/root.key ]; then
	cp /usr/share/dns/root.key /run/unbound/root.key
fi
chown -R unbound:unbound /run/unbound
chmod 700 /run/unbound
unbound-checkconf /etc/unbound/blue-mail.conf
if id redis >/dev/null 2>&1; then
	chown -R redis:redis /data/redis 2>/dev/null || true
fi
chown -R 5000:5000 /var/mail/vhosts
if id _rspamd >/dev/null 2>&1; then
	chown -R _rspamd:_rspamd /run/rspamd /var/lib/rspamd 2>/dev/null || true
elif id rspamd >/dev/null 2>&1; then
	chown -R rspamd:rspamd /run/rspamd /var/lib/rspamd 2>/dev/null || true
fi

AUTH_POLICY_NONCE_FILE="${BLUE_MAIL_AUTH_POLICY_NONCE_FILE:-${BLUE_MAIL_DATA_DIR:-/data}/dovecot-auth-policy-nonce}"
mkdir -p "$(dirname "$AUTH_POLICY_NONCE_FILE")"
if [ ! -s "$AUTH_POLICY_NONCE_FILE" ]; then
	(umask 077; od -An -tx1 -N32 /dev/urandom | tr -d ' \n' >"$AUTH_POLICY_NONCE_FILE")
fi
chmod 600 "$AUTH_POLICY_NONCE_FILE" 2>/dev/null || true
AUTH_POLICY_HASH_NONCE="$(cat "$AUTH_POLICY_NONCE_FILE")"
AUTH_POLICY_SECRET_FILE="${BLUE_MAIL_AUTH_POLICY_SECRET_FILE:-${BLUE_MAIL_DATA_DIR:-/data}/auth-policy-secret}"
if [ -n "${BLUE_MAIL_AUTH_POLICY_SECRET:-}" ]; then
	AUTH_POLICY_SECRET="$BLUE_MAIL_AUTH_POLICY_SECRET"
elif [ -s "$AUTH_POLICY_SECRET_FILE" ]; then
	AUTH_POLICY_SECRET="$(cat "$AUTH_POLICY_SECRET_FILE")"
else
	mkdir -p "$(dirname "$AUTH_POLICY_SECRET_FILE")"
	(umask 077; od -An -tx1 -N32 /dev/urandom | tr -d ' \n' >"$AUTH_POLICY_SECRET_FILE")
	chmod 600 "$AUTH_POLICY_SECRET_FILE" 2>/dev/null || true
	AUTH_POLICY_SECRET="$(cat "$AUTH_POLICY_SECRET_FILE")"
fi
export BLUE_MAIL_AUTH_POLICY_SECRET="$AUTH_POLICY_SECRET"

/usr/local/bin/blue-mail-postfix-configure-db
/usr/local/bin/blue-mail-dovecot-configure-db

# 465/587 提交端口常开。证书由 API 在 TLS 握手里按文件 mtime 热载，
# 所以运行期在 /admin 申请到证书后不需要重启容器。
: "${BLUE_MAIL_SUBMISSION_ADDR:=:587}"
: "${BLUE_MAIL_SUBMISSION_TLS_ADDR:=:465}"
# 证书路径固定指向数据目录：网页（nginx）与邮件（Postfix/Dovecot/API）共用同一份。
# 文件不存在时 API 退回 snakeoil，网页保持纯 HTTP —— 具体模式由 blue-mail-tls-apply 决定。
: "${BLUE_MAIL_TLS_CERT_FILE:=${BLUE_MAIL_DATA_DIR}/tls/fullchain.pem}"
: "${BLUE_MAIL_TLS_KEY_FILE:=${BLUE_MAIL_DATA_DIR}/tls/privkey.pem}"
export BLUE_MAIL_SUBMISSION_ADDR BLUE_MAIL_SUBMISSION_TLS_ADDR BLUE_MAIL_TLS_CERT_FILE BLUE_MAIL_TLS_KEY_FILE

# Postfix 的 myhostname 必须是域名。未配置域名或填了 IP 时 postfix 会启动失败，
# 所以这里改用占位名；IP:端口 访问仍然可用，只是外部收信要等配置域名后才生效。
POSTFIX_HOSTNAME="${BLUE_MAIL_PUBLIC_HOSTNAME}"
if [ -z "$POSTFIX_HOSTNAME" ] || printf '%s' "$POSTFIX_HOSTNAME" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}$' || printf '%s' "$POSTFIX_HOSTNAME" | grep -q ':'; then
	POSTFIX_HOSTNAME="localhost.localdomain"
	echo "warning: 未配置域名，外部收信不可用（BLUE_MAIL_PUBLIC_HOSTNAME 为空或为 IP，Postfix 使用占位名 localhost.localdomain）" >&2
fi
postconf -e "myhostname = ${POSTFIX_HOSTNAME}"
postconf -e "myorigin = ${POSTFIX_HOSTNAME}"
# TLS 证书路径由 blue-mail-tls-apply 统一写入（与 nginx 同源）。
postconf -e "virtual_transport = lmtp:inet:127.0.0.1:24"
postconf -e "milter_mail_macros = i {mail_addr} {client_addr} {client_name} {auth_authen}"
postconf -e "smtpd_milters = inet:127.0.0.1:11332"
postconf -e "non_smtpd_milters = inet:127.0.0.1:11332"
# 与 API 的 35MB 上限对齐（Postfix 默认只有 10MB）。
postconf -e "message_size_limit = 37748736"
AUTH_POLICY_HASH_NONCE="$AUTH_POLICY_HASH_NONCE" sh /usr/local/bin/blue-mail-configure-auth-policy
if [ -f /etc/rspamd/local.d/options.inc ]; then
	sed -i "s#__BLUE_MAIL_RSPAMD_DNS__#${BLUE_MAIL_RSPAMD_DNS}#" /etc/rspamd/local.d/options.inc
fi
if [ -n "$BLUE_MAIL_REDIS_ADDR" ] && [ -f /etc/rspamd/local.d/redis.conf ]; then
	sed -i "s#__BLUE_MAIL_REDIS_ADDR__#${BLUE_MAIL_REDIS_ADDR}#" /etc/rspamd/local.d/redis.conf
else
	# 没有配 Redis 就把这两份配置摘掉，避免 rspamd 启动时刷一堆 init 失败日志
	rm -f /etc/rspamd/local.d/redis.conf /etc/rspamd/local.d/classifier-bayes.conf
fi

# Rspamd DKIM keys are exported after API seed/migrations are complete.
/usr/local/bin/blue-mail-api >/tmp/blue-mail-api-bootstrap.log 2>&1 &
bootstrap_pid=$!
bootstrap_ready=0
for i in $(seq 1 900); do
	if ! kill -0 "$bootstrap_pid" 2>/dev/null; then
		echo "error: LapisMail API bootstrap exited before becoming ready" >&2
		cat /tmp/blue-mail-api-bootstrap.log >&2 || true
		exit 1
	fi
	if /usr/local/bin/blue-mail-healthcheck --api-only >/dev/null 2>&1; then
		bootstrap_ready=1
		break
	fi
	sleep 1
done
if [ "$bootstrap_ready" -ne 1 ]; then
	echo "error: LapisMail API database bootstrap did not become ready" >&2
	cat /tmp/blue-mail-api-bootstrap.log >&2 || true
	kill "$bootstrap_pid" 2>/dev/null || true
	wait "$bootstrap_pid" 2>/dev/null || true
	exit 1
fi
kill "$bootstrap_pid" 2>/dev/null || true
wait "$bootstrap_pid" 2>/dev/null || true

# 等 API 完成建表并退出后再为本机投递和认证建索引，避免与迁移争抢写锁。
# 索引不可用时沿用原查询，不能因此阻止邮件服务启动。
case "$BLUE_MAIL_DB_DRIVER" in
sqlite|sqlite3)
	if [ -s "$BLUE_MAIL_DB_PATH" ]; then
		if ! sqlite3 -bail "$BLUE_MAIL_DB_PATH" < /usr/local/share/blue-mail/mail-lookup-indexes.sql; then
			echo "warning: failed to prepare Postfix and Dovecot lookup indexes" >&2
		fi
	fi
	;;
esac

# 域名可能是在后台保存进 DB 的，重启后 env 仍为空；用 DB 里的值覆盖占位名，
# 否则重建容器后 Postfix 又退回 localhost.localdomain、nginx 丢 80→443 跳转。
case "$BLUE_MAIL_DB_DRIVER" in
sqlite|sqlite3)
	if [ -f "$BLUE_MAIL_DB_PATH" ]; then
		hostname_read_attempt=1
		while ! DB_PUBLIC_HOSTNAME="$(sqlite3 -cmd '.timeout 5000' "$BLUE_MAIL_DB_PATH" "SELECT value FROM system_settings WHERE \"key\"='publicHostname' LIMIT 1;" 2>/dev/null)"; do
			if [ "$hostname_read_attempt" -ge 3 ]; then
				echo "error: failed to read persisted public hostname after 3 attempts" >&2
				exit 1
			fi
			echo "warning: failed to read persisted public hostname; retrying" >&2
			hostname_read_attempt=$((hostname_read_attempt + 1))
			sleep 1
		done
		if [ -n "$DB_PUBLIC_HOSTNAME" ]; then
			BLUE_MAIL_PUBLIC_HOSTNAME="$DB_PUBLIC_HOSTNAME"
			export BLUE_MAIL_PUBLIC_HOSTNAME
		fi
	fi
	;;
esac

/usr/local/bin/blue-mail-rspamd-sync-dkim --once || true

# 选定 nginx 配置（http / https）并把证书路径写进 Postfix 与 Dovecot。
# 此时服务都还没启动，脚本只落配置不 reload。
/usr/local/bin/blue-mail-tls-apply

postfix check
rm -f /var/spool/postfix/pid/master.pid
exec /usr/bin/supervisord -c /etc/supervisor/conf.d/blue-mail.conf
