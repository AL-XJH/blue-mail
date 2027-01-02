#!/usr/bin/env bash
# LapisMail 一键安装脚本（单容器版）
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
# 只读检查现有标准安装：bash install.sh status
# 默认发布宿主 80 与 443，冲突时自动换端口。装完按汇总中的访问地址登录。
# 域名、证书（HTTP-01 或 DNS-01 自动签发）与续期在后台 /admin「域名证书」里配置；
# 签好证书后通过选定的 HTTPS 端口访问，邮件服务（Postfix/Dovecot/提交端口）共用同一份证书。
#
# 主要环境变量：
#   BLUE_MAIL_VERSION        镜像版本（默认用脚本内置版本），决定拉取 COMPOSE/ENV 与镜像 tag
#   BLUE_MAIL_DIR            安装目录（默认 /opt/blue-mail）
#   BLUE_MAIL_HOSTNAME       邮件域名（可选，也接受 BLUE_MAIL_PUBLIC_HOSTNAME，前者优先）
#   BLUE_MAIL_PUBLIC_BASE_URL 访问地址（默认 http://<本机IP>，端口非 80 时自动带上）
#   BLUE_MAIL_ADMIN_EMAIL    初始管理员邮箱（默认 admin@blue-mail.local）
#   BLUE_MAIL_ADMIN_PASSWORD 初始管理员密码（留空则随机生成并回显一次）
#   BLUE_MAIL_HTTP_PORT      宿主 HTTP 端口（默认 80，映射到容器 80）
#   BLUE_MAIL_HTTPS_PORT     宿主 HTTPS 端口（默认 443，映射到容器 443）
#   BLUE_MAIL_RAW_BASE       下载源前缀（调试用，默认 GitHub raw）
#   BLUE_MAIL_IMAGE          直接指定镜像（默认 ghcr.io/al-xjh/blue-mail:$BLUE_MAIL_VERSION）
set -euo pipefail
umask 077
# 相对路径只能相对于调用目录解析，不能让 cd 搜索并写入另一个同名目录。
unset CDPATH

REPO="AL-XJH/blue-mail"
VERSION="${BLUE_MAIL_VERSION:-v1.6.7}"
DIR="${BLUE_MAIL_DIR:-/opt/blue-mail}"
if [[ $DIR != /* ]]; then DIR="./$DIR"; fi
HTTP_PORT="${BLUE_MAIL_HTTP_PORT:-80}"
HTTPS_PORT="${BLUE_MAIL_HTTPS_PORT:-443}"
IMAGE="${BLUE_MAIL_IMAGE:-ghcr.io/al-xjh/blue-mail:${VERSION}}"
RAW="${BLUE_MAIL_RAW_BASE:-https://raw.githubusercontent.com/${REPO}/${VERSION}}"

# 只在支持样式的终端突出步骤和结果。分别判断两个输出流，重定向时保留纯文本。
installer_tty() { [[ -t $1 && -n ${TERM:-} && $TERM != dumb && -z ${NO_COLOR:-} ]]; }
bold='' success='' warning='' underline='' reset=''
if installer_tty 1; then
	bold=$'\033[1m' success=$'\033[1;32m' warning=$'\033[1;33m' underline=$'\033[4m' reset=$'\033[0m'
fi
say() { printf '%s\n' "$*"; }
die() {
	if installer_tty 2; then
		printf '\033[1;31m错误：\033[0m%s\n' "$*" >&2
	else
		printf '错误：%s\n' "$*" >&2
	fi
	exit 1
}
step_number=0
step() {
	if [[ -n $bold ]]; then
		printf '\n\033[1;36m[%d/6]\033[0m %s%s%s\n' "$((++step_number))" "$bold" "$*" "$reset"
	else
		printf '\n==> %s\n' "$*"
	fi
}

usage() {
	cat <<'HELP'
LapisMail 一键安装

用法：bash install.sh [install | upgrade [版本] | status]
  install             在安装目录生成或更新配置，拉取镜像并启动（默认）
  upgrade [版本]      升级已有安装，保留 .env，备份配置并重启
  status              只读检查已有标准安装的容器健康状态和宿主 HTTP 端口
                      仅检查一次，未就绪时退出 1。缺少 curl 时仅检查容器
  -h, --help          显示帮助并退出，不连接 Docker

常用环境变量
  BLUE_MAIL_DIR               安装目录（默认 /opt/blue-mail）
  BLUE_MAIL_VERSION           镜像版本，upgrade 的版本参数优先
  BLUE_MAIL_IMAGE             自定义完整镜像名，优先于版本选择
  BLUE_MAIL_HTTP_PORT         宿主 HTTP 端口（80 被占用时自动选 8080～8179）
  BLUE_MAIL_HTTPS_PORT        宿主 HTTPS 端口（443 被占用时自动选 8443～8542）
                              升级沿用已有端口。非默认端口冲突时停止并提示重新指定。
                              固定邮件端口 25/465/587/993/995 冲突时停止，不自动改号。
  BLUE_MAIL_PUBLIC_BASE_URL   访问地址（默认按本机 IP 和 HTTP 端口生成）
  BLUE_MAIL_HOSTNAME          邮件域名，可在安装后设置
  BLUE_MAIL_ADMIN_EMAIL       初始管理员邮箱
  BLUE_MAIL_ADMIN_PASSWORD    初始管理员密码，新安装留空时随机生成并显示一次
HELP
}

invalid_usage() {
	usage >&2
	exit 2
}

# 在访问 Docker、下载或写文件前检查所有参数，避免误把选项当成镜像版本。
ACTION="${1:-install}"
case "$ACTION" in
-h | --help | help)
	(( $# == 1 )) || invalid_usage
	usage
	exit 0
	;;
install | --install | upgrade | --upgrade | status | --status) ACTION="${ACTION#--}" ;;
*) invalid_usage ;;
esac
if (( $# == 2 )) && [[ $2 == -h || $2 == --help ]]; then
	usage
	exit 0
fi
if (( $# > 1 )); then
	[[ $ACTION == upgrade && $# == 2 && $2 != -* ]] || invalid_usage
	if [[ -n $2 ]]; then
		VERSION="$2"
		IMAGE="${BLUE_MAIL_IMAGE:-ghcr.io/al-xjh/blue-mail:${VERSION}}"
		RAW="${BLUE_MAIL_RAW_BASE:-https://raw.githubusercontent.com/${REPO}/${VERSION}}"
	fi
fi

fetch() { # url dest
	if command -v curl >/dev/null 2>&1; then
		# 与就绪检查一致，忽略用户配置中的额外 URL、输出和限额。
		curl -q -fsSL "$1" -o "$2"
	elif command -v wget >/dev/null 2>&1; then
		wget -qO "$2" "$1"
	else
		die "请先安装 curl 或 wget（用于下载文件）"
	fi
}

# CI 和容器可能有可读的 /dev/tty 节点，实际却没有控制终端。
has_terminal() { ( : < /dev/tty ) 2>/dev/null; }

# ---------- 1. 运行环境 ----------
if [[ $ACTION != status ]]; then step "检查 Docker"; fi

if ! command -v docker >/dev/null 2>&1; then
	if [[ $ACTION != status ]] && has_terminal; then
		printf '未检测到 Docker，是否用官方脚本安装（Debian/Ubuntu/CentOS 适用）？%s[Y/n]%s ' "$bold" "$reset"
		read -r ans < /dev/tty || die "无法读取确认，请先安装 Docker Engine 与 Docker Compose v2"
		case "${ans,,}" in
			""|y|yes) ;;
			*) die "请先安装 Docker Engine 与 Docker Compose v2" ;;
		esac
		# 下载成功后才执行，避免网络中断时运行不完整的脚本。
		docker_installer="$(mktemp)"
		trap 'rm -f -- "$docker_installer"' EXIT
		fetch https://get.docker.com "$docker_installer"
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
		[[ $ACTION != status ]] || die "Docker 守护进程不可用"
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

if [[ $ACTION == status ]]; then
	[[ -d $DIR ]] || die "未找到安装目录，请检查 BLUE_MAIL_DIR"
	cd -P -- "$DIR"
elif [ "$ACTION" = "upgrade" ]; then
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
# 恢复程序可能在 cd 之后、取得锁之前以原子重命名发布了新目录。
[[ . -ef "$DIR" ]] || die "安装目录已被替换，请重新核对 ${DIR} 后再试"

# 恢复集的运行配置保存了重映射的挂载、独立的队列卷和解析后的环境。
# 自动发现只会选到旧主机的模板，可能让重建的容器接入错误的数据目录。
if [ -f docker-compose.restore.json ]; then
	die "检测到 docker-compose.restore.json，请使用 docker compose -f docker-compose.restore.json 管理恢复实例。如已将挂载、队列卷和环境迁回标准配置，请先移走该恢复配置再执行安装或升级。"
fi

# Compose 自动发现时优先选择 compose.yaml / compose.yml，可能让 config、pull、up
# 操作另一个项目。也不能用新生成的端口文件挤掉自定义挂载或让端口配置被忽略。
# 新建 docker-compose.yml 也会反过来遮住已经使用的 docker-compose.yaml。
for config in compose.yaml compose.yml docker-compose.yaml; do
	[ ! -f "$config" ] || die "安装目录内的 $config 与 docker-compose.yml 存在项目选择冲突，请核对项目或改用独立的 BLUE_MAIL_DIR"
done
OVERRIDE=docker-compose.override.yml
existing_override=""
for config in "$OVERRIDE" docker-compose.override.yaml compose.override.yml compose.override.yaml; do
	[ -f "$config" ] || continue
	[ -z "$existing_override" ] || die "检测到多个覆盖文件 $existing_override 和 $config，请先合并配置"
	existing_override="$config"
done

# Compose 引号内允许换行。逐行匹配会把正文当作配置，甚至把正文中的镜像名
# 打印到升级摘要。先合并完整赋值，读取、检查和替换时使用相同的记录边界。
# shellcheck disable=SC2016 # $0 是 awk 的当前记录
env_records='
	NR == 1 { sub(/^\357\273\277/, "") }
	{
		part = $0
		if (sub(/^[[:space:]]*(export[[:space:]]+)?[^#[:space:]:=]+[[:space:]]*[:=][[:space:]]*/, "", part) &&
		    part ~ /^[\047"]/) {
			quote = substr(part, 1, 1)
			part = substr(part, 2)
			while (1) {
				# 只在查找结束引号的副本里跳过转义对，保留原文。
				gsub(/\\./, "", part)
				if (index(part, quote)) break
				if ((getline part) <= 0) {
					print "无法读取完整的 .env 引号值" > "/dev/stderr"
					exit 1
				}
				$0 = $0 "\n" part
			}
		}
	}
