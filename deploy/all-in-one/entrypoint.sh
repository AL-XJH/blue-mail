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
	od -An -tx1 -N32 /dev/urandom | tr -d ' \n' >"$AUTH_POLICY_NONCE_FILE"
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
	od -An -tx1 -N32 /dev/urandom | tr -d ' \n' >"$AUTH_POLICY_SECRET_FILE"
	chmod 600 "$AUTH_POLICY_SECRET_FILE" 2>/dev/null || true
	AUTH_POLICY_SECRET="$(cat "$AUTH_POLICY_SECRET_FILE")"
fi
export BLUE_MAIL_AUTH_POLICY_SECRET="$AUTH_POLICY_SECRET"
AUTH_POLICY_URL="${BLUE_MAIL_AUTH_POLICY_URL:-http://127.0.0.1:8080/auth-policy}"
case "$AUTH_POLICY_URL" in
*\?*) AUTH_POLICY_SEP='&' ;;
*) AUTH_POLICY_SEP='?' ;;
esac
# #8：同 dovecot 入口，只接受 URL 安全字符。
case "$AUTH_POLICY_SECRET" in
*[!A-Za-z0-9._~-]*)
	echo "error: BLUE_MAIL_AUTH_POLICY_SECRET may only contain [A-Za-z0-9._~-]" >&2
	exit 1
	;;
esac
AUTH_POLICY_SECRET_SED="$(printf '%s' "$AUTH_POLICY_SECRET" | sed 's/[&#]/\\&/g')"

/usr/local/bin/blue-mail-postfix-configure-db
/usr/local/bin/blue-mail-dovecot-configure-db

TLS_CERT=/etc/ssl/certs/ssl-cert-snakeoil.pem
TLS_KEY=/etc/ssl/private/ssl-cert-snakeoil.key
if [ -n "$BLUE_MAIL_TLS_CERT_FILE" ] || [ -n "$BLUE_MAIL_TLS_KEY_FILE" ]; then
	if [ -f "$BLUE_MAIL_TLS_CERT_FILE" ] && [ -f "$BLUE_MAIL_TLS_KEY_FILE" ]; then
		TLS_CERT="$BLUE_MAIL_TLS_CERT_FILE"
		TLS_KEY="$BLUE_MAIL_TLS_KEY_FILE"
		: "${BLUE_MAIL_SUBMISSION_ADDR:=:587}"
		: "${BLUE_MAIL_SUBMISSION_TLS_ADDR:=:465}"
	else
		echo "warning: BLUE_MAIL_TLS_CERT_FILE/BLUE_MAIL_TLS_KEY_FILE not readable; using snakeoil localhost certificate" >&2
	fi
fi
if [ -n "$BLUE_MAIL_SUBMISSION_ADDR$BLUE_MAIL_SUBMISSION_TLS_ADDR" ] && { [ "$TLS_CERT" = "/etc/ssl/certs/ssl-cert-snakeoil.pem" ] || [ "$TLS_KEY" = "/etc/ssl/private/ssl-cert-snakeoil.key" ]; }; then
	echo "warning: SMTP submission disabled because BLUE_MAIL_TLS_CERT_FILE/BLUE_MAIL_TLS_KEY_FILE are not configured with readable certificate files" >&2
	BLUE_MAIL_SUBMISSION_ADDR=""
	BLUE_MAIL_SUBMISSION_TLS_ADDR=""
fi
export BLUE_MAIL_SUBMISSION_ADDR BLUE_MAIL_SUBMISSION_TLS_ADDR

# Postfix 的 myhostname 必须是域名。未配置域名或填了 IP 时 postfix 会启动失败，
# 所以这里改用占位名；IP:端口 访问仍然可用，只是外部收信要等配置域名后才生效。
POSTFIX_HOSTNAME="${BLUE_MAIL_PUBLIC_HOSTNAME}"
if [ -z "$POSTFIX_HOSTNAME" ] || printf '%s' "$POSTFIX_HOSTNAME" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}$' || printf '%s' "$POSTFIX_HOSTNAME" | grep -q ':'; then
	POSTFIX_HOSTNAME="localhost.localdomain"
	echo "warning: 未配置域名，外部收信不可用（BLUE_MAIL_PUBLIC_HOSTNAME 为空或为 IP，Postfix 使用占位名 localhost.localdomain）" >&2
fi
postconf -e "myhostname = ${POSTFIX_HOSTNAME}"
postconf -e "myorigin = ${POSTFIX_HOSTNAME}"
postconf -e "smtpd_tls_cert_file = ${TLS_CERT}"
postconf -e "smtpd_tls_key_file = ${TLS_KEY}"
postconf -e "virtual_transport = lmtp:inet:127.0.0.1:24"
postconf -e "milter_mail_macros = i {mail_addr} {client_addr} {client_name} {auth_authen}"
postconf -e "smtpd_milters = inet:127.0.0.1:11332"
postconf -e "non_smtpd_milters = inet:127.0.0.1:11332"
# 与 API 的 35MB 上限对齐（Postfix 默认只有 10MB）。
postconf -e "message_size_limit = 37748736"
sed -i "s#^ssl_server_cert_file = .*#ssl_server_cert_file = ${TLS_CERT}#" /etc/dovecot/dovecot.conf
sed -i "s#^ssl_server_key_file = .*#ssl_server_key_file = ${TLS_KEY}#" /etc/dovecot/dovecot.conf
sed -i "s#^auth_policy_hash_nonce = .*#auth_policy_hash_nonce = ${AUTH_POLICY_HASH_NONCE}#" /etc/dovecot/dovecot.conf
sed -i "s#^auth_policy_server_url = .*#auth_policy_server_url = ${AUTH_POLICY_URL}${AUTH_POLICY_SEP}key=${AUTH_POLICY_SECRET_SED}#" /etc/dovecot/dovecot.conf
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
	if curl --fail --silent --show-error http://127.0.0.1:8080/healthz >/dev/null 2>&1; then
		bootstrap_ready=1
		break
	fi
	sleep 1
done
if [ "$bootstrap_ready" -ne 1 ]; then
	echo "error: BlueMail API database bootstrap did not become ready" >&2
	cat /tmp/blue-mail-api-bootstrap.log >&2 || true
	kill "$bootstrap_pid" 2>/dev/null || true
	wait "$bootstrap_pid" 2>/dev/null || true
	exit 1
fi
kill "$bootstrap_pid" 2>/dev/null || true
wait "$bootstrap_pid" 2>/dev/null || true

/usr/local/bin/blue-mail-rspamd-sync-dkim --once || true

postfix check
rm -f /var/spool/postfix/pid/master.pid
exec /usr/bin/supervisord -c /etc/supervisor/conf.d/blue-mail.conf
