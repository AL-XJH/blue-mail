#!/bin/sh
set -eu

usage() {
	cat <<'HELP'
Usage: blue-mail-healthcheck [--api-only | --service NAME ...] [--verbose | --json]
                            [--timing]

By default, stop at the first failure and stay silent on success.
  --api-only    Probe only local API readiness, as used during bootstrap
  --service NAME
                Check only named services. Repeat to select several.
                Each runs once in this order (all by default):
                api nginx postfix dovecot rspamd redis dns
  --verbose     Run all selected checks and print one result per line
                Terminals also show a header and summary
  --json        Run all selected checks and print an object with ok and checks
  --timing      With --verbose or --json, include elapsed time per probe
                in milliseconds (10 ms resolution, JSON key duration_ms, null if unavailable)
  -h, --help    Show this help without probing services

Exit codes: 0 selected checks passed, 1 a check failed, 2 invalid arguments.
HELP
}

invalid_usage() {
	usage >&2
	exit 2
}

mode=quiet
api_only=false
timing=false
selected=''
while [ "$#" -gt 0 ]; do
	option=$1
	shift
	case "$option" in
	--api-only) api_only=true ;;
	--timing) timing=true ;;
	--service)
		case "${1:-}" in
		api | nginx | postfix | dovecot | rspamd | redis | dns) selected="$selected $1" ;;
		*) invalid_usage ;;
		esac
		shift
		;;
	--verbose | --json)
		if [ "$mode" != quiet ]; then invalid_usage; fi
		mode=${option#--}
		;;
	-h | --help) usage; exit 0 ;;
	*) invalid_usage ;;
	esac
done
if "$timing" && [ "$mode" = quiet ]; then invalid_usage; fi
if "$api_only"; then
	if [ -n "$selected" ]; then invalid_usage; fi
	selected=' api'
fi

terminal_report=false
compact=false
short_summary=false
result_width=16

# Only query an interactive output terminal. Leave pipes and Docker's
# default probe independent of stty, including when stdin is a script.
measure_terminal() {
	size=$(exec stty size 2>/dev/null) || return 0
	width=${size##* }
	case "$width" in
	[1-9] | [1-9][0-9]) ;;
	*) return 0 ;;
	esac
	if [ "$width" -lt 26 ] || { "$timing" && [ "$width" -lt 37 ]; }; then compact=true; fi
	if [ "$width" -lt 27 ]; then short_summary=true; fi
}

heading='' passed='' attention='' reset=''
if [ "$mode" = verbose ] && [ -t 1 ]; then
	terminal_report=true
	measure_terminal <&1
	result_width=17
	case "${TERM:-}" in
	'' | dumb) ;;
	*)
		if [ -z "${NO_COLOR:-}" ]; then
			esc=$(printf '\033')
			heading="${esc}[1m" passed="${esc}[1;32m"
			attention="${esc}[1;33m" reset="${esc}[0m"
		fi
		;;
	esac
	if "$compact"; then
		if "$timing"; then
			printf '%s%-8s %10s\n  %s%s\n' "$heading" Service Elapsed Result "$reset"
		else
			printf '%sService\n  Result%s\n' "$heading" "$reset"
		fi
	elif "$timing"; then
		printf '%s%-8s %-*s %10s%s\n' "$heading" Service "$result_width" Result Elapsed "$reset"
	else
		printf '%s%-7s  %s%s\n' "$heading" Service Result "$reset"
	fi
fi

# Read the Linux uptime clock at centisecond resolution, without spawning a
# process or depending on the wall clock. An unavailable clock leaves a null.
read_clock() {
	clock_ms=''
	if ! { read -r uptime _ < /proc/uptime; } 2>/dev/null; then return 0; fi
	seconds=${uptime%.*}
	fraction=${uptime#*.}
	case "$seconds" in '' | *[!0-9]*) return 0 ;; esac
	case "$fraction" in [0-9][0-9]) ;; *) return 0 ;; esac
	# Prefix the fraction to keep leading zeros out of shell octal notation.
	clock_ms=$((seconds * 1000 + (1$fraction - 100) * 10))
}