'
check_compose_file() {
	# Compose 也从项目 .env 读取 COMPOSE_FILE，即使已 unset 调用方变量。
	# 显式文件列表还会停用自动加载的端口覆盖文件，不能按标准项目直接升级。
	LC_ALL=C awk "$env_records"'
		/^[[:space:]]*(export[[:space:]]+)?COMPOSE_FILE[[:space:]]*[:=]/ { exit 1 }
	' "$1" || die "无法确认项目配置，请检查 .env 并移除自定义 COMPOSE_FILE 后再使用标准安装脚本"
}

reset_compose_env() {
	# 镜像和端口已按安装参数解析并写入 .env。Compose 优先读取导出的空变量，
	# 会把指定版本退回 latest，或让 HTTPS 跳转端口与实际映射不一致。
	unset BLUE_MAIL_IMAGE BLUE_MAIL_HTTP_PORT BLUE_MAIL_HTTPS_PORT
	# 只从安装目录读取项目和 .env，保留该项目自己的 override。调用者所在项目
	# 导出的 Compose 路径或项目名可能让 up 替换另一实例，甚至接入它的 Postfix 队列。
	# 需要固定项目名时由安装目录的 .env 设置 COMPOSE_PROJECT_NAME。
	unset COMPOSE_FILE COMPOSE_ENV_FILES COMPOSE_DISABLE_ENV_FILE COMPOSE_PROJECT_NAME COMPOSE_REMOVE_ORPHANS
}

select_container() {
	local prefix="启动后的 "
	if [[ $ACTION == status ]]; then prefix=""; fi
	container_id="$($SUDO docker compose ps --all --quiet blue-mail 2>/dev/null)" ||
		die "无法查询${prefix}blue-mail 容器，请检查 Docker 连接"
	[[ -n $container_id ]] || die "找不到${prefix}blue-mail 容器"
	[[ $container_id != *$'\n'* ]] || die "检测到多个 blue-mail 容器，请检查 docker compose ps"
}

