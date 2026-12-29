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
# 只读检查现有标准安装：bash install.sh status [--json] [--require-http | --container-only]
# --json 输出一行，包含 ok、reason、container、http_port、http_status、probe。
# 未测到的值为 null。probe 仅包含已识别的 service 和 result。退出 0 表示就绪，1 表示失败。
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
VERSION="${BLUE_MAIL_VERSION:-v1.4.2-10lane}"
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

# 由调用方把实际输出终端接到 stdin，避免读取管道中的安装脚本。
terminal_columns=80
measure_terminal() {
	local size columns
	size="$(stty size 2>/dev/null)" || return 0
	columns="${size##* }"
	if [[ $columns =~ ^[1-9][0-9]?$ ]]; then terminal_columns="$columns"; fi
}

# 第一项按中英文显示宽度补齐。窄屏把说明移到下一行，小窗再按短语折行。
help_line() {
	local label="$1"
	shift
	if ((terminal_columns >= 76)); then
		printf '  %s%s%s' "$key" "$label" "$end"
	else
		if [[ $label != ' '* ]]; then printf '%s%s%s\n' "$key" "${label%%  *}" "$end"; fi
		if ((terminal_columns < 52)); then
			printf '  %s\n' "$@"
			return
		fi
		printf '  '
	fi
	printf '%s' "$@"
	printf '\n'
}

usage() {
	local heading='' key='' end=''
	if [[ -t 1 ]]; then measure_terminal <&1; fi
	if installer_tty 1; then heading=$'\033[1;36m' key=$'\033[1m' end=$'\033[0m'; fi
	if ((terminal_columns < 57)); then
		printf '%s用法：%sbash install.sh\n' "$heading" "$end"
		say '  [install |'
		say '   upgrade [版本] | status]'
	else
		printf '%s用法：%sbash install.sh [install | upgrade [版本] | status]\n' "$heading" "$end"
	fi
	if ((terminal_columns < 76)); then say; fi
	help_line 'install             ' '在安装目录生成或更新配置，' '拉取镜像并启动（默认）'
	help_line 'upgrade [版本]      ' '升级已有安装，保留 .env，' '备份配置并重启'
	help_line 'status              ' '只读检查已有标准安装的' '容器健康状态和宿主 HTTP 端口'
	help_line '                    ' '仅检查一次，未就绪时退出 1。' '缺少 curl 时仅检查容器'
	help_line 'status --json       ' '输出一行 JSON，包含' '就绪结果、原因和探测数据'
	help_line '--require-http      ' 'status 必须通过 HTTP 检查，' '缺少 curl 时退出 1'
	help_line '--container-only    ' 'status 仅检查容器，' '与 --require-http 互斥'
	help_line '-h, --help          ' '显示帮助并退出，不连接 Docker'
	printf '\n%s常用环境变量%s\n' "$heading" "$end"
	help_line 'BLUE_MAIL_DIR               ' '安装目录' '（默认 /opt/blue-mail）'
	help_line 'BLUE_MAIL_VERSION           ' '镜像版本，' 'upgrade 的版本参数优先'
	help_line 'BLUE_MAIL_IMAGE             ' '自定义完整镜像名，' '优先于版本选择'
	help_line 'BLUE_MAIL_HTTP_PORT         ' '宿主 HTTP 端口（默认 80）'
	help_line 'BLUE_MAIL_HTTPS_PORT        ' '宿主 HTTPS 端口（默认 443）'
	help_line 'BLUE_MAIL_PUBLIC_BASE_URL   ' '访问地址（默认按' '本机 IP 和 HTTP 端口生成）'
	help_line 'BLUE_MAIL_HOSTNAME          ' '邮件域名，可在安装后设置'
	help_line 'BLUE_MAIL_ADMIN_EMAIL       ' '初始管理员邮箱'
	help_line 'BLUE_MAIL_ADMIN_PASSWORD    ' '初始管理员密码，新安装' '留空时随机生成并显示一次'
}

invalid_usage() {
	usage >&2
	exit 2
}

