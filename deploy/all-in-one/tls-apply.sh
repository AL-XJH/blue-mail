#!/bin/sh
# 让 /data/tls 下的证书同时生效到网页（nginx）与邮件（Postfix / Dovecot）。
#
# 调用时机：
#   - 容器启动时由 entrypoint 传 --startup：只写配置，服务还没起来，不需要 reload；
#   - 证书保存/签发成功后由 API 调用：写配置并 reload 正在运行的服务。
#
# 判定有证书的条件是 $BLUE_MAIL_DATA_DIR/tls/fullchain.pem 与 privkey.pem 都可读，
# 或 .env 里显式指定的两个路径可读。都没有时退回镜像自带的 snakeoil，网页走纯 HTTP。
set -eu
case "${1:-}" in
	--startup) reload=no ;;
	'') reload=yes ;;
	*) echo 'usage: blue-mail-tls-apply [--startup]' >&2; exit 1 ;;
esac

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

# 配置校验会读取正式路径。持有目录锁直到所有服务处理完毕，避免并发
# 申请或续期时，较早的失败请求把较新的有效配置回滚掉。
CONFIG_LINK=
if [ -L "$TARGET" ]; then
	CONFIG_LINK=$TARGET
	TARGET=$(readlink -f -- "$TARGET")
fi
CONF_DIR=$(dirname -- "$TARGET")
mkdir -p -- "$CONF_DIR"
exec 9<"$CONF_DIR"
flock -w 10 -x 9 || { echo 'error: 等待 TLS 配置锁超时' >&2; exit 1; }

# flock 锁住目录 inode。配置目录换名后，回滚和清理仍须留在原目录，
# 同时禁止通过已经指向别处的正式路径校验或重载 nginx。
LOCKED_DIR=/proc/self/fd/9
CONFIG_PATH=$TARGET
TARGET="$LOCKED_DIR/${CONFIG_PATH##*/}"
check_location() {
	if [ "$CONF_DIR" -ef "$LOCKED_DIR" ] &&
		{ [ -z "$CONFIG_LINK" ] || [ "$(readlink -f -- "$CONFIG_LINK")" = "$CONFIG_PATH" ]; }; then
		return 0
	fi
	echo 'error: nginx 配置目录或链接已被替换，取消重载' >&2
	return 1
}
check_location

CERT=""
KEY=""
# API 逐个替换证书和私钥，外部续期也不持有 nginx 目录锁。记录参与选择的
# 文件（含缺失状态），跟随外部证书链接，避免校验与重载使用不同版本。
version_format='%d:%i:%f:%u:%g:%s:%y|%z'
pair_version() {
	for file do
		if [ -e "$file" ]; then
			stat -Lc "$version_format" -- "$file" || return 1
		elif [ -L "$file" ]; then
			echo dangling
		else
			echo absent
		fi
	done
}
managed=$(pair_version "$TLS_DIR/fullchain.pem" "$TLS_DIR/privkey.pem")
external=
same_pair() {
	current=$(pair_version "$2" "$3") && [ "$1" = "$current" ]
}
check_pair() {
	if same_pair "$managed" "$TLS_DIR/fullchain.pem" "$TLS_DIR/privkey.pem" &&
		{ [ -z "$external" ] || same_pair "$external" "$external_cert" "$external_key"; }; then
		return 0
	fi
	echo 'error: TLS 证书或私钥在应用期间发生变化，请重新应用' >&2
	return 1
}
select_pair() {
	# FIFO 也可读，但打开它会令容器启动一直等待写入者。
	if [ -f "$1" ] && [ -r "$1" ] && [ -f "$2" ] && [ -r "$2" ]; then
		CERT=$1
		KEY=$2
		return
	fi
	# 后台主动关闭证书时两个文件都会删除。部分缺失、悬空链接等错误
	# 不能让正在提供 HTTPS 的服务切换到 HTTP。
	if [ "$reload" = yes ] && { [ -e "$1" ] || [ -L "$1" ] || [ -e "$2" ] || [ -L "$2" ]; }; then
		echo 'error: TLS 证书或私钥缺失、不可读或不是普通文件，取消重载' >&2
		exit 1
	fi
}
select_pair "$TLS_DIR/fullchain.pem" "$TLS_DIR/privkey.pem"
# entrypoint 会把空值补成托管路径。只有这对路径同时缺失才表示主动关闭。
# 外部证书挂载整体消失时，两个文件都不存在，不能因此把线上服务切回 HTTP。
external_cert="${BLUE_MAIL_TLS_CERT_FILE:-$TLS_DIR/fullchain.pem}"
external_key="${BLUE_MAIL_TLS_KEY_FILE:-$TLS_DIR/privkey.pem}"
if [ -z "$CERT" ] && [ "$external_cert" != "$SNAKEOIL_CERT" ] &&
	{ [ "$external_cert" != "$TLS_DIR/fullchain.pem" ] || [ "$external_key" != "$TLS_DIR/privkey.pem" ]; }; then
	external=$(pair_version "$external_cert" "$external_key")
	select_pair "$external_cert" "$external_key"
	if [ "$reload" = yes ] && [ -z "$CERT" ]; then
		echo 'error: 外部 TLS 证书和私钥不可用，取消重载' >&2
		exit 1
	fi
