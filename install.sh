#!/usr/bin/env bash
# BlueMail 一键安装脚本（单容器版）
#
# 干净主机上直接执行：
#   curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
#
# 非交互安装（所有参数走环境变量，适合脚本化/自动化）：
#   BLUE_MAIL_ADMIN_EMAIL=admin@example.com \
#   curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
#
# 升级已有安装（保留 .env，自动备份 .env/compose，拉新镜像并重启）：
#   curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash -s -- upgrade
#   curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash -s -- upgrade v1.1.13
#
# 默认占用宿主 80 与 443：装完用 http://<本机IP> 访问即可登录。
# 域名、证书（HTTP-01 或 DNS-01 自动签发）与续期在后台 /admin「域名证书」里配置；
# 签好证书后同一个 443 端口直接提供 https，邮件服务（Postfix/Dovecot/提交端口）共用同一份证书。
#
# 主要环境变量：
#   BLUE_MAIL_VERSION        镜像版本（默认用脚本内置版本），决定拉取 COMPOSE/ENV 与镜像 tag
#   BLUE_MAIL_DIR            安装目录（默认 /opt/blue-mail）
#   BLUE_MAIL_HOSTNAME       邮件域名（可选，如 mail.example.com；不填则之后在后台配置）
#   BLUE_MAIL_PUBLIC_BASE_URL 访问地址（默认 http://<本机IP>，端口非 80 时自动带上）
#   BLUE_MAIL_ADMIN_EMAIL    初始管理员邮箱（默认 admin@blue-mail.local）
#   BLUE_MAIL_ADMIN_PASSWORD 初始管理员密码（留空则随机生成并回显一次）
#   BLUE_MAIL_HTTP_PORT      宿主 HTTP 端口（默认 80，映射到容器 80；被占用时改成别的）
#   BLUE_MAIL_HTTPS_PORT     宿主 HTTPS 端口（默认 443，映射到容器 443）
#   BLUE_MAIL_RAW_BASE       下载源前缀（调试用，默认 GitHub raw）
#   BLUE_MAIL_IMAGE          直接指定镜像（默认 ghcr.io/al-xjh/blue-mail:$BLUE_MAIL_VERSION）
set -euo pipefail
umask 077

REPO="AL-XJH/blue-mail"
VERSION="${BLUE_MAIL_VERSION:-v1.1.33}"
DIR="${BLUE_MAIL_DIR:-/opt/blue-mail}"
HTTP_PORT="${BLUE_MAIL_HTTP_PORT:-80}"
HTTPS_PORT="${BLUE_MAIL_HTTPS_PORT:-443}"
IMAGE="${BLUE_MAIL_IMAGE:-ghcr.io/al-xjh/blue-mail:${VERSION}}"
RAW="${BLUE_MAIL_RAW_BASE:-https://raw.githubusercontent.com/${REPO}/${VERSION}}"

# 子命令：默认 install；upgrade 用于升级已有安装，可带目标版本号。
ACTION="${1:-install}"
case "$ACTION" in
upgrade | --upgrade)
	ACTION="upgrade"
	shift || true
	if [ -n "${1:-}" ]; then
		VERSION="$1"
		IMAGE="${BLUE_MAIL_IMAGE:-ghcr.io/al-xjh/blue-mail:${VERSION}}"
		RAW="${BLUE_MAIL_RAW_BASE:-https://raw.githubusercontent.com/${REPO}/${VERSION}}"
	fi
	;;
install | --install)
	ACTION="install"
	;;
*)
	printf '错误：未知参数 %s（用法：install.sh [upgrade [版本]]）\n' "$ACTION" >&2
	exit 1
	;;
esac

say() { printf '%s\n' "$*"; }
die() { printf '错误：%s\n' "$*" >&2; exit 1; }
step() { printf '\n==> %s\n' "$*"; }

# ---------- 1. 运行环境 ----------
step "检查 Docker"