# 只输出固定的状态码、已验证的数字和容器探针白名单。未检查的字段保留 null，
# 不序列化项目路径、调用方环境、Docker 原始输出或 HTTP 正文。
write_status_json() {
	local ok=false container=null probe=null
	if [[ $1 == 0 ]]; then ok=true; fi
	if [[ -n $health ]]; then printf -v container '"%s"' "$health"; fi
	if [[ -n $probe_detail ]]; then
		printf -v probe '{"service":"%s","result":"%s"}' "${probe_detail% *}" "${probe_detail#* }"
	fi
	printf '{"ok":%s,"reason":"%s","container":%s,"http_port":%s,"http_status":%s,"probe":%s}\n' \
		"$ok" "$status_reason" "$container" "$checked_port" "$http_status" "$probe"
}

# 在访问 Docker、下载或写文件前检查所有参数，避免误把选项当成镜像版本。
ACTION="${1:-install}"
status_json=false
http_policy=auto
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
if [[ $ACTION == status ]]; then
	shift
	for option in "$@"; do
		case "$option" in
		--json)
			if $status_json; then invalid_usage; fi
			status_json=true ;;
		--require-http | --container-only)
			[[ $http_policy == auto ]] || invalid_usage
			http_policy="${option#--}" ;;
		*) invalid_usage ;;
		esac
	done
	if $status_json; then
		health='' probe_detail='' checked_port=null http_status=null
		# 早期 Docker、目录和锁错误也要返回同一结构，避免命令行诊断泄露配置。
		exec 2>/dev/null
		trap 'write_status_json "$?"' EXIT
	fi
