#!/bin/sh
# Both images pass the same settings to Dovecot. Never put credentials in argv.
set -eu
conf=${1:-/etc/dovecot/dovecot.conf}
url=${BLUE_MAIL_AUTH_POLICY_URL:-http://127.0.0.1:8080/auth-policy}
case "$url" in
	*[[:space:]]*|*'#'*) echo 'error: invalid auth policy URL' >&2; exit 1 ;;
	*\?|*\?*\&) sep='' ;;
	*\?*) sep='&' ;;
	*) sep='?' ;;
esac
case "${BLUE_MAIL_AUTH_POLICY_SECRET:-}" in
	''|*[!A-Za-z0-9._~-]*) echo 'error: invalid auth policy secret' >&2; exit 1 ;;
esac
case "${AUTH_POLICY_HASH_NONCE:-}" in
	''|*[[:cntrl:]]*) echo 'error: invalid auth policy nonce' >&2; exit 1 ;;
esac

# Use literal values. In a sed replacement every & would reinsert the previous
# configuration line, corrupting URLs that already contain a query string.
tmp=$(mktemp "$conf.XXXXXX")
trap 'rm -f "$tmp"' EXIT
AUTH_POLICY_PREFIX="$url${sep}key=" awk '
  /^auth_policy_server_url = / {
    print "auth_policy_server_url = " ENVIRON["AUTH_POLICY_PREFIX"] ENVIRON["BLUE_MAIL_AUTH_POLICY_SECRET"]
    urls++
    next
  }
  /^auth_policy_hash_nonce = / {
    print "auth_policy_hash_nonce = " ENVIRON["AUTH_POLICY_HASH_NONCE"]
    nonces++
    next
  }
  { print }
  END { if (urls != 1 || nonces != 1) exit 1 }
' "$conf" >"$tmp" || { echo 'error: cannot configure Dovecot auth policy' >&2; exit 1; }
mv -f "$tmp" "$conf"
