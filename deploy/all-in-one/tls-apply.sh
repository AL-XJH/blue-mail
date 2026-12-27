#!/bin/sh
# 让 /data/tls 下的证书同时生效到网页（nginx）与邮件（Postfix / Dovecot）。
#
# 调用时机：
#   - 容器启动时由 entrypoint 调用：只写配置，服务还没起来，不需要 reload；
#   - 证书保存/签发成功后由 API 调用：写配置并 reload 正在运行的服务。
#
# 判定有证书的条件是 $BLUE_MAIL_DATA_DIR/tls/fullchain.pem 与 privkey.pem 都可读，
# 或 .env 里显式指定的两个路径可读。都没有时退回镜像自带的 snakeoil，网页走纯 HTTP。
set -eu

DATA_DIR="${BLUE_MAIL_DATA_DIR:-/data}"
TLS_DIR="$DATA_DIR/tls"
HOSTNAME="${BLUE_MAIL_PUBLIC_HOSTNAME:-}"
TEMPLATES="${BLUE_MAIL_NGINX_TEMPLATES:-/etc/nginx/templates}"
TARGET="${BLUE_MAIL_NGINX_CONF:-/etc/nginx/conf.d/default.conf}"

# HTTP 跳转需要使用 Compose 发布到宿主机的 HTTPS 端口。
HTTPS_PORT="${BLUE_MAIL_HTTPS_PORT:-443}"
case "$HTTPS_PORT" in
	*[!0-9]* | 0* | ??????*) HTTPS_PORT=invalid ;;
esac
if [ "$HTTPS_PORT" = invalid ] || [ "$HTTPS_PORT" -gt 65535 ]; then
	echo "error: BLUE_MAIL_HTTPS_PORT 必须是 1 到 65535 的端口号" >&2
	exit 1
fi
HTTPS_SUFFIX=""
if [ "$HTTPS_PORT" != 443 ]; then HTTPS_SUFFIX=":$HTTPS_PORT"; fi

SNAKEOIL_CERT=/etc/ssl/certs/ssl-cert-snakeoil.pem
SNAKEOIL_KEY=/etc/ssl/private/ssl-cert-snakeoil.key

# 后台保存域名时 API 会带着 BLUE_MAIL_PUBLIC_HOSTNAME 重新调用本脚本，
# 所以这里同步修改 Postfix 的 EHLO/Message-ID 主机名，不只停留在启动时的 env。
POSTFIX_HOSTNAME="$HOSTNAME"
if [ -z "$POSTFIX_HOSTNAME" ] || printf '%s' "$POSTFIX_HOSTNAME" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}$' || printf '%s' "$POSTFIX_HOSTNAME" | grep -q ':'; then
	POSTFIX_HOSTNAME="localhost.localdomain"
fi
if command -v postconf >/dev/null 2>&1; then
	postconf -e "myhostname = ${POSTFIX_HOSTNAME}"
	postconf -e "myorigin = ${POSTFIX_HOSTNAME}"
fi

CERT=""
KEY=""
if [ -r "$TLS_DIR/fullchain.pem" ] && [ -r "$TLS_DIR/privkey.pem" ]; then
	CERT="$TLS_DIR/fullchain.pem"
	KEY="$TLS_DIR/privkey.pem"
elif [ -n "${BLUE_MAIL_TLS_CERT_FILE:-}" ] && [ -n "${BLUE_MAIL_TLS_KEY_FILE:-}" ] &&
	[ -r "$BLUE_MAIL_TLS_CERT_FILE" ] && [ -r "$BLUE_MAIL_TLS_KEY_FILE" ] &&
	[ "$BLUE_MAIL_TLS_CERT_FILE" != "$SNAKEOIL_CERT" ]; then
	CERT="$BLUE_MAIL_TLS_CERT_FILE"
	KEY="$BLUE_MAIL_TLS_KEY_FILE"
fi

# 证书文件可读不代表能用：损坏/空文件/私钥与证书不配对都会让 nginx -t
# 失败，entrypoint 随之退出、容器重启循环，后台也进不去换证书。发现坏证书
# 直接退回 http + snakeoil（Postfix/Dovecot 用 snakeoil），保留后台可修复。
if [ -n "$CERT" ]; then
	CERT_PUB="$(openssl x509 -in "$CERT" -noout -pubkey 2>/dev/null || true)"
	KEY_PUB="$(openssl pkey -in "$KEY" -pubout 2>/dev/null || true)"
	if [ -z "$CERT_PUB" ] || [ -z "$KEY_PUB" ] || [ "$CERT_PUB" != "$KEY_PUB" ]; then
		echo "warning: TLS 证书/私钥损坏或不配对，回退到 HTTP + snakeoil：$CERT" >&2
		CERT=""
		KEY=""
	fi
