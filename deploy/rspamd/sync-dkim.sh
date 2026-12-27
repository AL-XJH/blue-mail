#!/bin/sh
set -eu

: "${BLUE_MAIL_DB_PATH:=/data/blue-mail.db}"
: "${BLUE_MAIL_RSPAMD_DKIM_DIR:=/var/lib/rspamd/dkim}"
: "${BLUE_MAIL_RSPAMD_DKIM_SYNC_SECONDS:=60}"

# 在独立 shell 执行每轮同步，避免 sync_keys || true 使函数内的 set -e 失效。
# SQLite 忙、建表未完成或解码失败时，不能按不完整的结果清理旧密钥。
if [ "${1:-}" != "--once" ]; then
	while true; do
		sh "$0" --once || echo 'warning: DKIM sync failed, will retry' >&2
		sleep "$BLUE_MAIL_RSPAMD_DKIM_SYNC_SECONDS"
	done
fi

dir=$BLUE_MAIL_RSPAMD_DKIM_DIR
mkdir -p "$dir"
owner=
for user in _rspamd rspamd; do
	if id "$user" >/dev/null 2>&1; then
		owner=$user
		chown "$owner:$owner" "$dir"
		break
	fi
done
[ -f "$BLUE_MAIL_DB_PATH" ] || exit 0

umask 077
work=$(mktemp -d)
tmpfile=
trap 'rm -rf -- "$work"; if [ -n "$tmpfile" ]; then rm -f -- "$tmpfile"; fi' EXIT
trap 'exit 1' HUP INT TERM
sqlite3 -readonly -bail -separator '|' "$BLUE_MAIL_DB_PATH" "SELECT name,dkim_selector,dkim_private_key FROM domains WHERE status='active';" >"$work/rows"

while IFS='|' read -r domain selector private_key; do
	[ -n "$selector" ] || selector="blue-mail"
	case "$domain.$selector" in
		.*|*/*) echo 'invalid DKIM key name' >&2; exit 1 ;;
	esac
	[ -n "$private_key" ] || exit 1
	name="$domain.$selector.key"
	keyfile="$dir/$name"
	# 以文件名索引保留集，避免对每个旧密钥重新扫描整份列表。
	: >"$work/$name"
	if [ ! -L "$keyfile" ] && [ -f "$keyfile" ] && [ "$(base64 -w 0 <"$keyfile")" = "$private_key" ]; then
		continue
	fi
	tmpfile=$(mktemp "$dir/.dkim.XXXXXXXX")
	printf '%s' "$private_key" | base64 -d >"$tmpfile"
	chmod 0640 "$tmpfile"
	if [ -n "$owner" ]; then chown "$owner:$owner" "$tmpfile"; fi
	mv -fT -- "$tmpfile" "$keyfile"
	tmpfile=
done <"$work/rows"

for existing in "$dir"/*.key; do
	[ -f "$existing" ] || continue
	[ -f "$work/${existing##*/}" ] || rm -f -- "$existing"
done

# 复用原文件时也修复权限与属主，只修改不符合要求的普通文件。
find "$dir" -maxdepth 1 -type f -name '*.key' ! -perm 0640 -exec chmod 0640 -- {} +
if [ -n "$owner" ]; then
	find "$dir" -maxdepth 1 -type f -name '*.key' \( ! -user "$owner" -o ! -group "$owner" \) -exec chown "$owner:$owner" -- {} +
fi