if ! command -v docker >/dev/null 2>&1; then
	if [ -r /dev/tty ]; then
		printf '未检测到 Docker，是否用官方脚本安装（Debian/Ubuntu/CentOS 适用）？[Y/n] '
		read -r ans < /dev/tty || ans="y"
		case "${ans:-y}" in
			n|N|no|NO) die "请先安装 Docker Engine 与 Docker Compose v2" ;;
		esac
		curl -fsSL https://get.docker.com | sh
	else
		die "未检测到 Docker，请先安装 Docker Engine 与 Compose v2"
	fi
fi

SUDO=""
if ! docker info >/dev/null 2>&1; then
	if [ "$(id -u)" = 0 ]; then
		systemctl start docker >/dev/null 2>&1 || true
		docker info >/dev/null 2>&1 || die "docker 已安装但守护进程不可用（systemctl start docker 失败）"
	elif command -v sudo >/dev/null 2>&1 && sudo -n docker info >/dev/null 2>&1; then
		SUDO="sudo -n"
	else
		die "当前用户无权访问 docker：请用 root 执行，或把用户加入 docker 组后重登"
	fi
fi

$SUDO docker compose version >/dev/null 2>&1 || die "未检测到 Docker Compose v2 插件（docker compose）"

# ---------- 2. 取文件（本地仓库 or 远程 tag） ----------
SELF="${BASH_SOURCE[0]:-}"
SRC=""
if [ -n "$SELF" ] && [ -f "$SELF" ]; then
	SCRIPT_DIR="$(cd "$(dirname "$SELF")" && pwd)"
	if [ -f "${SCRIPT_DIR}/deploy/docker-compose.yml" ] && [ -f "${SCRIPT_DIR}/deploy/.env.example" ]; then
		SRC="${SCRIPT_DIR}/deploy"
	fi
fi

fetch() { # url dest
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL "$1" -o "$2"
	else
		wget -qO "$2" "$1"
	fi
}

if [ "$ACTION" = "upgrade" ]; then
	step "准备升级目录 ${DIR}"
	[ -f "${DIR}/.env" ] || die "未找到 ${DIR}/.env，无法升级；请先执行全新安装（或设置 BLUE_MAIL_DIR）"
	cd "$DIR"
	BACKUP_DIR="${HOME:-/root}/blue-mail-backup-$(date +%Y%m%d-%H%M%S)"
	mkdir -p "$BACKUP_DIR"
	cp -a .env docker-compose.yml docker-compose.override.yml "$BACKUP_DIR/" 2>/dev/null || true
	OLD_IMAGE="$(sed -n 's/^BLUE_MAIL_IMAGE=//p' .env | head -n1)"
	say "已备份 .env 与 compose 到 ${BACKUP_DIR}"
else
	step "准备安装目录 ${DIR}"
	mkdir -p "$DIR"
	cd "$DIR"
fi

if [ -n "$SRC" ]; then
	cp "${SRC}/docker-compose.yml" ./docker-compose.yml
	cp "${SRC}/.env.example" ./.env.example
else
	say "从 ${RAW} 下载 docker-compose.yml 与 .env.example"
	fetch "${RAW}/deploy/docker-compose.yml" ./docker-compose.yml ||
		die "下载 docker-compose.yml 失败（版本 ${VERSION} 是否存在？）"
	fetch "${RAW}/deploy/.env.example" ./.env.example ||
		die "下载 .env.example 失败（版本 ${VERSION} 是否存在？）"
fi

# ---------- 3. 收集参数 ----------
# 访问地址默认取本机 IP，不阻塞安装；域名、证书之后在后台「域名证书」里配置。
# 管理员邮箱保留交互输入（有默认值，回车即用），也可用环境变量 BLUE_MAIL_ADMIN_EMAIL 覆盖。
ask() { # VARNAME "提示" "默认值"
	local __name="$1" __prompt="$2" __def="${3:-}" __ans=""
	if [ -n "${!__name:-}" ]; then return 0; fi
	if [ -r /dev/tty ]; then
		if [ -n "$__def" ]; then
			printf '%s [%s]: ' "$__prompt" "$__def"
		else
			printf '%s: ' "$__prompt"
		fi
		read -r __ans < /dev/tty || true
	fi
	[ -z "$__ans" ] && __ans="$__def"
	printf -v "$__name" '%s' "$__ans"
}