# 安装和升级只探测本次选定的端口，不能被额外的映射或其他进程的响应误导。
# status 不信任尚未生效的 .env 或调用者的端口。双栈回退仅限同一端口。
published_http_bindings() {
	local bindings binding port ipv4="" ipv6=""
	if ! bindings="$($SUDO docker port "$container_id" 80/tcp 2>/dev/null)" || [[ -z $bindings ]]; then
		ready_detail="容器健康，但无法读取容器 80/tcp 的宿主映射，请检查 docker compose ps。"
		return 1
	fi
	ready_detail="容器健康，但无法确定唯一的本机 HTTP 端口，请用 docker compose port blue-mail 80 核对回环映射。"
	while IFS= read -r binding; do
		port="${binding##*:}"
		[[ $ACTION == status || $port == "$HTTP_PORT" ]] || continue
		case "${binding%:*}" in
		0.0.0.0 | 127.0.0.1)
			[[ -z $ipv4 || $ipv4 == "$port" ]] || return 1
			ipv4="$port" ;;
		'[::]' | '[::1]' | :: | ::1)
			[[ -z $ipv6 || $ipv6 == "$port" ]] || return 1
			ipv6="$port" ;;
		esac
	done <<< "$bindings"
	if [[ $ACTION == status ]]; then
		HTTP_PORT="${ipv4:-$ipv6}"
		[[ $HTTP_PORT =~ ^[1-9][0-9]{0,4}$ && $HTTP_PORT -le 65535 ]] || return 1
	elif [[ -z $ipv4 && -z $ipv6 ]]; then
		# 已发布的映射不会随健康检查重试而改变。
		ready_detail="容器健康，但宿主 HTTP 端口 $HTTP_PORT 没有可从回环地址访问的 80/tcp 映射。请检查 docker compose port blue-mail 80 和端口绑定地址。"
		return 2
	fi
	published_hosts=()
	if [[ $ipv4 == "$HTTP_PORT" ]]; then published_hosts+=(127.0.0.1); fi
	if [[ $ipv6 == "$HTTP_PORT" ]]; then published_hosts+=('[::1]'); fi
}

probe_host_http() {
	local url=$1 status
	if status="$(curl -q --noproxy '*' -s -m 3 -o /dev/null -w '%{http_code}' "$url" 2>/dev/null)"; then
		case "$status" in
		200) ready_detail="容器健康，本机 $url 返回 HTTP 200。"; return 0 ;;
		[1-5][0-9][0-9]) ready_detail="本机 $url 返回 HTTP $status。" ;;
		*) ready_detail="无法识别本机 $url 的响应。" ;;
		esac
	else
		case $? in
		28) ready_detail="本机 $url 响应超时。" ;;
		*) ready_detail="无法访问本机 $url。" ;;
		esac
	fi
	return 1
}

# 容器健康检查还覆盖邮件服务、Redis 与 DNS。仅凭 HTTP 可访问不能判定安装成功。
# 返回 1 表示可重试，2 表示运行中的端口映射与本次安装配置不符。
ready() {
	local host failures=""
	if ! health="$($SUDO docker inspect --format '{{if ne .State.Status "running"}}{{.State.Status}}{{else if .State.Health}}{{.State.Health.Status}}{{else}}no_healthcheck{{end}}' "$container_id" 2>/dev/null)"; then
		health=""
		ready_detail="无法读取容器状态，请检查 Docker 连接以及容器是否仍存在。"
		return 1
	fi
	case "$health" in
	healthy) ;;
	starting | unhealthy | created | restarting | paused | exited | dead | removing)
		ready_detail="容器状态为 $health。"
		return 1
		;;
	no_healthcheck)
		ready_detail="容器未配置健康检查，请检查镜像和 Compose 配置。"
		return 1
		;;
	*)
		ready_detail="无法识别容器状态，请检查 Docker 和 Compose 配置。"
		return 1
		;;
	esac
	# wget 安装路径不要求宿主机有 curl，容器内已检查 API 和反向代理。
	if ! command -v curl >/dev/null 2>&1; then
		ready_detail="容器健康。未安装 curl，已跳过宿主 HTTP 检查。"
		return 0
	fi
	published_http_bindings || return $?
	for host in "${published_hosts[@]}"; do
		if probe_host_http "http://$host:$HTTP_PORT/readyz"; then return 0; fi
		failures+="$ready_detail"
	done
	ready_detail="容器健康，但宿主 HTTP 检查失败。$failures"
	return 1
}

read_last_probe() {
	local last_probe
	probe_detail=""
	if [ "$health" = unhealthy ]; then
		# Docker may retain arbitrary output from older images or custom healthchecks.
		# Only print the fixed diagnostic format emitted by the bundled probe.
		# shellcheck disable=SC2016 # $last belongs to the Docker template.
		last_probe="$($SUDO docker inspect --format '{{ $last := "" }}{{ with .State.Health }}{{ range .Log }}{{ $last = .Output }}{{ end }}{{ end }}{{ $last }}' "$container_id" 2>/dev/null)" || last_probe=""
		if [[ $last_probe =~ ^(LapisMail\ healthcheck|blue-mail-healthcheck):\ (api|nginx|postfix|dovecot|rspamd|redis|dns)\ (http_[1-5][0-9][0-9]|timeout|connection_failed|unexpected_reply|failed)$ ]]; then
			probe_detail="${BASH_REMATCH[2]} ${BASH_REMATCH[3]}"
		fi
	fi
}

if [[ $ACTION == status ]]; then
	[[ -f .env && -f docker-compose.yml ]] || die "未找到标准安装的 .env 和 docker-compose.yml，请检查 BLUE_MAIL_DIR"
	check_compose_file .env
	reset_compose_env
	select_container
	if ready; then
		say "${success}LapisMail 服务已就绪。${reset}$ready_detail"
		exit 0
	fi
	read_last_probe
	say "LapisMail 服务未就绪。$ready_detail" >&2
	if [[ -n $probe_detail ]]; then say "最近一次容器健康检查：$probe_detail" >&2; fi
	exit 1
fi

command -v cmp >/dev/null 2>&1 || die "请安装 cmp（用于核对安装期间的配置变化）"
# 直接重跑默认安装命令也会替换已有配置，和显式升级一样先留一份持久备份。
BACKUP_DIR=""
saved_env=""
if [ -f .env ] || [ -f .env.example ] || [ -f docker-compose.yml ] || [ -n "$existing_override" ]; then
	BACKUP_DIR="$(mktemp -d "${HOME:-/root}/blue-mail-backup-$(date +%Y%m%d-%H%M%S).XXXXXX")"
	for config in .env .env.example docker-compose.yml "$existing_override"; do
		[ -f "$config" ] || continue
		cp -aL "$config" "$BACKUP_DIR/" || die "备份 $config 失败，停止安装或升级"
		if [ "$config" = .env ]; then saved_env="$BACKUP_DIR/.env"; fi
	done
	say "已备份现有配置到 ${BACKUP_DIR}"
fi

# 升级前检查与取得目录锁之间，原文件仍可能被移走。所有旧值都从同一份
# 备份读取，发布前再和现场比对，避免读到不同版本或临时退回全新安装。
if [ "$ACTION" = upgrade ] && [ -z "$saved_env" ]; then
	die "未找到 $DIR/.env，无法升级"
fi

# 已进入安装目录，相对路径不能再拼一次 DIR。先核对端口，再覆盖配置文件。
# Compose 以最后一次赋值为准。用户可能保留模板中的空项，在末尾追加真实密钥。
# 仅读取原文字面值，不执行 .env，也不重复转义已有密码。
get_env() {
	LC_ALL=C awk -v key="$1" "$env_records"'
		BEGIN { prefix = "^[[:space:]]*(export[[:space:]]+)?" key "[[:space:]]*[:=][[:space:]]*" }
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
	' "${2:-$saved_env}"
}
_OLD_TIMEZONE=""
_OLD_BASE_URL=""
if [ -n "$saved_env" ]; then
	if [ "$ACTION" = upgrade ]; then OLD_IMAGE="$(get_env BLUE_MAIL_IMAGE)"; fi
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

