#!/bin/sh
# Sourced by both entrypoints before Dovecot and the API consume these values.
prepare_auth_policy_file() (
	set -eu
	umask 077
	path=$1
	if [ -f "$path" ] && [ -s "$path" ]; then exit 0; fi

	# Lock the parent, since publishing a replacement changes the file inode.
	parent=$(dirname -- "$path")
	mkdir -p -- "$parent"
	exec 9<"$parent"
	flock -x 9
	if [ -f "$path" ] && [ -s "$path" ]; then exit 0; fi
	if [ -L "$path" ] || { [ -e "$path" ] && [ ! -f "$path" ]; }; then
		echo 'error: invalid auth policy file' >&2
		exit 1
	fi
	# A provisioner may install the shared secret without taking our lock.
	# Only replace an empty placeholder if it is still the same empty file.
	placeholder=
	if [ -f "$path" ]; then
		placeholder=$(stat -c '%d:%i:%f:%s:%z' -- "$path")
	fi

	# POSIX sh only returns the status of the last command in a pipeline.
	# Check the entropy read separately, including successful short reads.
	raw=$(od -An -v -tx1 -N32 /dev/urandom)
	value=$(printf '%s' "$raw" | tr -d ' \n')
	case "$value" in
		*[!0-9a-f]*) echo 'error: invalid auth policy random data' >&2; exit 1 ;;
	esac
	if [ "${#value}" -ne 64 ]; then
		echo 'error: incomplete auth policy random data' >&2
		exit 1
	fi
	tmp=$(mktemp -- "$parent/.auth-policy.XXXXXX")
	trap 'rm -f -- "$tmp"' EXIT
	printf '%s' "$value" > "$tmp"
	if [ -n "$placeholder" ]; then
		if [ -f "$path" ] && [ -s "$path" ]; then exit 0; fi
		[ -f "$path" ] && [ ! -L "$path" ] && [ "$placeholder" = "$(stat -c '%d:%i:%f:%s:%z' -- "$path")" ] || {
			echo 'error: auth policy file changed during initialization' >&2
			exit 1
		}
		mv -fT -- "$tmp" "$path"
	else
		# mv -n can succeed without moving anything. The checked reader below
		# will accept a complete provisioned value or reject the new occupant.
		mv -nT -- "$tmp" "$path"
	fi
)

read_auth_policy_file() {
	# Check, restrict and read the same inode. Explicit secret mounts can be
	# read-only projected links, so their permissions belong to the operator.
	python3 -I -S - "$1" "$2" <<'PY'
import os
import stat
import sys

path, external = sys.argv[1:]
try:
    flags = os.O_RDONLY | os.O_NONBLOCK | (0 if external else os.O_NOFOLLOW)
    with os.fdopen(os.open(path, flags), 'rb') as stream:
        meta = os.fstat(stream.fileno())
        if not stat.S_ISREG(meta.st_mode) or (not external and meta.st_nlink != 1):
            raise ValueError
        if not external and stat.S_IMODE(meta.st_mode) != 0o600:
            os.fchmod(stream.fileno(), 0o600)
        # Shell command substitution would silently drop embedded NUL bytes.
        # Both values have to fit in a single Linux environment string each.
        limit = 32 * os.sysconf('SC_PAGE_SIZE')
        if meta.st_size >= limit:
            raise ValueError
        value = stream.read(limit).rstrip(b'\n')
        if not value or any(c in value for c in (b'\x00', b'\r', b'\n')):
            raise ValueError
        sys.stdout.buffer.write(value)
except (OSError, ValueError):
    sys.exit('error: invalid or unreadable auth policy file')
PY
}

AUTH_POLICY_NONCE_FILE="${BLUE_MAIL_AUTH_POLICY_NONCE_FILE:-${BLUE_MAIL_DATA_DIR:-/data}/dovecot-auth-policy-nonce}"
prepare_auth_policy_file "$AUTH_POLICY_NONCE_FILE"
# The sourcing entrypoint passes the nonce only to configure-auth-policy.sh.
# shellcheck disable=SC2034
AUTH_POLICY_HASH_NONCE=$(read_auth_policy_file "$AUTH_POLICY_NONCE_FILE" "${BLUE_MAIL_AUTH_POLICY_NONCE_FILE:+external}")
if [ -z "${BLUE_MAIL_AUTH_POLICY_SECRET:-}" ]; then
	AUTH_POLICY_SECRET_FILE="${BLUE_MAIL_AUTH_POLICY_SECRET_FILE:-${BLUE_MAIL_DATA_DIR:-/data}/auth-policy-secret}"
	prepare_auth_policy_file "$AUTH_POLICY_SECRET_FILE"
	BLUE_MAIL_AUTH_POLICY_SECRET=$(read_auth_policy_file "$AUTH_POLICY_SECRET_FILE" "${BLUE_MAIL_AUTH_POLICY_SECRET_FILE:+external}")
fi
export BLUE_MAIL_AUTH_POLICY_SECRET