# 升级/重装已有目录时保留旧 .env 里的宿主端口与时区；只有显式环境变量才覆盖。
EXISTING_ENV=""
if [ -f "${DIR}/.env" ]; then
	EXISTING_ENV="${DIR}/.env"
	get_existing_env() { sed -n "s/^$1=//p" "$EXISTING_ENV" | head -n1; }
	[ -n "${BLUE_MAIL_HTTP_PORT:-}" ] || {
		_OLD_HTTP_PORT="$(get_existing_env BLUE_MAIL_HTTP_PORT)"
		[ -z "$_OLD_HTTP_PORT" ] || HTTP_PORT="$_OLD_HTTP_PORT"
	}
	[ -n "${BLUE_MAIL_HTTPS_PORT:-}" ] || {
		_OLD_HTTPS_PORT="$(get_existing_env BLUE_MAIL_HTTPS_PORT)"
		[ -z "$_OLD_HTTPS_PORT" ] || HTTPS_PORT="$_OLD_HTTPS_PORT"
	}
	_OLD_TIMEZONE="$(get_existing_env BLUE_MAIL_RULE_TIMEZONE)"
else
	_OLD_TIMEZONE=""
fi

LOCAL_IP="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{print $7; exit}' || true)"
if [ -z "$LOCAL_IP" ]; then
	LOCAL_IP="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
fi
if [ "$HTTP_PORT" = "80" ]; then
	DEFAULT_BASE_URL="http://${LOCAL_IP:-127.0.0.1}"
else
	DEFAULT_BASE_URL="http://${LOCAL_IP:-127.0.0.1}:${HTTP_PORT}"
fi

if [ -f .env ]; then
	# 已有配置：缺什么补什么，不覆盖用户已填内容
	get_env() { sed -n "s/^$1=//p" .env | head -n1; }
	HOSTNAME_V="${BLUE_MAIL_HOSTNAME:-$(get_env BLUE_MAIL_PUBLIC_HOSTNAME)}"
	BASE_URL_V="${BLUE_MAIL_PUBLIC_BASE_URL:-$(get_env BLUE_MAIL_PUBLIC_BASE_URL)}"
	ADMIN_EMAIL_V="${BLUE_MAIL_ADMIN_EMAIL:-$(get_env BLUE_MAIL_ADMIN_EMAIL)}"
	ADMIN_PW_V="${BLUE_MAIL_ADMIN_PASSWORD:-$(get_env BLUE_MAIL_ADMIN_PASSWORD)}"
	say "检测到已有 .env，保留现有配置，仅补全缺失项与更新镜像标签"
else
	HOSTNAME_V="${BLUE_MAIL_HOSTNAME:-}"
	BASE_URL_V="${BLUE_MAIL_PUBLIC_BASE_URL:-}"
	ADMIN_EMAIL_V="${BLUE_MAIL_ADMIN_EMAIL:-}"
	ADMIN_PW_V="${BLUE_MAIL_ADMIN_PASSWORD:-}"
fi

# 域名可选。填了 IP 或其它非域名的值时清空：Postfix 只接受域名，域名之后在后台配置。
if [ -n "$HOSTNAME_V" ] && printf '%s' "$HOSTNAME_V" | grep -Eq '^[0-9.]+$|:'; then
	say "提示：BLUE_MAIL_HOSTNAME=${HOSTNAME_V} 不是域名，本次忽略。外部收信需要域名，请在后台「域名证书」配置。"
	HOSTNAME_V=""
fi
[ -n "$BASE_URL_V" ] || BASE_URL_V="$DEFAULT_BASE_URL"
if [ -z "$ADMIN_EMAIL_V" ]; then
	ask ADMIN_EMAIL_V "初始管理员邮箱" "admin@blue-mail.local"
fi
[ -n "$ADMIN_EMAIL_V" ] || die "必须提供 BLUE_MAIL_ADMIN_EMAIL"
if [ -z "$ADMIN_PW_V" ]; then
	ADMIN_PW_V="Blue$(openssl rand -hex 6 2>/dev/null || tr -dc a-f0-9 </dev/urandom | head -c 12)mail9"
	PW_GENERATED=1
