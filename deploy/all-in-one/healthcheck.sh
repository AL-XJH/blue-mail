#!/bin/sh
# Check API readiness directly: the public HTTP vhost may only redirect to HTTPS.
set -eu
fail() {
	printf 'LapisMail healthcheck: %s %s\n' "$1" "$2" >&2
	exit 1
}

http_probe() {
	component=$1
	if http_status=$(curl -q --noproxy '*' --silent --connect-timeout 1 --max-time "$2" \
		--output /dev/null --write-out '%{http_code}' "$3"); then
		case "$component:$http_status" in
		api:200 | nginx:200 | nginx:301 | nginx:302 | nginx:307 | nginx:308) return 0 ;;
		esac
		case "$http_status" in
		[1-5][0-9][0-9]) fail "$component" "http_$http_status" ;;
		*) fail "$component" unexpected_reply ;;
		esac
	else
		case $? in
		7) fail "$component" connection_failed ;;
		28) fail "$component" timeout ;;
		*) fail "$component" failed ;;
		esac
	fi
}

http_probe api 4 http://127.0.0.1:8080/readyz
# At bootstrap and in the standalone API image there are no local mail daemons or proxy.
if [ "${1:-}" = --api-only ]; then
	printf 'LapisMail API ready\n'
	exit 0
fi

# Independently require a responding reverse proxy. Do not follow redirects to
# an external hostname: readiness above has already checked the API itself.
http_probe nginx 1 http://127.0.0.1/livez

raw_pid=$(cat /var/spool/postfix/pid/master.pid 2>/dev/null) || fail postfix failed
# postfix master pads its pid file with leading spaces; keep digits only.
postfix_pid=$(printf '%s' "$raw_pid" | tr -cd '0-9')
case "$postfix_pid" in '') fail postfix unexpected_reply ;; esac
[ "$postfix_pid" -gt 0 ] || fail postfix unexpected_reply
kill -0 "$postfix_pid" 2>/dev/null || fail postfix failed
doveadm service status >/dev/null 2>&1 || fail dovecot failed
rspamadm control stat >/dev/null 2>&1 || fail rspamd failed
redis_status=$(redis-cli --raw ping 2>/dev/null) || fail redis failed
[ "$redis_status" = PONG ] || fail redis unexpected_reply
# A running Rspamd is insufficient when its recursive resolver is unavailable.
blue-mail-dns-check >/dev/null 2>&1 || fail dns failed
printf 'LapisMail ready\n'
