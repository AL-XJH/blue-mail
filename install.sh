#!/usr/bin/env bash
# BlueMail 一键安装脚本（单容器版）
#
# 干净主机上直接执行：
#   curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
#
# 非交互安装（所有参数走环境变量，适合脚本化/自动化）：
#   curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | \
#     env BLUE_MAIL_ADMIN_EMAIL=admin@example.com BLUE_MAIL_ADMIN_PASSWORD='替换为强密码' bash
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
#   BLUE_MAIL_HOSTNAME       邮件域名（可选，也接受 BLUE_MAIL_PUBLIC_HOSTNAME，前者优先）
#   BLUE_MAIL_PUBLIC_BASE_URL 访问地址（默认 http://<本机IP>，端口非 80 时自动带上）
#   BLUE_MAIL_ADMIN_EMAIL    初始管理员邮箱（默认 admin@blue-mail.local）
#   BLUE_MAIL_ADMIN_PASSWORD 初始管理员密码（留空则随机生成并回显一次）
#   BLUE_MAIL_HTTP_PORT      宿主 HTTP 端口（默认 80，映射到容器 80；被占用时改成别的）
#   BLUE_MAIL_HTTPS_PORT     宿主 HTTPS 端口（默认 443，映射到容器 443）
#   BLUE_MAIL_RAW_BASE       下载源前缀（调试用，默认 GitHub raw）
#   BLUE_MAIL_IMAGE          直接指定镜像（默认 ghcr.io/al-xjh/blue-mail:$BLUE_MAIL_VERSION）
set -euo pipefail
umask 077
# 相对路径只能相对于调用目录解析，不能让 cd 搜索并写入另一个同名目录。
unset CDPATH