# Compose、Docker 和本机监听共用地址格式。* 表示地址族未知，4:* 和 6:* 分别匹配本族。
tcp_addresses='
	function endpoint_key(endpoint) {
		sub(/:[^:]*$/, "", endpoint)
		return address_key(endpoint)
	}
	# Compose 保留 IPv6 原文。转成定长十六进制，统一压缩写法和 IPv4 映射地址。
	function address_key(ip,    tail, octets, words, n, i, j, key) {
		if (ip == "" || ip == "*") return "*"
		gsub(/[][]/, "", ip)
		sub(/%.*/, "", ip)
		if (ip ~ /[.]/) {
			tail = ip
			sub(/^.*:/, "", tail)
			split(tail, octets, /[.]/)
			ip = substr(ip, 1, length(ip) - length(tail)) \
				sprintf("%02x%02x:%02x%02x", octets[1], octets[2], octets[3], octets[4])
		}
		sub(/^:/, "0:", ip)
		sub(/:$/, ":0", ip)
		n = split(tolower(ip), words, ":")
		for (i = 1; i <= n; i++) {
			if (words[i] == "") {
				for (j = n; j <= 8; j++) key = key "0000"
			} else key = key substr("0000" words[i], length(words[i]) + 1)
		}
		return binding_key(key)
	}
	function binding_key(key,    family) {
		sub(/^00000000000000000000ffff/, "", key)
		family = (length(key) == 8 ? 4 : 6)
		return family ":" (key ~ /^0+$/ ? "*" : key)
	}
'

listening_ports() {
	local sockets port addr order tables=(/proc/net/tcp)
	if sockets="$(ss -H -ltn 2>/dev/null)"; then
		LC_ALL=C awk "$tcp_addresses"'
			$1 == "LISTEN" {
				addr = endpoint_key($4); sub(/^.*:/, "", $4)
				print "listener", $4, addr
			}
		' <<< "$sockets"
	else
		if [[ -r /proc/net/tcp6 ]]; then tables+=(/proc/net/tcp6); fi
		# 内核按本机字节序输出每个 32 位字。无法判断时保守地按端口匹配。
		order="$(printf '\001\000' | od -An -tu2 2>/dev/null)" || order=0
		LC_ALL=C awk -v order="$order" "$tcp_addresses"'
			$4 == "0A" {
				split(tolower($2), local_addr, ":")
				hex = local_addr[1]
				if (order + 0 == 1) {
					hex = ""
					for (i = 1; i <= length(local_addr[1]); i += 8)
						for (j = 6; j >= 0; j -= 2) hex = hex substr(local_addr[1], i+j, 2)
				}
				print local_addr[2], (order + 0 ? binding_key(hex) : "*")
			}
		' "${tables[@]}" | while read -r port addr; do printf 'listener %d %s\n' "0x$port" "$addr"; done
	fi
}

# Docker 关闭 userland-proxy 时，已发布的端口可能没有本机监听进程。
# 只豁免本项目正在运行的服务，不能仅凭旧 .env 就认定端口属于自己。
busy_ports() {
	local current='' published listeners
	if [[ -f docker-compose.yml && -f .env ]]; then
		check_compose_file .env
		current="$(reset_compose_env; $SUDO docker compose ps --quiet blue-mail 2>/dev/null)" || return 1
		[[ $current != *$'\n'* ]] || return 1
	fi
	published="$($SUDO docker ps --no-trunc --format '{{.ID}} {{.Ports}}')" || return 1
	listeners="$(listening_ports)" || return 1
	# 只取 -> 左侧的宿主端口，兼容双栈、连续区间和单独暴露的容器端口。
	LC_ALL=C awk -v current="$current" "$tcp_addresses"'
		# Docker 记录在前。只扣除本项目对应的监听，保留同端口其他地址的占用。
		$1 == "listener" {
			if (!(($2, $3) in own) && !($3 == "*" && wildcard[$2])) print $2, $3
			next
		}
		{
			for (i = 2; i <= NF; i++) {
				if ($i !~ /->[0-9-]+\/tcp,?$/) continue
				sub(/->.*/, "", $i)
				addr = endpoint_key($i); sub(/^.*:/, "", $i)
				n = split($i, ports, "-")
				last = ports[n] + 0
				for (p = ports[1] + 0; p <= last && p <= 65535; p++) {
					if ($1 == current) {
						own[p, addr] = 1
						if (addr ~ /[*]$/) wildcard[p] = 1
					} else print p, addr
				}
			}
		}
	' <<< "$published
$listeners"
}
check_ports() {
	local ports
	ports="$(busy_ports)" || die "无法确认宿主端口，请检查 Docker 项目、ss 或 /proc/net 后重试"
	busy=$'\n'"$ports"$'\n'
}
port_busy() {
	# 每行是“端口 地址键”。主网页端口在加载模板之前选择，仍检查所有地址。
	local prefix=$'\n'"$1 " addr=${2:-*} family
	[[ $busy == *"$prefix"* ]] || return 1
	[[ $addr == '*' || $busy == *"$prefix*"* ]] && return 0
	family=${addr%%:*}:
	if [[ $addr == "$family*" ]]; then
		[[ $busy == *"$prefix$family"* ]]
	else
		[[ $busy == *"$prefix$family*"* || $busy == *"$prefix$addr"$'\n'* ]]
	fi
}
choose_port() {
	local protocol=$1 requested=$2 standard=$3 start=$4 reserved=$5 candidate
	port_busy "$requested" || return 0
	[[ $requested == "$standard" ]] || die "$protocol 端口 $requested 已被占用，请指定其他 BLUE_MAIL_${protocol}_PORT 后重试"
	for ((candidate=start; candidate<start+100; candidate++)); do
		if [[ $candidate != "$reserved" ]] && ! port_busy "$candidate"; then
			printf -v "${protocol}_PORT" '%s' "$candidate"
			say "${warning}$protocol 端口 $requested 已被占用，自动改用 $candidate。请确认防火墙已放行该端口。${reset}"
			return
		fi
	done
	die "$protocol 端口 $requested 已被占用，$start～$((start+99)) 无可用端口，请指定 BLUE_MAIL_${protocol}_PORT"
}
say "检查宿主 TCP 端口（HTTP $HTTP_PORT，HTTPS $HTTPS_PORT）"
check_ports
choose_port HTTP "$HTTP_PORT" 80 8080 "$HTTPS_PORT"
choose_port HTTPS "$HTTPS_PORT" 443 8443 "$HTTP_PORT"
say "本次端口映射：HTTP $HTTP_PORT → 80，HTTPS $HTTPS_PORT → 443"
if [[ $HTTP_PORT != 80 ]]; then
	say "HTTP-01 需要公网 80 端口。请选 DNS-01，或将公网 80 的挑战路径转发到本机 $HTTP_PORT。"