elif (( $# > 1 )); then
	[[ $ACTION == upgrade && $# == 2 && $2 != -* ]] || invalid_usage
	if [[ -n $2 ]]; then
		VERSION="$2"
		IMAGE="${BLUE_MAIL_IMAGE:-ghcr.io/al-xjh/blue-mail:${VERSION}}"
		RAW="${BLUE_MAIL_RAW_BASE:-https://raw.githubusercontent.com/${REPO}/${VERSION}}"
	fi
fi

# CI 和容器可能有可读的 /dev/tty 节点，实际却没有控制终端。
has_terminal() { ( : < /dev/tty ) 2>/dev/null; }

# ---------- 1. 运行环境 ----------
status_reason=docker_unavailable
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
		[[ $ACTION != status ]] || die "Docker 守护进程不可用"
		systemctl start docker >/dev/null 2>&1 || true
		docker info >/dev/null 2>&1 || die "docker 已安装但守护进程不可用（systemctl start docker 失败）"
	elif command -v sudo >/dev/null 2>&1 && sudo -n docker info >/dev/null 2>&1; then
		SUDO="sudo -n"
	else
		die "当前用户无权访问 docker：请用 root 执行，或把用户加入 docker 组后重登"
	fi
fi

check_compose_version() {
	if ! $SUDO docker compose version >/dev/null 2>&1; then
		status_reason=compose_unavailable
		die "未检测到 Docker Compose v2 插件（docker compose）"
	fi
}
# status 的 ps 成功即可确认 Compose 可用，只在失败时单独诊断插件。
if [[ $ACTION != status ]]; then check_compose_version; fi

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
		# 与 Docker 安装及就绪检查一致，忽略用户配置中的额外 URL、输出和限额。
		curl -q -fsSL "$1" -o "$2"
	else
		wget -qO "$2" "$1"
	fi
}

if [[ $ACTION == status ]]; then
	status_reason=project_invalid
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
status_reason=lock_unavailable
command -v flock >/dev/null 2>&1 || die "请安装 util-linux（需要 flock 锁定安装目录）"
exec 9<.
status_reason=project_busy
if [[ $ACTION == status ]]; then
	# 监控与人工巡检可以同时读取，仍与安装、升级、备份和恢复互斥。
	flock -s -n 9 || die "无法锁定安装目录 ${DIR}，请等待安装、升级、备份或恢复完成后再试"
else
	flock -n 9 || die "无法锁定安装目录 ${DIR}，请确认没有其他安装或升级进程正在运行"
fi
status_reason=project_invalid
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
	unset COMPOSE_FILE COMPOSE_ENV_FILES COMPOSE_DISABLE_ENV_FILE COMPOSE_PROJECT_NAME
}

select_container() {
	local prefix="启动后的 "
	if [[ $ACTION == status || ${1:-} == before-up ]]; then prefix=""; fi
	status_reason=query_failed
	if ! container_id="$($SUDO docker compose ps --all --quiet blue-mail 2>/dev/null)"; then
		if [[ $ACTION == status ]]; then check_compose_version; fi
		die "无法查询${prefix}blue-mail 容器，请检查 Docker 连接"
	fi
	if [[ -z $container_id ]]; then
		if [[ ${1:-} == before-up ]]; then return 0; fi
		status_reason=container_missing
		die "找不到${prefix}blue-mail 容器"
	fi
	if [[ $container_id == *$'\n'* ]]; then
		status_reason=container_ambiguous
		die "检测到多个 blue-mail 容器，请检查 docker compose ps"
	fi
}

# Compose ps 按项目名和服务名筛选，同名的另一安装也会命中。旧容器可能没有目录标签。
# 目录放在最后，末尾追加 /，避免路径中的换行被当成端口或被命令替换去掉。
project_format='{{with index . "Config"}}{{with index . "Labels"}}{{with index . "com.docker.compose.project.working_dir"}}{{println}}project={{.}}/{{end}}{{end}}{{end}}'
matches_project_directory() {
	local project_dir
	[[ . -ef "$DIR" ]] || return 1
	if [[ $1 == *$'\nproject='* ]]; then
		project_dir="${1#*$'\nproject='}"
		[[ $project_dir == /* && . -ef "$project_dir" ]] || return 1
	fi
}

check_existing_project() {
	local existing
	select_container before-up
	[[ -n $container_id ]] || return 0
	# 单独的标记用于区分缺少标签的旧容器和没有任何结果的查询。
	if ! existing="$($SUDO docker inspect --format "checked$project_format" "$container_id" 2>/dev/null)" ||
		[[ $existing != checked && $existing != checked$'\nproject='* ]]; then
		die "无法核对现有容器的项目目录，已停止部署，请检查 Docker 连接"
	fi
	matches_project_directory "$existing" ||
		die "现有容器的项目目录与当前安装目录不符，已停止部署。请核对 BLUE_MAIL_DIR 和 .env 中的 COMPOSE_PROJECT_NAME"
}

# 状态查询从实际映射选择端口。安装和升级必须确认指定的端口确实由该容器发布。
# 只允许访问回环地址，双栈发布优先 IPv4。inspect 的 IPv6 地址通常不带方括号。
published_http_port() {
	local binding port ipv4="" ipv6=""
	while IFS= read -r binding; do
		[[ $binding == *:* ]] || continue
		port="${binding##*:}"
		if [[ $ACTION != status && $port != "$HTTP_PORT" ]]; then continue; fi
		case "${binding%:*}" in
		0.0.0.0 | 127.0.0.1)
			[[ -z $ipv4 || $ipv4 == "$port" ]] || return 1
			ipv4="$port" ;;
		:: | ::1 | '[::]' | '[::1]')
			[[ -z $ipv6 || $ipv6 == "$port" ]] || return 1
			ipv6="$port" ;;
		esac
	done <<< "$1"
	port="${ipv4:-$ipv6}"
	[[ $port =~ ^[1-9][0-9]{0,4}$ && $port -le 65535 ]] || return 1
	HTTP_PORT="$port"
	published_host=127.0.0.1
	if [[ -z $ipv4 ]]; then published_host='[::1]'; fi
}

# 容器健康检查还覆盖邮件服务、Redis 与 DNS。仅凭 HTTP 可访问不能判定安装成功。
ready() {
	local status before after format details
	checked_port=null http_status=null
	# 读取 HostIp 时 Docker CLI 可能按原始 JSON 渲染，未配置探针时没有 Health 键。
	format='{{if ne .State.Status "running"}}{{.State.Status}}{{else if index .State "Health"}}{{.State.Health.Status}}{{else}}no_healthcheck{{end}}'
	# docker port 同样需要一次 inspect。状态和映射从同一份快照读取，
	# 将另一次 inspect 留到 HTTP 返回后，避免拼接不同启动周期的结果。
	# 停机或没有网络映射时 Ports 可以是 null，不能直接 index，否则连状态也会丢失。
	format+='{{println}}{{.State.StartedAt}}{{with index . "NetworkSettings"}}{{with index . "Ports"}}'
	format+='{{range index . "80/tcp"}}{{println}}{{.HostIp}}:{{.HostPort}}{{end}}{{end}}{{end}}'
	format+="$project_format"
	if ! before="$($SUDO docker inspect --format "$format" "$container_id" 2>/dev/null)"; then
		status_reason=inspect_failed
		health=""
		ready_detail=("无法读取容器状态，" "请检查 Docker 连接" "以及容器是否仍存在。")
		return 1
	fi
	if ! matches_project_directory "$before"; then
		status_reason=project_mismatch
		health=""
		ready_detail=("容器的项目目录" "与当前安装目录不符，" "请检查 Compose 项目名。")
		return 1
	fi
	health="${before%%$'\n'*}"
	status_reason=container_not_ready
	case "$health" in
	healthy) ;;
	starting | unhealthy | created | restarting | paused | exited | dead | removing)
		ready_detail=("容器状态为 $health。")
		return 1
		;;
	no_healthcheck)
		ready_detail=("容器未配置健康检查，" "请检查镜像和 Compose 配置。")
		return 1
		;;
	*)
		health=unknown
		ready_detail=("无法识别容器状态，" "请检查 Docker 和 " "Compose 配置。")
		return 1
		;;
	esac
	if [[ $http_policy == container-only ]]; then
		status_reason=container_only
		ready_detail=("容器健康。" "已跳过宿主 HTTP 检查。")
		return 0
	fi
	# wget 安装路径不要求宿主机有 curl，容器内已检查 API 和反向代理。
	if ! command -v curl >/dev/null 2>&1; then
		status_reason=curl_missing
		if [[ $http_policy == require-http ]]; then
			ready_detail=("容器健康，" "但无法检查宿主 HTTP。" "请安装 curl 后重试。")
			return 1
		fi
		ready_detail=("容器健康。" "未安装 curl，" "已跳过宿主 HTTP 检查。")
		return 0
	fi
	details="${before%%$'\nproject='*}"
	details="${details#*$'\n'}"
	if [[ $details != ?*$'\n'* ]] || ! published_http_port "${details#*$'\n'}"; then
		status_reason=port_unavailable
		if [[ $ACTION == status ]]; then
			ready_detail=("容器健康，" "但无法确定唯一的" "本机 HTTP 端口，" "请检查 docker compose ps。")
		else
			ready_detail=("容器健康，" "但无法确认本机 HTTP " "端口 $HTTP_PORT 的映射，" "请检查 docker compose ps。")
		fi
		return 1
	fi
	checked_port="$HTTP_PORT"
	if status="$(curl -q --noproxy '*' -s -m 3 -o /dev/null -w '%{http_code}' "http://$published_host:${HTTP_PORT}/readyz" 2>/dev/null)"; then
		case "$status" in
		200)
			http_status=200
			if ! after="$($SUDO docker inspect --format "$format" "$container_id" 2>/dev/null)" ||
				[[ $before != "$after" ]] || ! matches_project_directory "$after"; then
				status_reason=state_changed
				ready_detail=("检查期间容器状态、" "端口或安装目录发生变化，" "无法确认就绪，请重试。")
				return 1
			fi
			status_reason=ready
			ready_detail=("容器健康，" "宿主 HTTP 端口 $HTTP_PORT 的 " "/readyz 返回 HTTP 200。")
			return 0 ;;
		[1-5][0-9][0-9])
			status_reason=http_status http_status="$status"
			ready_detail=("容器健康，" "但宿主 HTTP 端口 $HTTP_PORT 的 " "/readyz 返回 HTTP $status。") ;;
		*)
			status_reason=unexpected_reply
			ready_detail=("容器健康，" "但宿主 HTTP 端口 $HTTP_PORT 的 " "/readyz 响应无法识别。") ;;
		esac
	else
		case $? in
		28)
			status_reason=timeout
			ready_detail=("容器健康，" "但宿主 HTTP 端口 $HTTP_PORT 的 " "/readyz 响应超时。") ;;
		*)
			status_reason=connection_failed
			ready_detail=("容器健康，" "但无法访问宿主 HTTP 端口 " "$HTTP_PORT 的 /readyz。") ;;
		esac
	fi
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
		if [[ $last_probe =~ ^blue-mail-healthcheck:\ (api|nginx|postfix|dovecot|rspamd|redis|dns)\ (http_[1-5][0-9][0-9]|timeout|connection_failed|unexpected_reply|failed)$ ]]; then
			probe_detail="${BASH_REMATCH[1]} ${BASH_REMATCH[2]}"
		fi
	fi
}

# 同一组短语在窄终端按行显示，日志仍拼接为原来的完整句子。
# 先重定向整个函数，再从实际报告的文件描述符判断宽度和颜色。
report_readiness() {
	local IFS='' title="$1" color="$2" probe="${3:-}" part
	local heading='' label='' end=''
	if [[ -t 1 ]]; then measure_terminal <&1; fi
	if installer_tty 1; then
		printf -v heading '\033[1;%sm' "$color"
		label=$'\033[1m' end=$'\033[0m'
	elif ((terminal_columns >= 80)); then
		say "$title${ready_detail[*]}"
		if [[ -n $probe ]]; then say "最近一次容器健康检查：$probe"; fi
		return
	fi
	printf '%s%s%s\n' "$heading" "$title" "$end"
	if ((terminal_columns < 70)); then
		for part in "${ready_detail[@]}"; do printf '  %s\n' "${part% }"; done
	else
		printf '  %s\n' "${ready_detail[*]}"
	fi
	if [[ -n $probe ]]; then
		printf '\n%s最近一次容器健康检查%s\n  %s\n' "$label" "$end" "$probe"
	fi
}

if [[ $ACTION == status ]]; then
	[[ -f .env && -f docker-compose.yml ]] || die "未找到标准安装的 .env 和 docker-compose.yml，请检查 BLUE_MAIL_DIR"
	check_compose_file .env
	reset_compose_env
	select_container
	if ready; then
		if ! $status_json; then report_readiness 服务已就绪。 32; fi
		exit 0
	fi
	read_last_probe
	if ! $status_json; then report_readiness 服务未就绪。 33 "$probe_detail" >&2; fi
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

if [ -n "$existing_override" ] && [ "$existing_override" != "$OVERRIDE" ] &&
	{ [ "$HTTP_PORT" != 80 ] || [ "$HTTPS_PORT" != 443 ]; }; then
	die "检测到自定义 $existing_override，不能再生成 $OVERRIDE，请手动合并端口设置"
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
	say "检测到已有 .env，保留现有配置，仅补全缺失项与更新镜像标签"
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

# 所有缺失项都从同一份原始配置判断。暂存的赋值不参与其他键的判断。
env_updates=()
set_env() { # KEY VALUE（值按字面写入，不做替换）
	local k="$1" v="$2"
	case "$v" in
	*$'\n'* | *$'\r'*) die "环境变量 ${k} 的值不能包含换行" ;;
	esac
	env_updates+=("$k=$v")
}

write_env_updates() {
	# 内建 printf 通过管道传入，不把密码和密钥放进 awk 命令行。
	# 第一段输入是单行赋值，原文件仍按 Compose 多行记录处理。
	printf '%s\n' "${env_updates[@]}" | LC_ALL=C awk '
		FILENAME == "-" {
			key = substr($0, 1, index($0, "=") - 1)
			if (!(key in updates)) order[++count] = key
			updates[key] = $0
			next
		}
	'"$env_records"'
		{
			key = $0
			sub(/^[[:space:]]*(export[[:space:]]+)?/, "", key)
			if (sub(/[[:space:]]*[:=].*$/, "", key) && key in updates) {
				print updates[key]
				seen[key] = 1
			} else print
		}
		END {
			for (i = 1; i <= count; i++)
				if (!(order[i] in seen)) print updates[order[i]]
		}
	' - "$ENV_FILE" > "$ENV_FILE.tmp"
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
write_env_updates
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
mkdir "$STAGE/original" "$STAGE/links" "$STAGE/expected" "$STAGE/displaced"
for config in "${configs[@]}"; do
	[ ! -d "$config" ] || die "$config 不能是目录"
	if [ -L "$config" ]; then
		cp -a "$config" "$STAGE/links/"
	fi
	if [ -f "$STAGE/$config" ]; then
		cp "$STAGE/$config" "$STAGE/expected/"
	fi
done
# 目录锁只约束协作的安装、恢复和备份进程。编辑器等外部写入者仍可能在
# config 或 pull 期间改写文件。仅允许回滚本次实际发布且内容未变的文件。
file_exists() { [ -e "$1" ] || [ -L "$1" ]; }
matches_published() {
	local live="${2:-$1}"
	if [ -f "$STAGE/expected/$1" ]; then
		[ -f "$live" ] && [ ! -L "$live" ] && cmp -s "$STAGE/expected/$1" "$live"
	else
		[ ! -e "$live" ] && [ ! -L "$live" ]
	fi
}
matches_original() {
	if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/$1" ]; then
		[ -f "$1" ] && cmp -s "$BACKUP_DIR/$1" "$1"
	else
		[ ! -e "$1" ] && [ ! -L "$1" ]
	fi
}
matches_moved_original() {
	local moved="$STAGE/original/$1" link
	if [ -L "$STAGE/links/$1" ]; then
		[ -L "$moved" ] || return 1
		# 保留链接目标末尾可能存在的换行符。
		link="$(readlink -n -- "$moved" && printf .)" || return 1
		[ "$link" = "$(readlink -n -- "$STAGE/links/$1" && printf .)" ] || return 1
		link="${link%.}"
		# 移走的相对链接仍须按原安装目录解析。
		case "$link" in /*) moved="$link" ;; *) moved="./$link" ;; esac
	else
		[ ! -L "$moved" ] || return 1
	fi
	[ -f "$moved" ] && cmp -s -- "$BACKUP_DIR/$1" "$moved"
}
move_noreplace() {
	# mv -n 跳过同名目标时也可能返回成功，必须确认源文件已移走。
	mv -nT -- "$1" "$2" && ! file_exists "$1"
}
publish_new_file() {
	move_noreplace "$1" "$2" ||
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
	local config original displaced failed=false
	for config in "${configs[@]}"; do
		original="$STAGE/original/$config"
		displaced="$STAGE/displaced/$config"
		if [ -f "$STAGE/expected/$config" ] && ! file_exists "$STAGE/$config"; then
			# 确认回滚对象是实际移走的版本，并保留任何后来占用原路径的文件。
			if ! matches_published "$config" || ! move_noreplace "$config" "$displaced" ||
				! matches_published "$config" "$displaced"; then
				if file_exists "$displaced"; then move_noreplace "$displaced" "$config" || true; fi
				say "$config 已被外部修改或无法移走，保留现场，未自动覆盖" >&2
				failed=true
				continue
			fi
		fi
		if file_exists "$original" && ! move_noreplace "$original" "$config"; then
			say "$config 无法还原，保留现场，未自动覆盖" >&2
			failed=true
		fi
	done
	if [ "$failed" = true ]; then
		say "配置回滚未完成，请检查 ${DIR}/${STAGE_PATH} 中的 original 和 displaced" >&2
	else
		cleanup_stage
	fi
}
# 下载模板和生成配置可能耗时较长，发布前再次核对原始项目。
check_project_files original
trap rollback_config EXIT
for config in "${configs[@]}"; do
	# 上一个文件发布期间，尚未替换的文件也可能被编辑。
	matches_original "$config" || die "$config 在安装期间发生变化，已停止部署"
	if [ -n "$BACKUP_DIR" ] && [ -f "$BACKUP_DIR/$config" ]; then
		# 核对真正移走的文件。外部编辑可能恰好发生在 cmp 与 mv 之间。
		move_noreplace "$config" "$STAGE/original/$config" || die "无法移走 $config，已停止部署"
		matches_moved_original "$config" || die "$config 在安装期间发生变化，已停止部署"
	fi
	if [ "$config" != "$OVERRIDE" ] || [ "$retire_override" = false ]; then
		publish_new_file "$STAGE/$config" "$config"
	fi
done

reset_compose_env
check_project_files
$SUDO docker compose config >/dev/null || die "docker compose config 校验失败，检查 ${DIR}/.env"

# ---------- 6. 启动 ----------
step "拉取镜像 ${IMAGE}"
check_project_files
$SUDO docker compose pull
check_project_files
# 在留下端口备份或允许 up 替换容器前，核对拉取镜像后实际选中的项目。
check_existing_project
check_project_files
if [ "$retire_override" = true ]; then
	# 同一秒多次切换端口也应保留每份备份，复用本次临时目录的唯一后缀。
	backup_override="${OVERRIDE}.bak-$(date +%Y%m%d%H%M%S).${STAGE_PATH##*.}"
	cp -a "$STAGE/original/$OVERRIDE" "$STAGE/override-backup"
	publish_new_file "$STAGE/override-backup" "$backup_override"
	say "已把旧的 docker-compose.override.yml 改名为 .bak-*（端口回到默认 80/443）。"
fi
step "启动服务"
# 发布 .bak-* 时也可能出现优先级更高的 Compose 文件。最后一次核对成功后
# 才解除回滚，up 可能已替换运行中的容器，此后不能单独回退磁盘配置。
check_project_files
trap cleanup_stage EXIT
$SUDO docker compose up -d

step "等待就绪"
select_container
ok=""
for attempt in $(seq 1 40); do
	if ready; then
		ok=1
		break
	fi
	if [[ -n $bold ]]; then
		printf '\r  就绪检查  %2d / 40' "$attempt"
	fi
	sleep 3
done
if [[ -n $bold && $attempt != 1 ]]; then printf '\r\033[K'; fi
if [ -z "$ok" ]; then
	read_last_probe
	# 故障提示走标准错误，独立于标准输出上的进度和汇总样式。
	if installer_tty 2; then say >&2; fi
	report_readiness 服务未就绪。 33 "$probe_detail" >&2
	if installer_tty 2; then
		printf '\n\033[1m查看容器状态和日志\033[0m\n  安装目录：%s\n' "$DIR" >&2
	else
		say "在安装目录 ${DIR} 下查看容器状态和日志：" >&2
	fi
	say "  ${SUDO:+$SUDO }docker compose ps --all blue-mail" >&2
	say "  ${SUDO:+$SUDO }docker compose logs --tail 40 blue-mail" >&2
	die "启动失败"
fi

# ---------- 7. 汇总 ----------
compact_summary=false
if [[ -n $bold ]]; then
	measure_terminal <&1
	if ((terminal_columns < 68)); then compact_summary=true; fi
fi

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
	say "${success}升级完成。${reset}"
	say
	summary_field 安装目录 "$DIR"
	if [[ -n $bold ]]; then
		summary_field 原镜像 "${OLD_IMAGE:-未知}"
		summary_field 新镜像 "$IMAGE"
	else
		say "  版本        ${OLD_IMAGE:-未知} → ${IMAGE}"
	fi
	summary_field 备份目录 "$BACKUP_DIR"
	summary_field 访问地址 "${underline}${BASE_URL_V}${reset}"
	say
	if [[ -n $bold ]]; then
		say "${warning}回滚${reset}"
		if $compact_summary; then
			say '  1. 编辑安装目录下的 .env'
			say '     将 BLUE_MAIL_IMAGE 改回原镜像。'
		else
			say '  1. 编辑安装目录下的 .env，将 BLUE_MAIL_IMAGE 改回原镜像。'
		fi
		say '  2. 在安装目录下执行'
		say
		say '  docker compose up -d'
	else
		say "回滚：把 ${DIR}/.env 里的 BLUE_MAIL_IMAGE 改回 ${OLD_IMAGE:-旧镜像}，再执行 docker compose up -d"
	fi
	exit 0
fi

say
say "${success}安装完成。${reset}"
say
summary_field 安装目录 "$DIR"
summary_field 镜像 "$IMAGE"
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
		ports='签发后网页（443）和邮件服务（25/465/587/993/995）'
		if $compact_summary; then
			ports=$'签发后网页（443）和邮件服务\n  （25/465/587/993/995）'
		fi
		summary_field 证书与续期 '在「域名证书」中配置域名与证书。' \
			'支持 HTTP-01、DNS-01 自动签发或手动上传 PEM。' \
			"$ports" '自动启用 TLS，无需重启容器。'
	else
		summary_field 邮件域名 "$HOSTNAME_V"
		summary_field 外部收发 '先配置 MX / SPF / DKIM / DMARC。' '在「域名与 DNS 检查」中核对记录。'
		summary_field 证书与续期 '在「域名证书」中配置，推荐 HTTP-01。' '需要设置 A 记录并放行 80 端口。'
	fi
elif [ -z "$HOSTNAME_V" ]; then
	cat <<EOF

${warning}未配置域名：${reset}可以用上面的访问地址登录，外部收信不可用。
域名、证书（HTTP-01 或 DNS-01 自动签发、也可手动上传 PEM）与续期，在后台 ${underline}${BASE_URL_V}/admin${reset} 的「域名证书」里配置；
证书签好后网页与邮件（25/465/587/993/995 之外的 443）自动切到 https，无需重启容器。
EOF
else
	cat <<EOF

域名 ${HOSTNAME_V}：配置 MX / SPF / DKIM / DMARC 后才能收发外部邮件，检查项见后台「域名与 DNS 检查」。
证书在后台 ${underline}${BASE_URL_V}/admin${reset} 的「域名证书」里配置（推荐 HTTP-01，只需 A 记录与放行 80）。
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