fi

TMP_CONF="$(mktemp)"
BACKUP=""
if [ -s "$TARGET" ]; then
	BACKUP="$(mktemp)"
	cp "$TARGET" "$BACKUP"
fi
cleanup() {
	rm -f "$TMP_CONF"
	if [ -n "$BACKUP" ]; then rm -f "$BACKUP"; fi
}
trap cleanup EXIT

ACME_ROOT="$DATA_DIR/acme"
mkdir -p "$ACME_ROOT"

MODE=http
if [ -n "$CERT" ]; then
	MODE=https
	sed -e "s#__BLUE_MAIL_CERT__#$CERT#g" -e "s#__BLUE_MAIL_KEY__#$KEY#g" \
		-e "s#__BLUE_MAIL_ACME_ROOT__#$ACME_ROOT#g" \
		-e "s#__BLUE_MAIL_HTTPS_SUFFIX__#$HTTPS_SUFFIX#g" \
		"$TEMPLATES/nginx-https.conf" >"$TMP_CONF"
	if [ -n "$HOSTNAME" ]; then
		sed -i "s#__BLUE_MAIL_HOSTNAME__#$HOSTNAME#g" "$TMP_CONF"
	else
		# 没配域名：删掉「80 跳 443」那段，IP 继续用 http 访问。
		sed -i '/# BEGIN BLUE-MAIL-REDIRECT/,/# END BLUE-MAIL-REDIRECT/d' "$TMP_CONF"
		sed -i "s#__BLUE_MAIL_HOSTNAME__#_#g" "$TMP_CONF"
	fi
else
	sed -e "s#__BLUE_MAIL_ACME_ROOT__#$ACME_ROOT#g" \
		"$TEMPLATES/nginx-http.conf" >"$TMP_CONF"
fi

mkdir -p "$(dirname "$TARGET")"
cp "$TMP_CONF" "$TARGET"

if ! nginx_check="$(nginx -t 2>&1)"; then
	echo "error: nginx 配置校验失败，保留原来的配置" >&2
	printf '%s\n' "$nginx_check" >&2
	if [ -n "$BACKUP" ]; then
		cp "$BACKUP" "$TARGET"
	else
		rm -f "$TARGET"
	fi
	exit 1
fi

NGINX_PID="$(cat /run/nginx.pid 2>/dev/null || true)"
if [ -n "$NGINX_PID" ] && kill -0 "$NGINX_PID" 2>/dev/null; then
	nginx -s reload || echo "warning: nginx reload 失败" >&2
fi

if [ "$MODE" = https ]; then
	postconf -e "smtpd_tls_cert_file = $CERT"
	postconf -e "smtpd_tls_key_file = $KEY"
	sed -i "s#^ssl_server_cert_file = .*#ssl_server_cert_file = $CERT#" /etc/dovecot/dovecot.conf
	sed -i "s#^ssl_server_key_file = .*#ssl_server_key_file = $KEY#" /etc/dovecot/dovecot.conf
else
	postconf -e "smtpd_tls_cert_file = $SNAKEOIL_CERT"
	postconf -e "smtpd_tls_key_file = $SNAKEOIL_KEY"
	sed -i "s#^ssl_server_cert_file = .*#ssl_server_cert_file = $SNAKEOIL_CERT#" /etc/dovecot/dovecot.conf
	sed -i "s#^ssl_server_key_file = .*#ssl_server_key_file = $SNAKEOIL_KEY#" /etc/dovecot/dovecot.conf
fi

# 主机名或证书都可能变化，两个服务都要热载；启动阶段 pid 不存在时跳过。
if [ -s /var/spool/postfix/pid/master.pid ]; then
	postfix reload >/dev/null 2>&1 || echo "warning: postfix reload 失败" >&2
fi
if [ -s /var/run/dovecot/master.pid ] || [ -s /run/dovecot/master.pid ]; then
	if ! doveadm reload >/dev/null 2>&1; then
		PID_FILE=/var/run/dovecot/master.pid
		[ -s "$PID_FILE" ] || PID_FILE=/run/dovecot/master.pid
		kill -HUP "$(cat "$PID_FILE")" 2>/dev/null || true
	fi
fi

if [ "$MODE" = https ]; then
	EXPIRES="$(openssl x509 -enddate -noout -in "$CERT" 2>/dev/null | cut -d= -f2 || true)"
	echo "tls: 模式=https 证书=$CERT 私钥=$KEY 域名=${HOSTNAME:-未配置} 到期=${EXPIRES:-未知}"
else
	echo "tls: 模式=http（未找到证书，网页走 http；snakeoil 仅用于内部服务）"
fi
