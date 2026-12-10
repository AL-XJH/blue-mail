#!/bin/sh
set -eu
: "${BLUE_MAIL_PUBLIC_HOSTNAME:=mail.example.com}"
: "${BLUE_MAIL_TLS_CERT_FILE:=}"
: "${BLUE_MAIL_TLS_KEY_FILE:=}"
TLS_CERT=/etc/ssl/certs/ssl-cert-snakeoil.pem
TLS_KEY=/etc/ssl/private/ssl-cert-snakeoil.key
if [ -n "$BLUE_MAIL_TLS_CERT_FILE" ] || [ -n "$BLUE_MAIL_TLS_KEY_FILE" ]; then
	if [ -f "$BLUE_MAIL_TLS_CERT_FILE" ] && [ -f "$BLUE_MAIL_TLS_KEY_FILE" ]; then
		TLS_CERT="$BLUE_MAIL_TLS_CERT_FILE"
		TLS_KEY="$BLUE_MAIL_TLS_KEY_FILE"
	else
		echo "warning: BLUE_MAIL_TLS_CERT_FILE/BLUE_MAIL_TLS_KEY_FILE not readable; using snakeoil localhost certificate" >&2
	fi
fi
postconf -e "myhostname = ${BLUE_MAIL_PUBLIC_HOSTNAME}"
postconf -e "myorigin = ${BLUE_MAIL_PUBLIC_HOSTNAME}"
postconf -e "smtpd_tls_cert_file = ${TLS_CERT}"
postconf -e "smtpd_tls_key_file = ${TLS_KEY}"
postconf -e "milter_mail_macros = i {mail_addr} {client_addr} {client_name} {auth_authen}"
postconf -e "smtpd_milters = inet:rspamd:11332"
postconf -e "non_smtpd_milters = inet:rspamd:11332"
# Split 部署里 API 在另一个容器，默认 mynetworks 只含本机地址，
# API 投递会被 554 Relay access denied 拒掉。
postconf -e "mynetworks_style = subnet"
postconf -e "message_size_limit = 37748736"
# 硬重启/宿主崩溃后 /var/spool/postfix/pid/master.pid 可能残留，Postfix 会认为
# 已有实例在跑而直接退出，容器看起来一直 unhealthy。all-in-one 的 supervisord
# 也是先 rm 再起。
rm -f /var/spool/postfix/pid/master.pid
postfix check
exec postfix start-fg
