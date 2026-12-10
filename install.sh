#!/usr/bin/env bash
# BlueMail 一键安装脚本（单容器版）
#
# 干净主机上直接执行：
#   curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
#
# 非交互安装（所有参数走环境变量，适合脚本化/自动化）：
#   BLUE_MAIL_HOSTNAME=mail.example.com \
#   BLUE_MAIL_ADMIN_EMAIL=admin@example.com \
#   curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
#
# 主要环境变量：
#   BLUE_MAIL_VERSION        镜像版本（默认 v1.0.1），决定拉取 COMPOSE/ENV 与镜像 tag
#   BLUE_MAIL_DIR            安装目录（默认 /opt/blue-mail）
#   BLUE_MAIL_HOSTNAME       邮件服务器主机名（如 mail.example.com，必填）
#   BLUE_MAIL_PUBLIC_BASE_URL Webmail 对外地址（默认 http://$BLUE_MAIL_HOSTNAME）
#   BLUE_MAIL_ADMIN_EMAIL    初始管理员邮箱（必填）
#   BLUE_MAIL_ADMIN_PASSWORD 初始管理员密码（留空则随机生成并回显一次）
#   BLUE_MAIL_HTTP_PORT      宿主 Web 端口（默认 80，非 80 时自动写 override）
#   BLUE_MAIL_HTTPS_PORT     宿主 HTTPS 端口（默认 443）
#   BLUE_MAIL_RAW_BASE       下载源前缀（调试用，默认 GitHub raw）
#   BLUE_MAIL_IMAGE          直接指定镜像（默认 ghcr.io/al-xjh/blue-mail:$BLUE_MAIL_VERSION）
set -euo pipefail
umask 077

REPO="AL-XJH/blue-mail"
VERSION="${BLUE_MAIL_VERSION:-v1.0.1}"
DIR="${BLUE_MAIL_DIR:-/opt/blue-mail}"
HTTP_PORT="${BLUE_MAIL_HTTP_PORT:-80}"
HTTPS_PORT="${BLUE_MAIL_HTTPS_PORT:-443}"
IMAGE="${BLUE_MAIL_IMAGE:-ghcr.io/al-xjh/blue-mail:${VERSION}}"
RAW="${BLUE_MAIL_RAW_BASE:-https://raw.githubusercontent.com/${REPO}/${VERSION}}"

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
COMPOSE_V="$($SUDO docker compose version --short 2>/dev/null | sed 's/^v//')"

# ---------- 2. 取文件（本地仓库 or 远程 tag） ----------
step "准备安装目录 ${DIR}"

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

mkdir -p "$DIR"
cd "$DIR"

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

if [ -z "$HOSTNAME_V" ]; then
	ask HOSTNAME_V "邮件服务器主机名（会用作 MX/主机名，如 mail.example.com）" ""
fi
[ -n "$HOSTNAME_V" ] || die "必须提供 BLUE_MAIL_HOSTNAME"
if printf '%s' "$HOSTNAME_V" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}$'; then
	die "主机名不能是 IP（Postfix 会拒绝启动）。请填域名，例如 mail.example.com；用 IP 访问时仍填域名，访问地址写 http://IP:端口 即可"
fi
if [ -z "$BASE_URL_V" ]; then
	ask BASE_URL_V "Webmail 对外访问地址（须与浏览器地址完全一致，否则登录 403）" "http://${HOSTNAME_V}"
fi
if [ -z "$ADMIN_EMAIL_V" ]; then
	ask ADMIN_EMAIL_V "初始管理员邮箱" "admin@${HOSTNAME_V#mail.}"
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
	if grep -q "^${k}=" .env; then
		awk -v k="$k" -v v="$v" '$0 ~ "^"k"=" { print k"="v; next } { print }' .env > .env.tmp
		mv .env.tmp .env
	else
		printf '%s=%s\n' "$k" "$v" >> .env
	fi
}

is_empty() { [ -z "$(sed -n "s/^$1=//p" .env | head -n1)" ]; }

set_env BLUE_MAIL_IMAGE "$IMAGE"
set_env BLUE_MAIL_PUBLIC_HOSTNAME "$HOSTNAME_V"
set_env BLUE_MAIL_PUBLIC_BASE_URL "$BASE_URL_V"
set_env BLUE_MAIL_ADMIN_EMAIL "$ADMIN_EMAIL_V"
set_env BLUE_MAIL_ADMIN_PASSWORD "$ADMIN_PW_V"
set_env BLUE_MAIL_RULE_TIMEZONE "${BLUE_MAIL_RULE_TIMEZONE:-Asia/Shanghai}"
case "$BASE_URL_V" in
	http://*) set_env BLUE_MAIL_ALLOW_INSECURE_HTTP "true" ;;
esac

gen_secret() { openssl rand -hex 32 2>/dev/null || tr -dc a-f0-9 </dev/urandom | head -c 64; }
for k in BLUE_MAIL_NOTIFICATION_SECRET_KEY BLUE_MAIL_BACKUP_SECRET_KEY BLUE_MAIL_EXTERNAL_IMAP_SECRET_KEY \
	BLUE_MAIL_AUTH_POLICY_SECRET BLUE_MAIL_DELIVERY_WEBHOOK_SECRET BLUE_MAIL_STATUS_WEBHOOK_SECRET; do
	if is_empty "$k"; then set_env "$k" "$(gen_secret)"; fi
done
chmod 600 .env

# ---------- 5. 端口 override ----------
if [ "$HTTP_PORT" != "80" ] || [ "$HTTPS_PORT" != "443" ]; then
	step "宿主端口非默认（${HTTP_PORT}/${HTTPS_PORT}），生成 docker-compose.override.yml"
	cat > docker-compose.override.yml <<EOF
# 由 install.sh 生成：把 80/443 换到 ${HTTP_PORT}/${HTTPS_PORT}，其余端口不变。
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
	case "$COMPOSE_V" in
		2.2[0-3].*|2.[01].*|1.*) say "提示：Compose ${COMPOSE_V} 不支持 !override，如报错请升级 compose 或手工改端口" ;;
	esac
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
IP="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{print $7; exit}' || true)"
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
cat <<EOF

DNS 还没指过来时，可以先用 http://${IP:-<服务器IP>}:${HTTP_PORT} 访问，
但必须先把 BLUE_MAIL_PUBLIC_BASE_URL 改成该地址，否则登录会被跨站防护拒绝（403）。

后续要配置 MX / SPF / DKIM / DMARC 才能收发外部邮件，
地址：${BASE_URL_V}/ 后台 → 域名与 DNS 检查。

常用命令（都在 ${DIR} 下执行）：
  docker compose logs -f blue-mail      # 日志
  docker compose down                   # 停止
  docker compose pull && docker compose up -d   # 升级（先改 .env 里的 BLUE_MAIL_IMAGE）
EOF