fi

# ---------- 4. 写 .env ----------
step "生成 .env"

[ -f .env ] || { cp .env.example .env; }

set_env() { # KEY VALUE（值按字面写入，不做替换）
	local k="$1" v="$2"
	case "$v" in
	*$'\n'* | *$'\r'*) die "环境变量 ${k} 的值不能包含换行" ;;
	esac
	if grep -q "^${k}=" .env; then
		K="$k" V="$v" awk 'BEGIN { k = ENVIRON["K"]; v = ENVIRON["V"] } index($0, k "=") == 1 { print k "=" v; next } { print }' .env > .env.tmp
		mv .env.tmp .env
	else
		printf '%s=%s\n' "$k" "$v" >> .env
	fi
}

is_empty() { [ -z "$(sed -n "s/^$1=//p" .env | head -n1)" ]; }

set_env BLUE_MAIL_IMAGE "$IMAGE"
set_env BLUE_MAIL_HTTP_PORT "$HTTP_PORT"
set_env BLUE_MAIL_HTTPS_PORT "$HTTPS_PORT"
set_env BLUE_MAIL_PUBLIC_HOSTNAME "$HOSTNAME_V"
set_env BLUE_MAIL_PUBLIC_BASE_URL "$BASE_URL_V"
set_env BLUE_MAIL_ADMIN_EMAIL "$ADMIN_EMAIL_V"
set_env BLUE_MAIL_ADMIN_PASSWORD "$ADMIN_PW_V"
set_env BLUE_MAIL_RULE_TIMEZONE "${BLUE_MAIL_RULE_TIMEZONE:-${_OLD_TIMEZONE:-Asia/Shanghai}}"
case "$BASE_URL_V" in
	http://*) set_env BLUE_MAIL_ALLOW_INSECURE_HTTP "true" ;;
esac

gen_secret() { openssl rand -hex 32 2>/dev/null || tr -dc a-f0-9 </dev/urandom | head -c 64; }
gen_base64_secret() {
	openssl rand -base64 32 2>/dev/null | tr -d '\n' ||
		head -c 32 /dev/urandom | base64 | tr -d '\n'
}
for k in BLUE_MAIL_NOTIFICATION_SECRET_KEY BLUE_MAIL_EXTERNAL_IMAP_SECRET_KEY \
	BLUE_MAIL_AUTH_POLICY_SECRET BLUE_MAIL_DELIVERY_WEBHOOK_SECRET BLUE_MAIL_STATUS_WEBHOOK_SECRET; do
	if is_empty "$k"; then set_env "$k" "$(gen_secret)"; fi
done
# 备份功能的主密钥必须能 base64 解出 32 字节（后端按 base64 严格解码），
# 不能和上面那些 hex 密钥混用生成方式。
if is_empty BLUE_MAIL_BACKUP_SECRET_KEY; then set_env BLUE_MAIL_BACKUP_SECRET_KEY "$(gen_base64_secret)"; fi
chmod 600 .env

# ---------- 5. 端口 ----------
# compose 里默认发布 80/443。宿主端口不是 80/443 时（例如 80 已被 nginx 占用）
# 写一份 override 用 !override 覆盖整个 ports 列表，避免 compose 的「追加」语义把
# 两个映射都留下来。
OVERRIDE=./docker-compose.override.yml
override_is_generated() {
	[ -f "$1" ] && head -n 5 "$1" | grep -q '由 install.sh 生成'
}
if [ "$HTTP_PORT" = "80" ] && [ "$HTTPS_PORT" = "443" ]; then
	if [ -f "$OVERRIDE" ]; then
		if override_is_generated "$OVERRIDE"; then
			mv "$OVERRIDE" "${OVERRIDE}.bak-$(date +%Y%m%d%H%M%S)"
			say "已把旧的 docker-compose.override.yml 改名为 .bak-*（端口回到默认 80/443）。"
		else
			# 用户自己写的 override 可能挂了备份目录、IPv6 网络等，不能当端口文件删掉。
			say "检测到自定义 docker-compose.override.yml（非本脚本生成），保留不动。"
		fi
	fi
else
	if [ -f "$OVERRIDE" ] && ! override_is_generated "$OVERRIDE"; then
		die "检测到自定义 docker-compose.override.yml，无法自动写入端口映射；请先手动合并端口设置或删除旧的 override。"
	fi
	cat >"$OVERRIDE" <<EOF
# 由 install.sh 生成：宿主端口 ${HTTP_PORT}/${HTTPS_PORT}（默认 80/443 被占用时）。
# 需要回到默认端口就删掉这个文件再 docker compose up -d。
services:
  blue-mail:
    ports: !override
      - "${HTTP_PORT}:80"
      - "${HTTPS_PORT}:443"
      - "25:25"
      - "465:465"
      - "587:587"
      - "993:993"
      - "995:995"
EOF
	say "生成 docker-compose.override.yml：HTTP ${HTTP_PORT} → 80，HTTPS ${HTTPS_PORT} → 443"
fi

$SUDO docker compose config >/dev/null || die "docker compose config 校验失败，检查 ${DIR}/.env"

# ---------- 6. 启动 ----------
step "拉取镜像 ${IMAGE}"
$SUDO docker compose pull

step "启动服务"
$SUDO docker compose up -d

step "等待就绪"
ok=""
for _ in $(seq 1 40); do
	if command -v curl >/dev/null 2>&1 && curl -fsS -m 3 -o /dev/null "http://127.0.0.1:${HTTP_PORT}/readyz" 2>/dev/null; then
		ok=1
		break
	fi
	sleep 3
done
if [ -z "$ok" ]; then
	say "服务未在 120 秒内就绪，查看日志："
	$SUDO docker compose logs --tail 40 blue-mail
	die "启动失败"
fi

# ---------- 7. 汇总 ----------
if [ "$ACTION" = "upgrade" ]; then
	printf '\n升级完成。\n\n'
	printf '  安装目录    %s\n' "$DIR"
	printf '  版本        %s → %s\n' "${OLD_IMAGE:-未知}" "$IMAGE"
	printf '  备份目录    %s\n' "$BACKUP_DIR"
	printf '  访问地址    %s\n' "$BASE_URL_V"
	printf '\n回滚：把 %s/.env 里的 BLUE_MAIL_IMAGE 改回 %s，再执行 docker compose up -d\n' "$DIR" "${OLD_IMAGE:-旧镜像}"
	exit 0
fi

cat <<EOF

安装完成。

  安装目录    ${DIR}
  镜像        ${IMAGE}
  访问地址    ${BASE_URL_V}
  管理员账号  ${ADMIN_EMAIL_V}
EOF
if [ "${PW_GENERATED:-0}" = "1" ]; then
	cat <<EOF
  管理员密码  ${ADMIN_PW_V}   （已写入 .env，只显示这一次）
EOF
else
	cat <<EOF
  管理员密码  （沿用 .env 中的 BLUE_MAIL_ADMIN_PASSWORD）
EOF
fi
if [ -z "$HOSTNAME_V" ]; then
	cat <<EOF

未配置域名：可以用上面的访问地址登录，外部收信不可用。
域名、证书（HTTP-01 或 DNS-01 自动签发、也可手动上传 PEM）与续期，在后台 ${BASE_URL_V}/admin 的「域名证书」里配置；
证书签好后网页与邮件（25/465/587/993/995 之外的 443）自动切到 https，无需重启容器。
EOF
else
	cat <<EOF

域名 ${HOSTNAME_V}：配置 MX / SPF / DKIM / DMARC 后才能收发外部邮件，检查项见后台「域名与 DNS 检查」。
证书在后台 ${BASE_URL_V}/admin 的「域名证书」里配置（推荐 HTTP-01，只需 A 记录与放行 80）。
EOF
fi
cat <<EOF

常用命令（都在 ${DIR} 下执行）：
  docker compose logs -f blue-mail      # 日志
  docker compose down                   # 停止
  docker compose pull && docker compose up -d   # 升级（先改 .env 里的 BLUE_MAIL_IMAGE）
EOF