fi

# 证书文件可读不代表能用：损坏/空文件/私钥与证书不配对都会让 nginx -t
# 失败，entrypoint 随之退出、容器重启循环，后台也进不去换证书。发现坏证书
# 直接退回 http + snakeoil（Postfix/Dovecot 用 snakeoil），保留后台可修复。
if [ -n "$CERT" ]; then
	# 服务没有交互式口令输入，且命令失败时不能使用已经写出的部分公钥。
	check_pair
	if ! CERT_PUB="$(openssl x509 -in "$CERT" -noout -pubkey 2>/dev/null)" ||
		! check_pair ||
		! KEY_PUB="$(openssl pkey -in "$KEY" -passin pass: -pubout 2>/dev/null)" ||
		[ -z "$CERT_PUB" ] || [ "$CERT_PUB" != "$KEY_PUB" ]; then
		if [ "$reload" = yes ]; then
			echo 'error: TLS 证书/私钥损坏或不配对，取消重载' >&2
			exit 1
		fi
		echo "warning: TLS 证书/私钥损坏或不配对，回退到 HTTP + snakeoil：$CERT" >&2
		CERT=""
		KEY=""
	fi
fi

# 临时文件与正式配置在同一文件系统中，且不匹配 nginx 的 *.conf。
STAGE_PATH=$(mktemp -d -- "$LOCKED_DIR/.blue-mail-tls.XXXXXX")
# The configuration lock cannot prevent an external rename of the staging
# directory. Keep reads and writes on the original inode, including rollback.
exec 8<"$STAGE_PATH"
STAGE=/proc/self/fd/8
stage_unchanged() {
	[ ! -L "$STAGE_PATH" ] && [ "$STAGE_PATH" -ef "$STAGE" ]
}
check_stage() {
	if stage_unchanged; then return 0; fi
	echo 'error: nginx 配置临时目录已被替换，保留现场' >&2
	return 1
}
TMP_CONF="$STAGE/new"
BACKUP="$STAGE/old"
# 目录锁只约束协作的调用者。记录文件身份和纳秒时间，避免覆盖编辑器
# 在渲染或 nginx 校验期间发布的新配置（包括原地修改和主动删除）。
config_version() {
	[ ! -L "$1" ] || return 1
	if [ ! -e "$1" ]; then printf 'absent'; return; fi
	[ -f "$1" ] && stat -c "$version_format" -- "$1"
}
check_config() {
	if current=$(config_version "$TARGET") && [ "$current" = "$1" ]; then return 0; fi
	echo 'error: nginx 配置已被外部修改，保留现场' >&2
	return 1
}
rollback=no
cleanup() {
	if [ "$rollback" = yes ] && check_config "$published"; then
		if [ -f "$BACKUP" ]; then
			mv -fT -- "$BACKUP" "$TARGET" || {
				echo "error: nginx 配置回滚失败，原文件保留在 $(readlink -f -- "$BACKUP")" >&2
				return 1
			}
		else
			rm -f -- "$TARGET"
		fi
	fi
	if stage_unchanged; then rm -rf -- "$STAGE_PATH"; fi
}
trap cleanup EXIT
check_stage
original=$(config_version "$TARGET") || { echo 'error: nginx 配置必须是普通文件' >&2; exit 1; }
if [ "$original" != absent ]; then
	cp -p -- "$TARGET" "$BACKUP"
fi

ACME_ROOT="$DATA_DIR/acme"
# nginx 的路径参数需加引号，且不能把字面路径解释成变量或转义序列。
# sed 替换串还会将 & 展开为匹配到的占位符，Dovecot 也需用转义后的值。
path_replacement() {
	case "$1" in
		*'"'*|*\\*|*'$'*|*[[:cntrl:]]*) echo 'error: TLS 或 ACME 路径包含不支持的字符' >&2; return 1 ;;
	esac
	printf '%s\n' "$1" | sed 's/[#&]/\\&/g'
}
acme_path=$(path_replacement "$ACME_ROOT")
mkdir -p -- "$ACME_ROOT"