fi

# 两个模板都取齐再替换，下载中断时保留正在使用的文件。
STAGE_PATH="$(mktemp -d ./.blue-mail-install.XXXXXX)"
# 目录锁无法阻止外部换名。所有临时文件和回滚副本都通过原目录描述符访问，
# 清理前另行确认原路径，不能删除后来占用这个名字的目录。
exec 8<"$STAGE_PATH"
STAGE=/proc/self/fd/8
stage_unchanged() {
	[[ ! -L $STAGE_PATH && $STAGE_PATH -ef $STAGE ]]
}
cleanup_stage() {
	if stage_unchanged; then
		rm -rf -- "$STAGE_PATH"
	else
		say "安装临时目录已被替换，未清理 $STAGE_PATH，请核对移走的配置副本" >&2
	fi
}
trap cleanup_stage EXIT
stage_unchanged || die "无法确认安装临时目录"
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
			printf '%s%s%s [%s]: ' "$bold" "$__prompt" "$reset" "$__def"
		else
			printf '%s%s%s: ' "$bold" "$__prompt" "$reset"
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

if [ -n "$saved_env" ]; then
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
	say "检测到已有 .env，沿用原设置，更新镜像、选定的端口及显式指定的参数。"
else
	HOSTNAME_V="${BLUE_MAIL_HOSTNAME:-${BLUE_MAIL_PUBLIC_HOSTNAME:-}}"
	BASE_URL_V="${BLUE_MAIL_PUBLIC_BASE_URL:-}"
	ADMIN_EMAIL_V="${BLUE_MAIL_ADMIN_EMAIL:-}"
	ADMIN_PW_V="${BLUE_MAIL_ADMIN_PASSWORD:-}"
fi

# 域名可选。填了 IP 或其它非域名的值时清空：Postfix 只接受域名，域名之后在后台配置。
if [ -n "$HOSTNAME_V" ] && printf '%s' "$HOSTNAME_V" | grep -Eq '^[0-9.]+$|:'; then
	say "${warning}提示：${reset}BLUE_MAIL_HOSTNAME=${HOSTNAME_V} 不是域名，本次忽略。外部收信需要域名，请在后台「域名证书」配置。"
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
if [ -n "$saved_env" ]; then
	env_source="$saved_env"
fi
check_compose_file "$env_source"
# 与 Compose 一样忽略首行 UTF-8 BOM，统一 CRLF 并补齐末行换行。
LC_ALL=C awk 'NR == 1 { sub(/^\357\273\277/, "") } { sub(/\r$/, ""); print }' "$env_source" > "$ENV_FILE"

set_env() { # KEY VALUE（值按字面写入，不做替换）
	local k="$1" v="$2"
	case "$v" in
	*$'\n'* | *$'\r'*) die "环境变量 ${k} 的值不能包含换行" ;;
	esac
	K="$k" V="$v" LC_ALL=C awk "$env_records"'
		BEGIN { k = ENVIRON["K"]; v = ENVIRON["V"]; prefix = "^[[:space:]]*(export[[:space:]]+)?" k "[[:space:]]*[:=]" }
		$0 ~ prefix { print k "=" v; found = 1; next }
		{ print }
		END { if (!found) print k "=" v }
	' "$ENV_FILE" > "$ENV_FILE.tmp"
	mv "$ENV_FILE.tmp" "$ENV_FILE"
}

is_empty() {
	local value
	# 条件中的命令替换失败不会触发 errexit，不能把读取错误当成缺少密钥。
	value="$(get_env "$1" "$ENV_FILE")" || die "读取配置项 $1 失败，停止安装或升级"
	[ -z "$value" ]
}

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
elif [ "$PW_GENERATED" = 1 ] || [ -n "${BLUE_MAIL_ADMIN_PASSWORD:-}" ]; then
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
		if [ -z "$saved_env" ] || is_empty BLUE_MAIL_ALLOW_INSECURE_HTTP; then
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
# 标准模板直接按 .env 发布端口。另写固定映射会遮住后续 .env 修改，
# 还会让本来可用的 Compose 依赖 !override。只识别已知的双端口模板，
# 旧模板仍用 !override 替换整个列表，避免同时发布默认端口和备用端口。
template_maps_web_ports() {
	LC_ALL=C awk '
		{ sub(/\r$/, "") }
		/^[^ ]/ { services = ($0 == "services:") }
		/^(  )?[^ ]/ { mail = services && ($0 == "  blue-mail:") }
		mail && $0 == "    ports:" { start = NR }
		start && NR == start + 1 { http = ($0 == "      - \"${BLUE_MAIL_HTTP_PORT:-80}:80\"") }
		http && NR == start + 2 && $0 == "      - \"${BLUE_MAIL_HTTPS_PORT:-443}:443\"" { found = 1 }
		END { exit !found }
	' "$STAGE/docker-compose.yml"
}