ok=true
checks=''
durations=''
# Docker retains probe output. Only report fixed service names and reason codes,
# never response bodies, resolver addresses or command diagnostics.
record() {
	if "$timing"; then
		read_clock
		elapsed=null
		if [ -n "$started" ] && [ -n "$clock_ms" ] && [ "$clock_ms" -ge "$started" ]; then
			elapsed=$((clock_ms - started))
		fi
	fi
	if [ "$2" != ok ]; then ok=false; fi
	case "$mode" in
	verbose)
		if [ "$2" = ok ]; then style=$passed; else style=$attention; fi
		if "$timing"; then
			label='n/a'
			if [ "$elapsed" != null ]; then label="$elapsed ms"; fi
		fi
		if "$compact"; then
			if "$timing"; then printf '%-8s %10s\n' "$1" "$label"; else printf '%s\n' "$1"; fi
			printf '  %s%s%s\n' "$style" "$2" "$reset"
		elif "$timing"; then
			printf '%-8s %s%-*s%s %10s\n' "$1" "$style" "$result_width" "$2" "$reset" "$label"
		else
			printf '%-8s %s%s%s\n' "$1" "$style" "$2" "$reset"
		fi
		;;
	json)
		checks="${checks}${checks:+,}\"$1\":\"$2\""
		if "$timing"; then durations="${durations}${durations:+,}\"$1\":$elapsed"; fi
		;;
	quiet)
		if "$ok"; then return; fi
		printf 'blue-mail-healthcheck: %s %s\n' "$1" "$2" >&2
		exit 1
		;;
	esac
}

http_probe() {
	if code=$(curl -q --noproxy '*' --silent --connect-timeout 1 --max-time "$2" \
		--output /dev/null --write-out '%{http_code}' "$3" 2>/dev/null); then
		# Never follow redirects. The public proxy may redirect to HTTPS,
		# but the direct API readiness check must always complete with 200.
		case "$1:$code" in
		*:200 | nginx:301 | nginx:302 | nginx:307 | nginx:308) record "$1" ok ;;
		*:[1-5][0-9][0-9]) record "$1" "http_$code" ;;
		*) record "$1" unexpected_reply ;;
		esac
	else
		case $? in
		7) record "$1" connection_failed ;;
		28) record "$1" timeout ;;
		*) record "$1" failed ;;
		esac
	fi
}

command_failure() {
	case "$2" in
	124 | 137) record "$1" timeout ;;
	*) record "$1" failed ;;
	esac
}

service_probe() {
	service=$1
	shift
	# Leave time for a diagnostic before Docker kills a stuck healthcheck.
	if timeout -k 1 2 "$@" >/dev/null 2>&1; then
		record "$service" ok
	else
		command_failure "$service" "$?"
	fi
}

redis_probe() {
	if reply=$(timeout -k 1 2 redis-cli --raw ping 2>/dev/null); then
		if [ "$reply" = PONG ]; then record redis ok; else record redis unexpected_reply; fi
	else
		command_failure redis "$?"
	fi
}

# Iterate the fixed list so repeated selectors never repeat a probe or JSON key.
for name in api nginx postfix dovecot rspamd redis dns; do
	case "$selected " in
	' ' | *" $name "*) ;;
	*) continue ;;
	esac
	if "$timing"; then
		read_clock
		started=$clock_ms
	fi
	case "$name" in
	api) http_probe api 4 http://127.0.0.1:8080/readyz ;;
	nginx) http_probe nginx 1 http://127.0.0.1/livez ;;
	# Postfix checks the master lock, unlike a potentially stale spool PID.
	postfix) service_probe postfix postfix status ;;
	dovecot) service_probe dovecot doveadm service status ;;
	rspamd) service_probe rspamd rspamadm control stat ;;
	redis) redis_probe ;;
	dns)
		# The DNS probe has its own UDP and TCP deadlines for both resolvers.
		if blue-mail-dns-check >/dev/null 2>&1; then record dns ok; else record dns failed; fi
		;;
	esac
done
if [ "$mode" = json ]; then
	if "$timing"; then
		printf '{"ok":%s,"checks":{%s},"duration_ms":{%s}}\n' "$ok" "$checks" "$durations"
	else
		printf '{"ok":%s,"checks":{%s}}\n' "$ok" "$checks"
	fi
fi
if "$terminal_report"; then
	if "$ok"; then
		set -- 'All selected' 'checks passed.'
	else
		set -- 'One or more' 'checks failed.'
	fi
	if "$short_summary"; then
		printf '\n%s\n%s\n' "$1" "$2"
	else
		printf '\n%s %s\n' "$1" "$2"
	fi
fi
"$ok"