MODE=http
if [ -n "$CERT" ]; then
	MODE=https
	cert_path=$(path_replacement "$CERT")
	key_path=$(path_replacement "$KEY")
	sed -e "s#__BLUE_MAIL_CERT__#\"$cert_path\"#g" -e "s#__BLUE_MAIL_KEY__#\"$key_path\"#g" \
		-e "s#__BLUE_MAIL_ACME_ROOT__#\"$acme_path\"#g" \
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
	sed -e "s#__BLUE_MAIL_ACME_ROOT__#\"$acme_path\"#g" \
		"$TEMPLATES/nginx-http.conf" >"$TMP_CONF"
fi

if [ -f "$BACKUP" ]; then
	chown --reference="$BACKUP" "$TMP_CONF"
	chmod --reference="$BACKUP" "$TMP_CONF"
else
	chmod 600 "$TMP_CONF"
fi
prepared=$(config_version "$TMP_CONF")
check_pair
check_location
check_stage
check_config "$original"
if [ "$original" = absent ]; then
	mv -nT -- "$TMP_CONF" "$TARGET"
	[ ! -e "$TMP_CONF" ] || { echo 'error: nginx 配置已被其他进程创建' >&2; exit 1; }
else
	mv -fT -- "$TMP_CONF" "$TARGET"
fi
# rename 会改变 ctime，发布后重新记录，其他字段应与临时文件一致。
published=$(config_version "$TARGET")
[ "${published%|*}" = "${prepared%|*}" ] || { echo 'error: nginx 配置发布期间发生变化' >&2; exit 1; }
rollback=yes
check_generation() {
	check_pair
	check_location
	check_stage
	check_config "$published"
}
check_generation
if ! nginx_check="$(nginx -t 2>&1)"; then
	echo "error: nginx 配置校验失败，保留原来的配置" >&2
	printf '%s\n' "$nginx_check" >&2
	exit 1
fi

check_generation
if [ "$reload" = yes ]; then
	nginx -s reload || { echo "error: nginx reload 失败，回滚配置" >&2; exit 1; }
fi
# nginx 已接受重载，此后单独恢复磁盘文件会让运行状态与配置不一致。
rollback=no
if [ "$reload" = yes ]; then check_generation; fi

postconf -e "myhostname = ${POSTFIX_HOSTNAME}"
postconf -e "myorigin = ${POSTFIX_HOSTNAME}"
if [ "$MODE" = https ]; then
	postconf -e "smtpd_tls_cert_file = $CERT"
	postconf -e "smtpd_tls_key_file = $KEY"
	sed -i -e "s#^ssl_server_cert_file = .*#ssl_server_cert_file = $cert_path#" \
		-e "s#^ssl_server_key_file = .*#ssl_server_key_file = $key_path#" /etc/dovecot/dovecot.conf
else
	postconf -e "smtpd_tls_cert_file = $SNAKEOIL_CERT"
	postconf -e "smtpd_tls_key_file = $SNAKEOIL_KEY"
	sed -i "s#^ssl_server_cert_file = .*#ssl_server_cert_file = $SNAKEOIL_CERT#" /etc/dovecot/dovecot.conf
	sed -i "s#^ssl_server_key_file = .*#ssl_server_key_file = $SNAKEOIL_KEY#" /etc/dovecot/dovecot.conf
fi

# 运行时让各服务自己的管理命令确认重载，不能凭遗留的 PID 向无关进程发信号。
# 即使一方失败，仍让另一方加载新证书，并向 API 报告失败。
if [ "$reload" = yes ]; then
	check_generation
	failed=no
	if ! postfix reload >/dev/null 2>&1; then
		echo 'error: postfix reload 失败' >&2
		failed=yes
	fi
	check_generation
	if ! doveadm reload >/dev/null 2>&1; then
		echo 'error: doveadm reload 失败' >&2
		failed=yes
	fi
	[ "$failed" = no ] || exit 1
fi

check_generation
if [ "$MODE" = https ]; then
	EXPIRES="$(openssl x509 -enddate -noout -in "$CERT" 2>/dev/null | cut -d= -f2 || true)"
	check_generation
	echo "tls: 模式=https 证书=$CERT 私钥=$KEY 域名=${HOSTNAME:-未配置} 到期=${EXPIRES:-未知}"
else
	echo "tls: 模式=http（未找到证书，网页走 http；snakeoil 仅用于内部服务）"
fi
