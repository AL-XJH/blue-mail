#!/bin/sh
set -eu

: "${BLUE_MAIL_DB_PATH:=/data/blue-mail.db}"
: "${BLUE_MAIL_RSPAMD_DKIM_DIR:=/var/lib/rspamd/dkim}"
: "${BLUE_MAIL_RSPAMD_DKIM_SYNC_SECONDS:=60}"

# 每轮独立运行。SQLite 忙、建表未完成或解码失败时保留旧密钥。
if [ "${1:-}" != "--once" ]; then
	while true; do
		sh "$0" --once || echo 'warning: DKIM sync failed, will retry' >&2
		sleep "$BLUE_MAIL_RSPAMD_DKIM_SYNC_SECONDS"
	done
fi

dir=$BLUE_MAIL_RSPAMD_DKIM_DIR
mkdir -p "$dir"
# 定时同步与手动 --once 必须从读取 SQLite 到清理旧文件一直串行。
# 只锁单个文件仍会让较早的快照覆盖刚轮换的密钥，或删除刚启用的域名。
exec 9<"$dir"
flock -w 10 -x 9 || { echo 'DKIM sync failed (directory lock)' >&2; exit 1; }
# 等待锁时挂载目录可能已被替换。后续操作始终使用持锁的目录，避免按旧快照
# 轮换或清理新目录中的密钥。容器内的子进程继承同一文件描述符。
locked=/proc/self/fd/9
[ "$dir" -ef "$locked" ] || { echo 'DKIM sync failed (directory changed)' >&2; exit 1; }
owner=
for user in _rspamd rspamd; do
	if id "$user" >/dev/null 2>&1; then
		owner=$user
		chown "$owner:$owner" "$locked"
		break
	fi
done
[ -f "$BLUE_MAIL_DB_PATH" ] || exit 0

umask 077
# 与镜像内的 DNS 探针共用 Python 3。一次查询后立即释放读锁，在同一进程内
# 比对和发布文件，不逐域启动 base64，也不把整份私钥列表落盘。
exec python3 -I -S - "$BLUE_MAIL_DB_PATH" "$dir" "$owner" "$locked" <<'PY'
import base64
from contextlib import closing
import grp
import os
from pathlib import Path
import pwd
import sqlite3
import stat
import sys
import tempfile


def active_keys(database):
    keys = {}
    uri = database.absolute().as_uri() + '?mode=ro'
    with closing(sqlite3.connect(uri, uri=True)) as db:
        rows = db.execute("SELECT name,dkim_selector,dkim_private_key FROM domains WHERE status='active'")
        for domain, selector, encoded in rows:
            name = f"{domain}.{selector or 'blue-mail'}.key"
            if (not domain or name.startswith('.') or '/' in name or '\x00' in name or
                    name in keys or not encoded):
                raise ValueError('invalid DKIM row')
            keys[name] = base64.b64decode(encoded, validate=True)
    return keys


def set_permissions(fd, owner):
    meta = os.fstat(fd)
    if owner and (meta.st_uid, meta.st_gid) != owner:
        os.fchown(fd, *owner)
    if stat.S_IMODE(meta.st_mode) != 0o640:
        os.fchmod(fd, 0o640)


def open_key(name, flags):
    return os.open(name, flags | os.O_NOFOLLOW | os.O_NONBLOCK)


def needs_replacement(path, key, owner):
    # Check every destination before starting a rotation. Even a valid DNS
    # name can exceed the filesystem limit once the selector is appended.
    try:
        existing = path.lstat()
    except FileNotFoundError:
        return True
    if stat.S_ISDIR(existing.st_mode):
        raise ValueError('directory at DKIM destination')
    # Never follow links or repair permissions through a shared inode.
    if stat.S_ISREG(existing.st_mode):
        with open(path, 'rb', opener=open_key) as current:
            meta = os.fstat(current.fileno())
            if (stat.S_ISREG(meta.st_mode) and meta.st_nlink == 1 and meta.st_size == len(key)
                    and current.read(len(key) + 1) == key):
                set_permissions(current.fileno(), owner)
                return False
    return True


def publish(path, key, owner):
    tmp = tempfile.NamedTemporaryFile(dir=path.parent, prefix='.dkim.', delete=False)
    try:
        with tmp:
            tmp.write(key)
            tmp.flush()
            set_permissions(tmp.fileno(), owner)
        os.replace(tmp.name, path)
    except BaseException:
        Path(tmp.name).unlink(missing_ok=True)
        raise


def sync(database, configured, user, directory):
    owner = (pwd.getpwnam(user).pw_uid, grp.getgrnam(user).gr_gid) if user else None
    keys = active_keys(database)
    if not directory.samefile(configured):
        raise ValueError('DKIM directory changed')
    changes = [(directory / name, key) for name, key in keys.items()
               if needs_replacement(directory / name, key, owner)]
    for path, key in changes:
        publish(path, key, owner)
    if not directory.samefile(configured):
        raise ValueError('DKIM directory changed')
    for path in directory.iterdir():
        if path.suffix == '.key' and path.name not in keys and (path.is_symlink() or path.is_file()):
            path.unlink(missing_ok=True)


try:
    sync(Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3], Path(sys.argv[4]))
except Exception as exc:
    # Database contents and key material must never appear in supervisor logs.
    sys.exit('DKIM sync failed (' + type(exc).__name__ + ')')
PY