REPO="AL-XJH/blue-mail"
VERSION="${BLUE_MAIL_VERSION:-v1.3.2}"
DIR="${BLUE_MAIL_DIR:-/opt/blue-mail}"
if [[ $DIR != /* ]]; then DIR="./$DIR"; fi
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

# CI 和容器可能有可读的 /dev/tty 节点，实际却没有控制终端。
has_terminal() { ( : < /dev/tty ) 2>/dev/null; }

# ---------- 1. 运行环境 ----------
step "检查 Docker"

if ! command -v docker >/dev/null 2>&1; then
	if has_terminal; then
		printf '未检测到 Docker，是否用官方脚本安装（Debian/Ubuntu/CentOS 适用）？[Y/n] '
		read -r ans < /dev/tty || die "无法读取确认，请先安装 Docker Engine 与 Docker Compose v2"
		case "${ans,,}" in
			""|y|yes) ;;
			*) die "请先安装 Docker Engine 与 Docker Compose v2" ;;
		esac
		# 下载成功后才执行，避免网络中断时运行不完整的脚本。
		docker_installer="$(mktemp)"
		trap 'rm -f -- "$docker_installer"' EXIT
		curl -q -fsSL https://get.docker.com -o "$docker_installer"
		sh "$docker_installer"
		rm -f -- "$docker_installer"
		trap - EXIT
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
	SCRIPT_DIR="$(cd -P -- "$(dirname -- "$SELF")" && pwd)"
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
	cd -P -- "$DIR"
else
	step "准备安装目录 ${DIR}"
	mkdir -p "$DIR"
	cd -P -- "$DIR"
fi

DIR="$PWD"
# 锁住实际目录，避免两个安装/升级进程交错写配置或在对方拉镜像时切换版本。
# 文件描述符随脚本退出释放，异常退出也不会留下需要手工删除的锁文件。
command -v flock >/dev/null 2>&1 || die "请安装 util-linux（需要 flock 锁定安装目录）"
exec 9<.
flock -n 9 || die "无法锁定安装目录 ${DIR}，请确认没有其他安装或升级进程正在运行"

# 已进入安装目录，相对路径不能再拼一次 DIR。先核对端口，再覆盖配置文件。
# Compose 以最后一次赋值为准。用户可能保留模板中的空项，在末尾追加真实密钥。
# 仅读取原文字面值，不执行 .env，也不重复转义已有密码。
get_env() {
	awk -v key="$1" '
		BEGIN { prefix = "^[[:space:]]*(export[[:space:]]+)?" key "[[:space:]]*=[[:space:]]*" }
		sub(prefix, "") { sub(/\r$/, ""); value = $0 }
		END {
			# 只解析数字端口及明确的空字符串，不展开变量、不去掉非空密钥的引号。
			if (key == "BLUE_MAIL_HTTP_PORT" || key == "BLUE_MAIL_HTTPS_PORT") {
				sub(/[[:space:]]+#.*$/, "", value)
				sub(/[[:space:]]+$/, "", value)
				if (value ~ /^("[0-9]+"|\047[0-9]+\047)$/)
					value = substr(value, 2, length(value) - 2)
			}
			if (value ~ /^(""|\047\047)[[:space:]]*(#.*)?$/) value = ""
			print value
		}
	' "${2:-.env}"
}
_OLD_TIMEZONE=""
_OLD_BASE_URL=""
if [ -f .env ]; then
	_OLD_HTTP_PORT="$(get_env BLUE_MAIL_HTTP_PORT)"
	_OLD_HTTPS_PORT="$(get_env BLUE_MAIL_HTTPS_PORT)"
	HTTP_PORT="${BLUE_MAIL_HTTP_PORT:-${_OLD_HTTP_PORT:-80}}"
	HTTPS_PORT="${BLUE_MAIL_HTTPS_PORT:-${_OLD_HTTPS_PORT:-443}}"
	_OLD_TIMEZONE="$(get_env BLUE_MAIL_RULE_TIMEZONE)"
	_OLD_BASE_URL="$(get_env BLUE_MAIL_PUBLIC_BASE_URL)"
fi
validate_port() {
	[[ $1 =~ ^[1-9][0-9]{0,4}$ && $1 -le 65535 ]] || die "$2 需要填写 1 到 65535 的端口号"
	case "$1" in
		25|465|587|993|995) die "$2 与邮件服务端口冲突" ;;
	esac
}
validate_port "$HTTP_PORT" BLUE_MAIL_HTTP_PORT
validate_port "$HTTPS_PORT" BLUE_MAIL_HTTPS_PORT
[ "$HTTP_PORT" != "$HTTPS_PORT" ] || die "HTTP 与 HTTPS 不能使用相同的宿主端口"

# Compose 自动发现时优先选择 compose.yaml / compose.yml，可能让 config、pull、up
# 操作另一个项目。也不能用新生成的端口文件挤掉自定义挂载或让端口配置被忽略。
for config in compose.yaml compose.yml; do
	[ ! -f "$config" ] || die "安装目录内的 $config 会优先于 docker-compose.yml，请核对项目或改用独立的 BLUE_MAIL_DIR"
done
OVERRIDE=docker-compose.override.yml
existing_override=""
for config in "$OVERRIDE" docker-compose.override.yaml compose.override.yml compose.override.yaml; do
	[ -f "$config" ] || continue
	[ -z "$existing_override" ] || die "检测到多个覆盖文件 $existing_override 和 $config，请先合并配置"
	existing_override="$config"
done
if [ -n "$existing_override" ] && [ "$existing_override" != "$OVERRIDE" ] &&
	{ [ "$HTTP_PORT" != 80 ] || [ "$HTTPS_PORT" != 443 ]; }; then
	die "检测到自定义 $existing_override，不能再生成 $OVERRIDE，请手动合并端口设置"
fi

# 直接重跑默认安装命令也会替换已有配置，和显式升级一样先留一份持久备份。
if [ -f .env ] || [ -f docker-compose.yml ] || [ -n "$existing_override" ]; then
	BACKUP_DIR="$(mktemp -d "${HOME:-/root}/blue-mail-backup-$(date +%Y%m%d-%H%M%S).XXXXXX")"
	for config in .env docker-compose.yml "$existing_override"; do
		[ -f "$config" ] || continue
		cp -aL "$config" "$BACKUP_DIR/" || die "备份 $config 失败，停止安装或升级"
	done
	if [ "$ACTION" = "upgrade" ]; then OLD_IMAGE="$(get_env BLUE_MAIL_IMAGE)"; fi
	say "已备份现有配置到 ${BACKUP_DIR}"
fi

# 两个模板都取齐再替换，下载中断时保留正在使用的文件。
STAGE="$(mktemp -d ./.blue-mail-install.XXXXXX)"
trap 'rm -rf -- "$STAGE"' EXIT
if [ -n "$SRC" ]; then
	cp "${SRC}/docker-compose.yml" "$STAGE/docker-compose.yml"
	cp "${SRC}/.env.example" "$STAGE/.env.example"
else
	say "从 ${RAW} 下载 docker-compose.yml 与 .env.example"
	fetch "${RAW}/deploy/docker-compose.yml" "$STAGE/docker-compose.yml" ||
		die "下载 docker-compose.yml 失败（版本 ${VERSION} 是否存在？）"
	fetch "${RAW}/deploy/.env.example" "$STAGE/.env.example" ||
		die "下载 .env.example 失败（版本 ${VERSION} 是否存在？）"
fi

[ -s "$STAGE/docker-compose.yml" ] && [ -s "$STAGE/.env.example" ] || die "安装模板为空"

# ---------- 3. 收集参数 ----------
# 访问地址默认取本机 IP，不阻塞安装；域名、证书之后在后台「域名证书」里配置。
# 管理员邮箱保留交互输入（有默认值，回车即用），也可用环境变量 BLUE_MAIL_ADMIN_EMAIL 覆盖。
ask() { # VARNAME "提示" "默认值"
	local __name="$1" __prompt="$2" __def="${3:-}" __ans=""
	if [ -n "${!__name:-}" ]; then return 0; fi
	if has_terminal; then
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

# 直连路由没有 via，按列号取值可能把 uid 当成 IP。
LOCAL_IP="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i=1; i<NF; i++) if ($i == "src") {print $(i+1); exit}}' || true)"
if [ -z "$LOCAL_IP" ]; then
	LOCAL_IP="$(hostname -I 2>/dev/null | awk '{
		for (i=1; i<=NF; i++) {
			if ($i ~ /^[0-9]+[.][0-9]+[.][0-9]+[.][0-9]+$/) {print $i; exit}
			if (!ipv6 && $i ~ /:/) ipv6=$i
		}
		if (ipv6) print "[" ipv6 "]"
	}' || true)"
fi
default_base_url() {
	local origin="http://${LOCAL_IP:-127.0.0.1}"
	if [ "$1" != "80" ]; then origin+=":$1"; fi
	printf '%s' "$origin"
}
# Compose 允许给地址加引号或尾注。只比较旧默认值，不解码、改写自定义地址。
is_default_base_url() {
	local value="$1" expected="$2" suffix
	case "$value" in
		\""$expected"\"* | \'"$expected"\'*)
			suffix="${value:${#expected}+2}"
			[[ $suffix =~ ^[[:space:]]*(#.*)?$ ]]
			;;
		"$expected"*)
			suffix="${value#"$expected"}"
			[[ -z $suffix || $suffix =~ ^[[:space:]]+(#.*)?$ ]]
			;;
		*) return 1 ;;
	esac
}
DEFAULT_BASE_URL="$(default_base_url "$HTTP_PORT")"

if [ -f .env ]; then
	# 已有配置：缺什么补什么，不覆盖用户已填内容
	HOSTNAME_V="${BLUE_MAIL_HOSTNAME:-${BLUE_MAIL_PUBLIC_HOSTNAME:-$(get_env BLUE_MAIL_PUBLIC_HOSTNAME)}}"
	BASE_URL_V="${BLUE_MAIL_PUBLIC_BASE_URL:-$_OLD_BASE_URL}"
	# 登录校验依赖浏览器 Origin。只迁移与旧默认值完全相同的地址，保留反代和显式设置。
	if [ -z "${BLUE_MAIL_PUBLIC_BASE_URL:-}" ] && [ "$HTTP_PORT" != "${_OLD_HTTP_PORT:-80}" ] &&
		is_default_base_url "$BASE_URL_V" "$(default_base_url "${_OLD_HTTP_PORT:-80}")"; then
		BASE_URL_V="$DEFAULT_BASE_URL"
	fi
	ADMIN_EMAIL_V="${BLUE_MAIL_ADMIN_EMAIL:-$(get_env BLUE_MAIL_ADMIN_EMAIL)}"
	ADMIN_PW_V="${BLUE_MAIL_ADMIN_PASSWORD:-$(get_env BLUE_MAIL_ADMIN_PASSWORD)}"
	say "检测到已有 .env，保留现有配置，仅补全缺失项与更新镜像标签"
else
	HOSTNAME_V="${BLUE_MAIL_HOSTNAME:-${BLUE_MAIL_PUBLIC_HOSTNAME:-}}"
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
# 直接读取固定字节数，避免 tr | head 提前关闭管道触发 pipefail (SIGPIPE)。
random_hex() {
	local value
	value="$(openssl rand -hex "$1" 2>/dev/null)" ||
		value="$(od -An -v -N "$1" -tx1 /dev/urandom | tr -d '[:space:]')" || return 1
	[[ ${#value} -eq $((2 * $1)) && $value =~ ^[a-f0-9]+$ ]] || return 1
	printf '%s' "$value"
}
# 只允许显示本次生成的密码，不能继承调用方环境里的同名标记。
PW_GENERATED=0
if [ -z "$ADMIN_PW_V" ]; then
	ADMIN_PW_V="Blue$(random_hex 16)mail9" || die "生成管理员密码失败"
	PW_GENERATED=1
fi

# ---------- 4. 写 .env ----------
step "生成 .env"

ENV_FILE="$STAGE/.env"
env_source="$STAGE/.env.example"
if [ -f .env ]; then
	env_source=.env
fi
# 统一 CRLF 并补齐末行换行，避免追加缺失项时把镜像名拼进已有密钥。
awk '{ sub(/\r$/, ""); print }' "$env_source" > "$ENV_FILE"

set_env() { # KEY VALUE（值按字面写入，不做替换）
	local k="$1" v="$2"
	case "$v" in
	*$'\n'* | *$'\r'*) die "环境变量 ${k} 的值不能包含换行" ;;
	esac
	K="$k" V="$v" awk '
		BEGIN { k = ENVIRON["K"]; v = ENVIRON["V"]; prefix = "^[[:space:]]*(export[[:space:]]+)?" k "[[:space:]]*=" }
		$0 ~ prefix { print k "=" v; found = 1; next }
		{ print }
		END { if (!found) print k "=" v }
	' "$ENV_FILE" > "$ENV_FILE.tmp"
	mv "$ENV_FILE.tmp" "$ENV_FILE"
}

is_empty() { [ -z "$(get_env "$1" "$ENV_FILE")" ]; }

set_env BLUE_MAIL_IMAGE "$IMAGE"
set_env BLUE_MAIL_HTTP_PORT "$HTTP_PORT"
set_env BLUE_MAIL_HTTPS_PORT "$HTTPS_PORT"
set_env BLUE_MAIL_PUBLIC_HOSTNAME "$HOSTNAME_V"
set_env BLUE_MAIL_PUBLIC_BASE_URL "$BASE_URL_V"
set_env BLUE_MAIL_ADMIN_EMAIL "$ADMIN_EMAIL_V"
# Compose 会展开未加引号的 $变量、截断空格后的 # 注释并解析引号。
# 仅编码调用方传入的原始密码。沿用 .env 时保留原编码，避免升级时重复转义。
if [ -n "${BLUE_MAIL_ADMIN_PASSWORD:-}" ] && [[ ! $ADMIN_PW_V =~ ^[[:alnum:]_.@!%+=:/~-]+$ ]]; then
	encoded="${ADMIN_PW_V//\\/\\\\}"
	encoded="${encoded//\"/\\\"}"
	encoded="${encoded//\$/\$\$}"
	set_env BLUE_MAIL_ADMIN_PASSWORD "\"$encoded\""
else
	set_env BLUE_MAIL_ADMIN_PASSWORD "$ADMIN_PW_V"
fi
set_env BLUE_MAIL_RULE_TIMEZONE "${BLUE_MAIL_RULE_TIMEZONE:-${_OLD_TIMEZONE:-Asia/Shanghai}}"
# 只在首次配置 HTTP 时补默认值。改端口或原地升级不能重新打开已关闭的兼容选项。
# 从 HTTP 迁移到 HTTPS 时撤销以前自动开启的 HTTP 回调和本机来源许可。
origin_scheme() {
	case "${1,,}" in
		http://* | \"http://* | \'http://*) printf http ;;
		https://* | \"https://* | \'https://*) printf https ;;
	esac
}
case "$(origin_scheme "$_OLD_BASE_URL"):$(origin_scheme "$BASE_URL_V")" in
	http:https) set_env BLUE_MAIL_ALLOW_INSECURE_HTTP "false" ;;
	*:http)
		if [ ! -f .env ] || is_empty BLUE_MAIL_ALLOW_INSECURE_HTTP; then
			set_env BLUE_MAIL_ALLOW_INSECURE_HTTP "true"
		fi
		;;
esac

gen_base64_secret() {
	openssl rand -base64 32 2>/dev/null | tr -d '\n' ||
		head -c 32 /dev/urandom | base64 | tr -d '\n'
}
for k in BLUE_MAIL_NOTIFICATION_SECRET_KEY BLUE_MAIL_EXTERNAL_IMAP_SECRET_KEY \
	BLUE_MAIL_AUTH_POLICY_SECRET BLUE_MAIL_DELIVERY_WEBHOOK_SECRET BLUE_MAIL_STATUS_WEBHOOK_SECRET; do
	if is_empty "$k"; then
		secret="$(random_hex 32)" || die "生成 ${k} 失败"
		set_env "$k" "$secret"
	fi
done
# 备份功能的主密钥必须能 base64 解出 32 字节（后端按 base64 严格解码），
# 不能和上面那些 hex 密钥混用生成方式。
if is_empty BLUE_MAIL_BACKUP_SECRET_KEY; then
	secret="$(gen_base64_secret)" || die "生成备份密钥失败"
	[[ $secret =~ ^[A-Za-z0-9+/]{43}=$ ]] || die "备份密钥格式错误"
	set_env BLUE_MAIL_BACKUP_SECRET_KEY "$secret"
fi
chmod 600 "$ENV_FILE"

# ---------- 5. 端口 ----------
# compose 里默认发布 80/443。宿主端口不是 80/443 时（例如 80 已被 nginx 占用）
# 写一份 override 用 !override 覆盖整个 ports 列表，避免 compose 的「追加」语义把
# 两个映射都留下来。
configs=(.env .env.example docker-compose.yml)
retire_override=false
render_override() {
	cat <<EOF
# 由 install.sh 生成：宿主端口 $1/$2（默认 80/443 被占用时）。
# 需要回到默认端口就删掉这个文件再 docker compose up -d。
services:
  blue-mail:
    ports: !override
      - "$1:80"
      - "$2:443"
      - "25:25"
      - "465:465"
      - "587:587"
      - "993:993"
      - "995:995"
EOF
}

# 文件头只能说明来源。用户可能在生成后追加了挂载等配置，不能静默覆盖或移走。
generated_override=false
if [ -f "$OVERRIDE" ]; then
	header="$(head -n 1 "$OVERRIDE")"
	if [[ $header =~ ^#\ 由\ install\.sh\ 生成：宿主端口\ ([0-9]+)/([0-9]+) ]]; then
		render_override "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" > "$STAGE/expected-override"
		cmp -s "$STAGE/expected-override" "$OVERRIDE" ||
			die "检测到生成后被修改的 $OVERRIDE，请先手动合并端口设置并移除生成标记"
		generated_override=true
	fi
fi
if [ "$HTTP_PORT" = "80" ] && [ "$HTTPS_PORT" = "443" ]; then
	if [ -f "$OVERRIDE" ]; then
		if [ "$generated_override" = true ]; then
			configs+=("$OVERRIDE")
			retire_override=true
		else
			# 用户自己写的 override 可能挂了备份目录、IPv6 网络等，不能当端口文件删掉。
			say "检测到自定义 docker-compose.override.yml（非本脚本生成），保留不动。"
		fi
	fi
else
	if [ -f "$OVERRIDE" ] && [ "$generated_override" = false ]; then
		die "检测到自定义 docker-compose.override.yml，无法自动写入端口映射；请先手动合并端口设置或删除旧的 override。"
	fi
	configs+=("$OVERRIDE")
	render_override "$HTTP_PORT" "$HTTPS_PORT" > "$STAGE/$OVERRIDE"
	say "生成 docker-compose.override.yml：HTTP ${HTTP_PORT} → 80，HTTPS ${HTTPS_PORT} → 443"
fi

# Compose 必须在实际项目目录校验相对路径、env_file 和用户自定义的 override。
# 只发布已生成的完整文件，校验或拉取失败时恢复原文件（包括符号链接）。
mkdir "$STAGE/original"
for config in "${configs[@]}"; do
	[ ! -d "$config" ] || die "$config 不能是目录"
	if [ -e "$config" ] || [ -L "$config" ]; then
		cp -a "$config" "$STAGE/original/"
	fi
done
rollback_config() {
	local config original failed=false
	for config in "${configs[@]}"; do
		original="$STAGE/original/$config"
		if [ -e "$original" ] || [ -L "$original" ]; then
			mv -f "$original" "$config" || failed=true
		else
			rm -f -- "$config" || failed=true
		fi
	done
	if [ "$failed" = true ]; then
		say "配置回滚未完成，请检查 ${DIR}/${STAGE}/original" >&2
	else
		rm -rf -- "$STAGE"
	fi
}
trap rollback_config EXIT
for config in "${configs[@]}"; do
	if [ "$config" = "$OVERRIDE" ] && [ "$retire_override" = true ]; then
		rm -- "$OVERRIDE"
	else
		mv -f "$STAGE/$config" "$config"
	fi
done

# 镜像和端口已按安装参数解析并写入 .env。Compose 优先读取导出的空变量，
# 会把指定版本退回 latest，或让 HTTPS 跳转端口与实际映射不一致。
unset BLUE_MAIL_IMAGE BLUE_MAIL_HTTP_PORT BLUE_MAIL_HTTPS_PORT
# 只从安装目录读取项目和 .env，保留该项目自己的 override。调用者所在项目
# 导出的 Compose 路径可能让 pull/up 操作另一个服务或使用错误版本。
unset COMPOSE_FILE COMPOSE_ENV_FILES COMPOSE_DISABLE_ENV_FILE
$SUDO docker compose config >/dev/null || die "docker compose config 校验失败，检查 ${DIR}/.env"

# ---------- 6. 启动 ----------
step "拉取镜像 ${IMAGE}"
$SUDO docker compose pull
if [ "$retire_override" = true ]; then
	mv "$STAGE/original/$OVERRIDE" "${OVERRIDE}.bak-$(date +%Y%m%d%H%M%S)"
	say "已把旧的 docker-compose.override.yml 改名为 .bak-*（端口回到默认 80/443）。"
fi
# up 可能已替换运行中的容器，此后不能单独回退磁盘配置。
trap 'rm -rf -- "$STAGE"' EXIT

step "启动服务"
$SUDO docker compose up -d

step "等待就绪"
# 容器健康检查还覆盖邮件服务、Redis 与 DNS。仅凭 HTTP 可访问不能判定安装成功。
container_id="$($SUDO docker compose ps --all --quiet blue-mail)"
[ -n "$container_id" ] || die "找不到启动后的 blue-mail 容器"
ready() {
	local health status
	health="$($SUDO docker inspect --format '{{.State.Health.Status}}' "$container_id" 2>/dev/null)" || return 1
	[ "$health" = healthy ] || return 1
	# wget 安装路径不要求宿主机有 curl，容器内已检查 API 和反向代理。
	command -v curl >/dev/null 2>&1 || return 0
	status="$(curl -q --noproxy '*' -s -m 3 -o /dev/null -w '%{http_code}' "http://127.0.0.1:${HTTP_PORT}/readyz")" || return 1
	[ "$status" = 200 ]
}
ok=""
for _ in $(seq 1 40); do
	if ready; then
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
if [ "$PW_GENERATED" = "1" ]; then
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
