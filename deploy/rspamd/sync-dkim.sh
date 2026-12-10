#!/bin/sh
set -eu

: "${BLUE_MAIL_DB_PATH:=/data/blue-mail.db}"
: "${BLUE_MAIL_RSPAMD_DKIM_DIR:=/var/lib/rspamd/dkim}"
: "${BLUE_MAIL_RSPAMD_DKIM_SYNC_SECONDS:=60}"

chown_dkim_dir() {
	if id _rspamd >/dev/null 2>&1; then
		chown -R _rspamd:_rspamd "$BLUE_MAIL_RSPAMD_DKIM_DIR" 2>/dev/null || true
	elif id rspamd >/dev/null 2>&1; then
		chown -R rspamd:rspamd "$BLUE_MAIL_RSPAMD_DKIM_DIR" 2>/dev/null || true
	fi
}

sync_keys() {
	mkdir -p "$BLUE_MAIL_RSPAMD_DKIM_DIR"
	rows_file="$(mktemp)"
	chmod 0600 "$rows_file"
	trap 'rm -f "$rows_file"' EXIT HUP INT TERM
	if [ ! -f "$BLUE_MAIL_DB_PATH" ]; then
		rm -f "$rows_file"
		trap - EXIT HUP INT TERM
		chown_dkim_dir
		return 0
	fi
	sqlite3 -separator '|' "$BLUE_MAIL_DB_PATH" "SELECT name,dkim_selector,dkim_private_key FROM domains WHERE status='active';" >"$rows_file"

	keep_file="$(mktemp)"
	while IFS='|' read -r domain selector private_key; do
		[ -n "$domain" ] || continue
		[ -n "$selector" ] || selector="blue-mail"
		keyfile="$BLUE_MAIL_RSPAMD_DKIM_DIR/${domain}.${selector}.key"
		printf '%s\n' "$keyfile" >>"$keep_file"
		tmpfile="${keyfile}.tmp"
		printf '%s' "$private_key" | base64 -d >"$tmpfile"
		chmod 0640 "$tmpfile"
		mv "$tmpfile" "$keyfile"
	done <"$rows_file"

	# #19：删除已停用/已删除/改名域残留的旧私钥，避免 rspamd 继续用它签名。
	for existing in "$BLUE_MAIL_RSPAMD_DKIM_DIR"/*.key; do
		[ -f "$existing" ] || continue
		grep -qxF "$existing" "$keep_file" || rm -f "$existing"
	done
	rm -f "$keep_file"

	rm -f "$rows_file"
	trap - EXIT HUP INT TERM

	chown_dkim_dir
}

if [ "${1:-}" = "--once" ]; then
	sync_keys
	exit 0
fi

while true; do
	sync_keys || true
	sleep "$BLUE_MAIL_RSPAMD_DKIM_SYNC_SECONDS"
done