configs=(.env .env.example docker-compose.yml)
retire_override=false
render_override() {
	local hint='恢复默认端口请运行 BLUE_MAIL_HTTP_PORT=80 BLUE_MAIL_HTTPS_PORT=443 bash install.sh upgrade，沿用原安装目录和目标版本。'
	if [[ ${3:-} == legacy ]]; then hint='需要回到默认端口就删掉这个文件再 docker compose up -d。'; fi
	cat <<EOF
# 由 install.sh 生成：宿主端口 $1/$2（默认 80/443 被占用时）。
# $hint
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
		if ! cmp -s "$STAGE/expected-override" "$OVERRIDE"; then
			# 旧版仅第二行恢复说明不同，仍须逐字核对全部挂载和映射。
			render_override "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" legacy > "$STAGE/expected-override"
			cmp -s "$STAGE/expected-override" "$OVERRIDE" ||
				die "检测到生成后被修改的 $OVERRIDE，请先手动合并端口设置并移除生成标记"
		fi
		generated_override=true
	fi
fi
custom_override=false
if [[ -n $existing_override && $generated_override == false ]]; then
	# 不改写自定义文件，也不能生成另一个优先级更高的覆盖文件。
	# 允许仅增加挂载或环境变量的配置，稍后用 Compose 合并结果核对实际端口。
	custom_override=true
	say "保留自定义 $existing_override，将校验合并后的网页端口。"
elif { [ "$HTTP_PORT" = 80 ] && [ "$HTTPS_PORT" = 443 ]; } || template_maps_web_ports; then
	if [ "$generated_override" = true ]; then
		configs+=("$OVERRIDE")
		retire_override=true
	fi
else
	configs+=("$OVERRIDE")
	render_override "$HTTP_PORT" "$HTTPS_PORT" > "$STAGE/$OVERRIDE"
	say "生成 docker-compose.override.yml：HTTP ${HTTP_PORT} → 80，HTTPS ${HTTPS_PORT} → 443"
fi

# Compose 必须在实际项目目录校验相对路径、env_file 和用户自定义的 override。
# 只发布已生成的完整文件，校验或拉取失败时恢复原文件（包括符号链接）。
mkdir "$STAGE/original" "$STAGE/expected"
for config in "${configs[@]}"; do
	[ ! -d "$config" ] || die "$config 不能是目录"
	if [ -e "$config" ] || [ -L "$config" ]; then
		cp -a "$config" "$STAGE/original/"
	fi
	if [ -f "$STAGE/$config" ]; then
		cp "$STAGE/$config" "$STAGE/expected/"
	fi
done
# 目录锁只约束协作的安装、恢复和备份进程。编辑器等外部写入者仍可能在
# config 或 pull 期间改写文件。仅允许回滚本次实际发布且内容未变的文件。
matches_published() {
	if [ -f "$STAGE/expected/$1" ]; then
		[ -f "$1" ] && [ ! -L "$1" ] && cmp -s "$STAGE/expected/$1" "$1"
	else
		[ ! -e "$1" ] && [ ! -L "$1" ]
	fi
}
matches_original() {
	if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/$1" ]; then
		[ -f "$1" ] && cmp -s "$BACKUP_DIR/$1" "$1"
	else
		[ ! -e "$1" ] && [ ! -L "$1" ]
	fi
}
matches_retired_override() {
	local retired="$STAGE/retired" original="$STAGE/original/$OVERRIDE" link
	if [ -L "$original" ]; then
		[ -L "$retired" ] || return 1
		# The suffix preserves a link target ending with a newline.
		link="$(readlink -n -- "$retired" && printf .)" || return 1
		[ "$link" = "$(readlink -n -- "$original" && printf .)" ] || return 1
		link="${link%.}"
		# A relative symlink moves back beside its referent on rollback.
		case "$link" in /*) retired="$link" ;; *) retired="./$link" ;; esac
	else
		[ ! -L "$retired" ] || return 1
	fi
	[ -f "$retired" ] && cmp -s -- "$BACKUP_DIR/$OVERRIDE" "$retired"
}
publish_new_file() {
	# mv -n 跳过同名目标时也可能返回成功，必须确认源文件已移走。
	mv -nT -- "$1" "$2" && [ ! -e "$1" ] && [ ! -L "$1" ] ||
		die "无法发布 $2，文件可能已被其他进程创建，已停止部署"
}
check_project_files() {
	local config phase="${1:-published}"
	stage_unchanged || die "安装临时目录已被替换，已停止部署"
	[[ . -ef "$DIR" ]] || die "安装目录已被替换，请重新核对 ${DIR} 后再试"
	for config in .env .env.example docker-compose.yml compose.yaml compose.yml docker-compose.yaml \
		docker-compose.restore.json "$OVERRIDE" docker-compose.override.yaml compose.override.yml compose.override.yaml; do
		if [ "$phase" = original ] || { [ "$config" = "$existing_override" ] && [ "$generated_override" = false ]; }; then
			matches_original "$config" || die "$config 在安装期间发生变化，已停止部署"
		else
			matches_published "$config" || die "$config 在安装期间发生变化，已停止部署"
		fi
	done
}
rollback_config() {
	local config original failed=false
	for config in "${configs[@]}"; do
		[ ! -f "$STAGE/$config" ] || continue
		# 停用旧映射时没有待发布的 override，用实际移出的文件判断是否需要回滚。
		if [ "$config" = "$OVERRIDE" ] && [ "$retire_override" = true ] &&
			[ ! -e "$STAGE/retired" ] && [ ! -L "$STAGE/retired" ]; then continue; fi
		if ! matches_published "$config"; then
			say "$config 已被外部修改，保留现场，未自动覆盖" >&2
			failed=true
			continue
		fi
		original="$STAGE/original/$config"
		if [ "$config" = "$OVERRIDE" ] && [ "$retire_override" = true ]; then
			# original 可能已发布为 .bak-*。恢复实际移出的文件，保留后来创建的覆盖文件。
			mv -nT -- "$STAGE/retired" "$config" && [ ! -e "$STAGE/retired" ] &&
				[ ! -L "$STAGE/retired" ] || failed=true
		elif [ -e "$original" ] || [ -L "$original" ]; then
			mv -fT "$original" "$config" || failed=true
		else
			rm -f -- "$config" || failed=true
		fi
	done
	if [ "$failed" = true ]; then
		say "配置回滚未完成，请检查 ${DIR}/${STAGE_PATH} 中的 original 和 retired" >&2
	else
		say "启动前已停止，已回退本次配置变更。排除故障后可重试。" >&2
		cleanup_stage
	fi
}
# 下载模板和生成配置可能耗时较长，发布前再次核对原始项目。
check_project_files original
trap rollback_config EXIT
for config in "${configs[@]}"; do
	# 上一个文件发布期间，尚未替换的文件也可能被编辑。
	matches_original "$config" || die "$config 在安装期间发生变化，已停止部署"
	if [ "$config" = "$OVERRIDE" ] && [ "$retire_override" = true ]; then
		mv -T "$OVERRIDE" "$STAGE/retired"
		# Compare the file actually moved. An editor can still save between
		# matches_original and mv. The exit trap restores the moved version.
		matches_retired_override || die "$OVERRIDE 在安装期间发生变化，已停止部署"
	elif [ ! -e "$STAGE/original/$config" ] && [ ! -L "$STAGE/original/$config" ]; then
		publish_new_file "$STAGE/$config" "$config"
	else
		mv -fT "$STAGE/$config" "$config"
	fi
done

# 仅处理 Compose 规范化后的 blue-mail 配置，不输出其他环境变量。
# 自定义覆盖文件可能改变网页映射或容器内供 HTTP-01 检测和 HTTPS 跳转使用的端口。
compose_ports() {
	LC_ALL=C awk -v custom="$custom_override" -v http="$HTTP_PORT" -v https="$HTTPS_PORT" "$tcp_addresses"'
		function matches_scalar(value, expected) {
			return value "" == expected "" || value == "\"" expected "\"" || value == "\047" expected "\047"
		}
		# 未指定宿主地址时占用两族。通配地址与同族任一地址重叠，不受映射顺序影响。
		function record_binding(family, addr) {
			if ((family, published, "*") in bindings || (family, published, addr) in bindings ||
			    (addr == "*" && (family, published) in occupied)) duplicate = published
			bindings[family, published, addr] = occupied[family, published] = 1
		}
		function check_binding(    addr) {
			# 省略端口、0 和可选范围由 Docker 分配，无固定的宿主端口可检查。
			if (protocol != "tcp" || published !~ /^[1-9][0-9]*$/) return
			if (published == http || published == https) {
				if (target == (published == http ? 80 : 443)) mapped[target] = 1
				else duplicate = published
			}
			addr = address_key(host)
			if (addr == "*") {
				record_binding(4, "*")
				record_binding(6, "*")
			} else record_binding(substr(addr, 1, 1), substr(addr, 3))
			if (published == http || published == https) return
			if (target ~ /^(25|465|587|993|995)$/) print "mail", published, addr
			else print "extra", published, addr
		}
		function finish() {
			check_binding()
			published = target = host = ""; protocol = "tcp"
		}
		/^[^ ]/ { finish(); services = ($0 == "services:"); width = mail = ports = env = 0; next }
		services && NF {
			indent = match($0, /[^ ]/) - 1
			if (!width) width = indent
			if (indent == width) { finish(); mail = ($1 == "blue-mail:"); ports = env = 0; next }
			if (mail && indent == 2 * width) {
				finish(); ports = ($1 == "ports:"); env = ($1 == "environment:"); next
			}
			if (env && indent == 3 * width && NF == 2) {
				if ($1 == "BLUE_MAIL_HTTP_PORT:") http_ok = matches_scalar($2, http)
				if ($1 == "BLUE_MAIL_HTTPS_PORT:") https_ok = matches_scalar($2, https)
			}
		}
		ports {
			if ($1 == "-") { finish(); sub(/^[ ]*-[ ]+/, "") }
			if ($1 == "host_ip:") { host = $2; gsub(/["\047]/, "", host) }
			if ($1 == "protocol:") protocol = $2
			if ($1 == "target:") target = $2
			if ($1 == "published:") { published = $2; gsub(/["\047]/, "", published) }
		}
		END {
			finish()
			if (custom == "true" && (!mapped[80] || !mapped[443] || !http_ok || !https_ok))
				print "mismatch"
			else if (duplicate) print "duplicate", duplicate
		}
	'
}
check_compose_ports() {
	local kind port addr conflicts=""
	while read -r kind port addr; do
		case "$kind" in
		duplicate)
			die "合并 $existing_override 后，TCP 端口 $port 被重复映射。请检查全地址与指定地址的绑定是否重叠，移除重复映射或使用 !override 明确列出所需端口后重试。"
			;;
		mismatch)
			die "合并 $existing_override 后网页端口不一致。请核对 TCP 映射 $HTTP_PORT:80、$HTTPS_PORT:443 和容器环境变量 BLUE_MAIL_HTTP_PORT、BLUE_MAIL_HTTPS_PORT，或手动管理自定义映射。"
			;;
		extra)
			if port_busy "$port" "$addr"; then die "$existing_override 额外发布的 TCP 端口 $port 已被占用，请调整映射或释放端口后重试"; fi
			;;
		mail)
			if port_busy "$port" "$addr" && [[ 、$conflicts、 != *"、$port、"* ]]; then
				conflicts+="${conflicts:+、}$port"
			fi
			;;
		esac
	done <<< "$configured_ports"
	if [[ -n $conflicts ]]; then
		die "邮件服务需要的 TCP 端口 $conflicts 已被占用，不能自动改号。请用 ss -ltn 和 docker ps 核对占用情况，释放冲突端口后重试。"
	fi
}

reset_compose_env
check_project_files
if ! configured_ports="$($SUDO docker compose config | compose_ports)"; then
	if [ -f "$STAGE/expected/$OVERRIDE" ]; then
		die "docker compose config 校验失败，请检查 ${DIR}/.env 和 Compose 是否支持端口覆盖 !override"
	fi
	die "docker compose config 校验失败，请检查 ${DIR} 下的 .env 和 Compose 配置"
fi
check_compose_ports

# ---------- 6. 启动 ----------
step "拉取镜像 ${IMAGE}"
check_project_files
$SUDO docker compose pull || { code=$?; say "镜像拉取失败，请检查网络、镜像名和版本。" >&2; exit "$code"; }
check_project_files
# 镜像下载期间端口可能被占用。此时仍可安全回退，不能只改已校验配置的一部分。
check_ports
check_compose_ports
for port in "$HTTP_PORT" "$HTTPS_PORT"; do
	if port_busy "$port"; then die "端口 $port 刚被占用，请重新执行安装或升级以再次选端口"; fi
done
if [ "$retire_override" = true ]; then
	# 同一秒多次切换端口也应保留每份备份，复用本次临时目录的唯一后缀。
	backup_override="${OVERRIDE}.bak-$(date +%Y%m%d%H%M%S).${STAGE_PATH##*.}"
	publish_new_file "$STAGE/original/$OVERRIDE" "$backup_override"
	say "已将旧端口映射备份到 $backup_override，当前使用 HTTP $HTTP_PORT、HTTPS $HTTPS_PORT。"
fi
step "启动服务"
# 发布 .bak-* 时也可能出现优先级更高的 Compose 文件。最后一次核对成功后
# 才解除回滚，up 可能已替换运行中的容器，此后不能单独回退磁盘配置。
check_project_files
rollback_guidance() {
	say "回退前请确认旧镜像兼容当前数据，此操作不会回退数据库。"
	say "从 ${BACKUP_DIR} 恢复原配置到 ${DIR}（包括 .env 和 Compose 文件）。"
	if [[ -z $existing_override && -f $OVERRIDE ]]; then
		say "备份中没有 $OVERRIDE，回退时请核对并移走本次新增的 $OVERRIDE。"
	fi
	say "确认原端口可用后，在安装目录执行 ${SUDO:+$SUDO }docker compose config --quiet && ${SUDO:+$SUDO }docker compose up -d"
}
after_start() {
	local code=$?
	if (( code != 0 )); then
		say "服务可能已部分启动。请在 ${DIR} 执行 ${SUDO:+$SUDO }docker compose ps --all blue-mail，核对端口与容器状态。" >&2
		if [[ -n $BACKUP_DIR ]]; then
			rollback_guidance >&2
		else
			say "已保留配置和数据。请先排除启动故障，妥善保管安装目录下的 .env。" >&2
			say "核对端口后在安装目录执行 ${SUDO:+$SUDO }docker compose up -d。" >&2
		fi
		say "恢复后用原安装目录运行 bash install.sh status 检查就绪状态。" >&2
	fi
	cleanup_stage
}
trap after_start EXIT
$SUDO docker compose up -d

step "等待就绪"
select_container
ok=""
for attempt in $(seq 1 40); do
	if ready; then
		ok=1
		break
	elif [[ $? == 2 ]]; then
		break
	fi
	if [[ -n $bold ]]; then
		printf '\r  就绪检查  %2d / 40' "$attempt"
	fi
	if (( attempt < 40 )); then sleep 3; fi
done
if [[ -n $bold && $attempt != 1 ]]; then printf '\r\033[K'; fi
if [ -z "$ok" ]; then
	read_last_probe
	# 故障提示走标准错误，独立于标准输出上的进度和汇总样式。
	if installer_tty 2; then
		printf '\n\033[1;33mLapisMail 服务未就绪。\033[0m\n  %s\n' "$ready_detail" >&2
		if [[ -n $probe_detail ]]; then
			printf '\n\033[1m最近一次容器健康检查\033[0m\n  %s\n' "$probe_detail" >&2
		fi
		printf '\n\033[1m查看容器状态和日志\033[0m\n  安装目录：%s\n' "$DIR" >&2
	else
		say "LapisMail 服务未就绪。$ready_detail" >&2
		if [[ -n $probe_detail ]]; then say "最近一次容器健康检查：$probe_detail" >&2; fi
		say "在安装目录 ${DIR} 下查看容器状态和日志：" >&2
	fi
	say "  ${SUDO:+$SUDO }docker compose ps --all blue-mail" >&2
	say "  ${SUDO:+$SUDO }docker compose logs --tail 40 blue-mail" >&2
	die "启动失败"
fi
say "$ready_detail"

# ---------- 7. 汇总 ----------
# 只查看标准输出的窗口尺寸。管道安装时标准输入仍是脚本，不能从中读取。
compact_summary=false
check_summary_width() {
	local size columns
	size="$(stty size 2>/dev/null)" || return 0
	columns="${size##* }"
	if [[ $columns =~ ^[1-9][0-9]?$ ]] && ((columns < 68)); then
		compact_summary=true
	fi
}
if [[ -n $bold ]]; then check_summary_width <&1; fi

# 窄屏将标签和值分行，地址、镜像和一次性密码保留完整文本，便于复制。
summary_field() {
	local label="$1" gap
	shift
	if $compact_summary; then
		printf '%s%s%s\n' "$bold" "$label" "$reset"
		printf '  %s\n' "$@"
	else
		case "$label" in
		镜像) gap='        ' ;;
		原镜像 | 新镜像) gap='      ' ;;
		管理员账号 | 管理员密码 | 证书与续期) gap='  ' ;;
		*) gap='    ' ;;
		esac
		printf '  %s%s%s%s%s\n' "$bold" "$label" "$reset" "$gap" "$1"
		shift
		if (( $# )); then printf '              %s\n' "$@"; fi
	fi
}

if [ "$ACTION" = "upgrade" ]; then
	say
	say "${success}LapisMail 升级完成。${reset}"
	say
	summary_field 安装目录 "$DIR"
	if [[ -n $bold ]]; then
		summary_field 原镜像 "${OLD_IMAGE:-未知}"
		summary_field 新镜像 "$IMAGE"
	else
		say "  版本        ${OLD_IMAGE:-未知} → ${IMAGE}"
	fi
	summary_field 备份目录 "$BACKUP_DIR"
	summary_field 网页端口 "HTTP $HTTP_PORT，HTTPS $HTTPS_PORT"
	summary_field 访问地址 "${underline}${BASE_URL_V}${reset}"
	say
	say "${warning}如需回滚${reset}"
	rollback_guidance
	exit 0
fi

say
say "${success}LapisMail 安装完成。${reset}"
say
summary_field 安装目录 "$DIR"
summary_field 镜像 "$IMAGE"
summary_field 网页端口 "HTTP $HTTP_PORT，HTTPS $HTTPS_PORT"
summary_field 访问地址 "${underline}${BASE_URL_V}${reset}"
summary_field 管理员账号 "$ADMIN_EMAIL_V"
if [ "$PW_GENERATED" = "1" ]; then
	if [[ -n $bold ]]; then
		summary_field 管理员密码 "$ADMIN_PW_V" "${warning}已写入 .env，只显示这一次${reset}"
	else
		say "  管理员密码  ${ADMIN_PW_V}   （已写入 .env，只显示这一次）"
	fi
else
	summary_field 管理员密码 '（沿用 .env 中的 BLUE_MAIL_ADMIN_PASSWORD）'
fi
if [[ -n $bold ]]; then
	say
	summary_field 管理后台 "${underline}${BASE_URL_V}/admin${reset}"
	if [ -z "$HOSTNAME_V" ]; then
		summary_field 邮件域名 "${warning}未配置${reset}，可以登录，暂时无法接收外部邮件。"
		ports="签发后网页（$HTTPS_PORT）和邮件服务（25/465/587/993/995）"
		if $compact_summary; then
			ports="签发后网页（$HTTPS_PORT）和邮件服务"$'\n  （25/465/587/993/995）'
		fi
		summary_field 证书与续期 '在「域名证书」中配置域名与证书。' \
			'支持 HTTP-01、DNS-01 自动签发或手动上传 PEM。' \
			"$ports" '自动启用 TLS，无需重启容器。'
	else
		summary_field 邮件域名 "$HOSTNAME_V"
		summary_field 外部收发 '先配置 MX / SPF / DKIM / DMARC。' '在「域名与 DNS 检查」中核对记录。'
		summary_field 证书与续期 '在「域名证书」中配置。' 'HTTP-01 需要公网 80 端口，否则请用 DNS-01。'
	fi
elif [ -z "$HOSTNAME_V" ]; then
	cat <<EOF

${warning}未配置域名：${reset}可以用上面的访问地址登录，外部收信不可用。
域名、证书（HTTP-01 或 DNS-01 自动签发、也可手动上传 PEM）与续期，在后台 ${underline}${BASE_URL_V}/admin${reset} 的「域名证书」里配置；
证书签好后网页通过 $HTTPS_PORT 提供 HTTPS，邮件服务自动启用 TLS，无需重启容器。
EOF
else
	cat <<EOF

域名 ${HOSTNAME_V}：配置 MX / SPF / DKIM / DMARC 后才能收发外部邮件，检查项见后台「域名与 DNS 检查」。
证书在后台 ${underline}${BASE_URL_V}/admin${reset} 的「域名证书」里配置（HTTP-01 需要公网 80 端口，否则请用 DNS-01）。
EOF
fi
say
if $compact_summary; then
	say "${bold}常用命令${reset}（在安装目录下执行）"
else
	say "${bold}常用命令${reset}（都在 ${DIR} 下执行）："
fi
command_hint() {
	if [[ -n $bold ]]; then
		printf '\n  %s# %s%s\n  %s\n' "$bold" "$1" "$reset" "$2"
	else
		printf '  %-35s   # %s\n' "$2" "$1"
	fi
}
command_hint '日志' 'docker compose logs -f blue-mail'
command_hint '停止' 'docker compose down'
command_hint '升级（先改 .env 里的 BLUE_MAIL_IMAGE）' 'docker compose pull && docker compose up -d'
