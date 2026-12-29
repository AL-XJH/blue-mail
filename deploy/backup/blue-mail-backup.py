#!/usr/bin/env python3
"""Shell/cron recovery sets. Deliberately independent of native age backups."""
import argparse
from contextlib import contextmanager, ExitStack
import csv
import ctypes
import datetime as dt
from decimal import Decimal, InvalidOperation
import errno
import fcntl
import gzip
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import shlex
import signal
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import textwrap
import time
import uuid
import zlib

FORMAT = b"blue-mail-shell-backup-v2\n"
SET_NAME = re.compile(r"20[0-9]{6}-[0-9]{6}")
PAYLOAD = {"FORMAT", "manifest.json", "compose.json", "runtime.tar.gz",
           "blue-mail-backup.py", "blue-mail-backup.sh", "blue-mail-restore.sh"}
WRAPPER = '''#!/usr/bin/env bash
set -euo pipefail
umask 077
action=%s
if [[ $action == backup ]]; then
    case ${1:-} in list|verify) action=$1; shift ;; esac
fi
export BLUE_MAIL_RECOVERY_WRAPPER=embedded
exec python3 "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/blue-mail-backup.py" "$action" "$@"
'''


class Failure(Exception):
    pass


class Busy(Failure):
    pass


class BadArchiveChecksum(Failure):
    pass


class Interrupted(Exception):
    """Cancellation must escape per-set error handling in inventory and retention."""


RECOVERY_READ_ERRORS = (Failure, OSError, ValueError, KeyError, TypeError, OverflowError,
                        RecursionError, AttributeError, EOFError, zlib.error, tarfile.TarError)


def require(condition, message):
    if not condition:
        raise Failure(message)


def styled_terminal(stream):
    return stream.isatty() and os.getenv("TERM") not in (None, "", "dumb") and not os.getenv("NO_COLOR")


def report(title, *lines, kind="success", separator="; ", path=None):
    """Keep cron output unchanged and shell commands free of terminal escapes."""
    stream = sys.stderr if kind == "error" else sys.stdout
    if not styled_terminal(stream):
        parts = lines if path is None else (str(path), *lines)
        print(title, separator.join(parts), file=stream)
        return
    color = {"success": 32, "action": 36, "error": 31}[kind]
    print(f"\033[1;{color}m{title}\033[0m", file=stream)
    if kind == "action":
        print(*lines, sep="\n", file=stream)
        return
    if path is not None:
        print(f"  {path}", file=stream)
    width = max(3, shutil.get_terminal_size().columns)
    for line in lines:
        print(textwrap.fill(line, width=width, initial_indent="  ", subsequent_indent="  ",
                            break_long_words=False, break_on_hyphens=False), file=stream)


@contextmanager
def directory_lock(path, mode, busy="directory is in use by another operation"):
    # Lock the directory inode, keeping read-only recovery sets byte-for-byte intact.
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        try:
            fcntl.flock(fd, mode | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Busy(busy) from None
        require(os.path.samestat(os.fstat(fd), path.lstat()), "directory changed while locking")
        yield fd
    finally:
        os.close(fd)


def same_directory(path, fd):
    try:
        return os.path.samestat(os.fstat(fd), path.lstat())
    except FileNotFoundError:
        return False


def rename_noreplace(parent_fd, source, target):
    # Linux renameat2 keeps the timestamp hidden until the entire set can be
    # published. A plain rename would replace an empty directory after a race.
    rename = getattr(ctypes.CDLL(None, use_errno=True), "renameat2", None)
    require(rename is not None, "atomic publication requires renameat2")
    rename.argtypes = (ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint)
    rename.restype = ctypes.c_int
    rename_noreplace_flag = 1  # RENAME_NOREPLACE from linux/fs.h
    if rename(parent_fd, os.fsencode(source), parent_fd, os.fsencode(target), rename_noreplace_flag) != 0:
        error = ctypes.get_errno()
        require(error not in (errno.EINVAL, errno.ENOSYS, errno.EOPNOTSUPP),
                "filesystem does not support atomic publication without replacement")
        raise OSError(error, os.strerror(error))


@contextmanager
def staging_directory(parent, prefix):
    path = Path(tempfile.mkdtemp(prefix=prefix, dir=parent))
    with directory_lock(path, fcntl.LOCK_EX) as fd:
        try:
            os.fchmod(fd, 0o700)
            yield path, fd
        finally:
            # Publication moves our directory. A new occupant of the old
            # pathname must survive both successful and failed operations.
            if same_directory(path, fd):
                shutil.rmtree(path)


def run(args, *, stdin=None, timeout=180):
    # Never echo commands, compose output, environment, or Redis values on failure.
    try:
        result = subprocess.run(args, input=stdin, text=True, capture_output=True,
                                timeout=timeout, check=False)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise Failure(f"{args[0]} could not complete ({type(exc).__name__})") from None
    require(result.returncode == 0,
            f"{args[0]} failed (exit {result.returncode}); private command output suppressed")
    return result.stdout.strip()


def worker_mount(source, target, *, readonly=False):
    # Docker parses --mount as one CSV record, even when argv bypasses a shell.
    fields = ["type=bind", f"source={source}", f"target={target}"]
    if readonly:
        fields.append("readonly")
    record = io.StringIO()
    csv.writer(record).writerow(fields)
    return record.getvalue().rstrip("\r\n")


def worker(image, mounts, script):
    name = "blue-mail-shell-worker-" + uuid.uuid4().hex
    try:
        return run(["docker", "run", "--rm", "-i", "--name", name, "--network", "none",
                    *mounts, "--entrypoint", "/bin/sh", image, "-s"], stdin=script, timeout=180)
    finally:
        # Killing a timed-out Docker client does not necessarily stop its container.
        subprocess.run(["docker", "rm", "-f", name], text=True, capture_output=True, timeout=30)


def dump(path, value):
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n")
    path.chmod(0o600)


def sha(path):
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


class ArchiveWriter:
    """Hash each compressed byte as gzip writes it, including its footer."""

    def __init__(self, stream):
        self.stream = stream
        self.digest = hashlib.sha256()

    def write(self, data):
        written = self.stream.write(data)
        require(written == len(data), "short recovery archive write")
        self.digest.update(data)
        return written


class ArchiveReader:
    """Hash the compressed bytes as gzip consumes them, without a second read."""

    def __init__(self, stream):
        self.stream = stream
        self.digest = hashlib.sha256()

    def read(self, size):
        data = self.stream.read(size)
        self.digest.update(data)
        return data

    def verify(self, expected):
        # A parse error can stop gzip early. Hash any remaining bytes to keep
        # checksum failures distinct from structurally invalid archives.
        while self.read(1024 * 1024):
            pass
        if self.digest.hexdigest() != expected:
            raise BadArchiveChecksum("SHA256 mismatch; restore refused")


def relpath(value):
    require(isinstance(value, str) and value and not any(c in value for c in "\x00\n\r\\"),
            "invalid recovery path")
    p = PurePosixPath(value)
    require(not p.is_absolute() and all(x not in ("", ".", "..") for x in value.split("/")),
            "unsafe recovery path")
    return value


def absolute(value):
    p = Path(value)
    require(p.is_absolute(), "APP_DIR and BACKUP_DIR must be absolute paths")
    require(".." not in p.parts, "recovery paths must not contain parent components")
    # On Linux // and / refer to the same root, but pathlib distinguishes them
    # when checking ancestry. Normalize without resolving away symlinks.
    p = Path("/", *p.parts[1:])
    # Reject symlink ancestors, including a dangling final component.
    for item in [p, *p.parents]:
        require(not item.is_symlink(), "symlink destination/ancestor is forbidden")
    return p


def inspect(container):
    return json.loads(run(["docker", "inspect", container]))[0]


def config_digest(image_id):
    """Hash the original config blob, not the daemon-specific image .Id.

    Stream docker-save so classic and containerd exports need no on-disk image
    copy. Config JSON contains secrets; neither its bytes nor errors are logged.
    """
    process = subprocess.Popen(["docker", "image", "save", image_id],
                               stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    configs = {}
    referenced = set()
    try:
        assert process.stdout is not None
        with tarfile.open(fileobj=process.stdout, mode="r|") as archive:
            for member in archive:
                if not member.isfile() or member.size > 4 * 1024 * 1024:
                    continue
                if member.name != "manifest.json" and not re.fullmatch(r"(?:[0-9a-f]{64}\.json|blobs/sha256/[0-9a-f]{64})", member.name):
                    continue
                stream = archive.extractfile(member)
                assert stream is not None
                content = stream.read()
                try:
                    value = json.loads(content)
                except (ValueError, UnicodeDecodeError):
                    continue
                if member.name == "manifest.json" and isinstance(value, list):
                    referenced.update(entry.get("Config") for entry in value if isinstance(entry, dict))
                elif isinstance(value, dict) and isinstance(value.get("rootfs"), dict) and "architecture" in value and "os" in value:
                    configs[member.name] = "sha256:" + hashlib.sha256(content).hexdigest()
        # Containerd exports may include attestation configs. Only the config
        # selected by docker-save's image manifest identifies the runnable image.
        require(process.wait(timeout=30) == 0 and len(referenced) == 1 and referenced <= configs.keys(),
                "cannot prove a unique image config identity")
        return configs[referenced.pop()]
    finally:
        if process.poll() is None:
            process.kill()
            process.wait()
        if process.stdout is not None:
            process.stdout.close()


def image_repo_digests(image):
    return {entry.rsplit("@", 1)[-1] for entry in image.get("RepoDigests", [])
            if isinstance(entry, str) and "@" in entry and
            re.fullmatch(r"sha256:[0-9a-f]{64}", entry.rsplit("@", 1)[-1])}


def image_platform(image):
    return {key: image.get(key, "") for key in ("Os", "Architecture", "Variant")}


def image_identity(image):
    digests = sorted(image_repo_digests(image))
    return {"version": 1, "repo_digests": digests,
            "platform": image_platform(image),
            "config_digest": None if digests else config_digest(image["Id"])}


def recovery_image(manifest):
    image = json.loads(run(["docker", "image", "inspect", manifest["image"]]))[0]
    expected = manifest.get("image_identity")
    if expected is None:
        # Legacy v2 recorded either a config ID or a manifest ID. Prove it by
        # exact local ID, RepoDigest, or the original config blob. Never infer
        # equivalence from a tag or waive a mismatch.
        legacy_id = manifest.get("image_id")
        require(isinstance(legacy_id, str) and re.fullmatch(r"sha256:[0-9a-f]{64}", legacy_id),
                "legacy v2 image identity is invalid")
        repo_ids = {value.rsplit("@", 1)[-1] for value in image.get("RepoDigests", [])}
        require(image["Id"] == legacy_id or legacy_id in repo_ids or
                config_digest(image["Id"]) == legacy_id,
                "legacy v2 image identity cannot be proven; obtain the original image or create a new backup")
    else:
        require(isinstance(expected, dict) and expected.get("version") == 1,
                "invalid stable image identity")
        require(expected.get("platform") == image_platform(image), "required image platform changed")
        digests = expected.get("repo_digests")
        require(isinstance(digests, list) and all(isinstance(d, str) and re.fullmatch(r"sha256:[0-9a-f]{64}", d) for d in digests),
                "invalid stable image digest list")
        if digests:
            require(bool(set(digests) & image_repo_digests(image)),
                    "required image content changed; stable registry digest mismatch")
        else:
            digest = expected.get("config_digest")
            require(isinstance(digest, str) and re.fullmatch(r"sha256:[0-9a-f]{64}", digest),
                    "missing stable image config digest")
            require(config_digest(image["Id"]) == digest,
                    "required image content changed; config digest mismatch")
    # Execute by the destination daemon's immutable local identity, never by the
    # source daemon's .Id (which may refer to another type of OCI object).
    return image["Id"]


def utc():
    return dt.datetime.now(dt.timezone.utc).isoformat()


def file_mtime_ns(member):
    # Older v2 archives have either integer seconds or a float-derived PAX value.
    try:
        stamp = Decimal(member.pax_headers.get("mtime", str(member.mtime)))
        if stamp.is_finite() and stamp.copy_abs() < 10**11:
            return int(stamp * 10**9)
    except InvalidOperation:
        pass
    raise Failure("invalid archive modification time")


def compose_command(app, files):
    return ["docker", "compose", "--project-directory", str(app), "--env-file", str(app / ".env"),
            *[x for file in files for x in ("-f", str(file))]]


def literal_path(rendered):
    # compose config produces re-readable JSON. Docker inspect, filesystem
    # paths and the recovery manifest use the actual name instead.
    return rendered.replace("$$", "$")


def check_snapshot_stores(env):
    # The workers always read these two stores. A stale SQLite file and the
    # bundled redis-server can still be present after a configuration change.
    driver = (env.get("BLUE_MAIL_DB_DRIVER") or "").strip().lower()
    require(driver in ("", "sqlite", "sqlite3"), "BLUE_MAIL_DB_DRIVER must use SQLite for cold backup")
    database = (env.get("BLUE_MAIL_DB_PATH") or "").strip()
    require(not database or PurePosixPath(database) == PurePosixPath("/data/blue-mail.db"),
            "BLUE_MAIL_DB_PATH must use /data/blue-mail.db for cold backup")
    redis = (env.get("BLUE_MAIL_REDIS_ADDR") or "").strip().lower()
    require(not redis or redis in ("127.0.0.1:6379", "localhost:6379", "[::1]:6379",
                                    "127.0.0.1", "localhost", "[::1]"),
            "BLUE_MAIL_REDIS_ADDR must use embedded Redis on port 6379 for cold backup")


def snapshot_mounts(service):
    mounts = list(service.get("volumes", []))
    mounts.extend({"type": "tmpfs", "target": spec.partition(":")[0]}
                  for spec in service.get("tmpfs", []))
    for mount in mounts:
        raw = literal_path(mount["target"])
        target = os.path.normpath("/" + raw.lstrip("/"))
        yield mount, raw, target


def check_snapshot_mounts(service, binds):
    # Workers rebuild the DB and AOF under the /data bind. A nested mount
    # could hide those verified files from the service on the next start.
    for mount, raw, target in snapshot_mounts(service):
        if target in ("/data", "/data/blue-mail.db", "/data/redis"):
            expected = binds["/data"] + target[len("/data"):]
            require(mount["type"] == "bind" and binds.get(raw) == expected,
                    "snapshot mount would hide restored SQLite or Redis data")
        elif target.startswith("/data/redis/") or target in (
                "/data/blue-mail.db-wal", "/data/blue-mail.db-shm", "/data/blue-mail.db-journal"):
            raise Failure("unsupported snapshot mount over SQLite or Redis working files")


def check_config(config):
    require(set(config.get("services", {})) == {"blue-mail"},
            "only the single-container blue-mail deployment is supported")
    for network in config.get("networks", {}).values():
        require(not network.get("external"), "external networks require a separate recovery plan")
    service = config["services"]["blue-mail"]
    for mount in service.get("volumes", []):
        if mount.get("type") == "volume" and mount.get("target") == "/var/spool/postfix":
            # The Compose-managed spool volume is deliberately drained/verified
            # empty below instead of being archived; it must not make backups fail.
            spool = config.get("volumes", {}).get(mount.get("source"))
            require(isinstance(spool, dict) and not spool.get("external") and
                    spool.get("driver", "local") == "local" and not spool.get("driver_opts"),
                    "Postfix requires a Compose-managed local spool volume")
            continue
        require(mount.get("type") in ("bind", "tmpfs"),
                "volume/anonymous persistent volumes are unsupported; refusing an incomplete set")
    require(not service.get("devices") and not service.get("volumes_from"),
            "devices/volumes_from require a separate recovery plan")
    return service


# These workers run only against stopped source mounts or private restored files.
SQLITE_SNAPSHOT = r'''(
# Open only a private writable copy. A stopped DB may have committed pages in
# WAL or uncommitted pages that require a hot rollback journal. SHM is rebuilt.
cd "$2"
mkdir sqlite-work
cp "$1/blue-mail.db" sqlite-work/
for suffix in wal journal; do
 if test -f "$1/blue-mail.db-$suffix"; then
  cp "$1/blue-mail.db-$suffix" sqlite-work/
 fi
done
sqlite3 sqlite-work/blue-mail.db '.backup blue-mail.db'
# A standalone snapshot must not require writable SHM on the restore host.
test "$(sqlite3 blue-mail.db 'PRAGMA journal_mode=DELETE;')" = delete
rm -rf sqlite-work
chmod 600 blue-mail.db
test "$(sqlite3 blue-mail.db 'PRAGMA quick_check;')" = ok
test "$(sqlite3 blue-mail.db "SELECT count(*) FROM sqlite_master WHERE type='table';")" -gt 0
)
'''

REDIS_SNAPSHOT = r'''
cp -a "$1/redis" "$2/redis-work"
# A missing manifest starts a fresh store. Redis also repairs a torn final
# command by default, producing a valid RDB with the last write silently lost.
# Redis accepts a comments-only or history-only manifest as a fresh store.
# Check the private copy before Redis has a chance to create an empty AOF.
awk '$1 == "file" && $5 == "type" && ($6 == "b" || $6 == "i") { active = 1 }
     END { exit !active }' "$2/redis-work/appendonly/appendonly.aof.manifest"
socket="$2/redis.sock"
redis-server "$3" --dir "$2/redis-work" --port 0 --unixsocket "$socket" --daemonize no \
 --appendonly yes --appenddirname appendonly --appendfilename appendonly.aof --aof-load-truncated no \
 --logfile "$2/redis.log" --pidfile "$2/redis.pid" --dbfilename snapshot.rdb &
server=$!
cleanup() { kill "$server" 2>/dev/null || true; wait "$server" || true; }
trap cleanup EXIT
n=0
until test "$(redis-cli -s "$socket" ping 2>/dev/null)" = PONG; do
 kill -0 "$server" 2>/dev/null
 n=$((n+1)); test "$n" -lt 100; sleep .1
done
test "$(redis-cli -s "$socket" save)" = OK
redis-cli -s "$socket" --raw info keyspace > "$2/redis-keyspace.txt"
redis-cli -s "$socket" shutdown nosave
wait "$server"
trap - EXIT
redis-check-rdb "$2/redis-work/snapshot.rdb" >/dev/null
cp "$2/redis-work/snapshot.rdb" "$2/redis-dump.rdb"
chmod 600 "$2/redis-dump.rdb"
'''

SNAPSHOT_WORKER = r'''set -eu
umask 077
set -- /data /snapshot /etc/redis-blue-mail.conf
''' + SQLITE_SNAPSHOT + REDIS_SNAPSHOT

# Canonical per-value Redis digests avoid DUMP's hash/set serialization order.
# Only key names and fixed-size metadata cross RESP; large values stay in Redis.
REDIS_FINGERPRINT = r'''
import json
from pathlib import Path
import socket
import sys

with socket.create_connection(("127.0.0.1", 16379), timeout=10) as sock:
    stream = sock.makefile("rb")

    def response():
        line = stream.readline()
        if not line.endswith(b"\r\n"):
            raise RuntimeError("incomplete Redis response")
        kind, body = line[:1], line[1:-2]
        if kind == b"+":
            return body
        if kind == b":":
            return int(body)
        if kind == b"$":
            size = int(body)
            if size == -1:
                return None
            value = stream.read(size)
            if len(value) != size or stream.read(2) != b"\r\n":
                raise RuntimeError("incomplete Redis bulk response")
            return value
        if kind == b"*":
            return [response() for _ in range(int(body))]
        raise RuntimeError("unexpected Redis response")

    def send(commands):
        for args in commands:
            parts = [x if isinstance(x, bytes) else str(x).encode() for x in args]
            sock.sendall(b"*%d\r\n" % len(parts) + b"".join(
                b"$%d\r\n" % len(x) + x + b"\r\n" for x in parts))

    def call(*args):
        send([args])
        return response()

    state = {}
    databases = int(call("CONFIG", "GET", "databases")[1])
    for db in range(databases):
        call("SELECT", db)
        cursor = b"0"
        while True:
            cursor, keys = call("SCAN", cursor, "COUNT", 256)
            if keys:
                # EXEC freezes expiration checks across each TTL/digest pair.
                commands = [("MULTI",)]
                for key in keys:
                    commands.extend([("PEXPIRETIME", key), ("DEBUG", "DIGEST-VALUE", key)])
                commands.append(("EXEC",))
                send(commands)
                for _ in commands[:-1]:
                    response()  # OK / QUEUED
                values = response()
                for i, key in enumerate(keys):
                    expiry, digest = values[i * 2:i * 2 + 2]
                    if expiry != -2:  # Expired between SCAN and EXEC.
                        state[str(db) + ":" + key.hex()] = [digest[0].decode("ascii"), expiry]
            if cursor == b"0":
                break
    seconds, micros = call("TIME")
    now = int(seconds) * 1000 + int(micros) // 1000

path = Path("/restore/.expected")
if sys.argv[1] == "save":
    path.write_text(json.dumps(state))
else:
    expected = json.loads(path.read_text())
    if state.keys() - expected.keys():
        raise RuntimeError("unexpected Redis keys after AOF conversion")
    for key, value in expected.items():
        if key in state:
            if state[key] != value:
                raise RuntimeError("Redis value or absolute expiry changed")
        elif value[1] == -1 or value[1] > now:
            raise RuntimeError("Redis key disappeared before expiry")
'''

RESTORE_WORKER = r'''set -eu
umask 077
mkdir -p /data/redis
redis-check-rdb /restore/dump.rdb >/dev/null
cleanup() { redis-cli -p 16379 shutdown nosave >/dev/null 2>&1 || true; }
trap cleanup EXIT
start() {
 redis-server /etc/redis-blue-mail.conf --dir /restore --port 16379 --bind 127.0.0.1 --daemonize yes --logfile /restore/recovery.log --pidfile /restore/recovery.pid --appendonly "$1" --enable-debug-command yes
 n=0
 until test "$(redis-cli -p 16379 ping 2>/dev/null)" = PONG; do
  n=$((n+1)); test "$n" -lt 100; sleep .1
 done
}
fingerprint() {
 python3 - "$1" <<'PY'
''' + REDIS_FINGERPRINT + r'''
PY
}
# RDB must be loaded with AOF disabled. Starting with appendonly=yes ignores it.
start no
fingerprint save
# Enabling AOF starts the initial rewrite; wait for a complete manifest/base.
test "$(redis-cli -p 16379 config set appendonly yes)" = OK
n=0
while :; do
 info="$(redis-cli -p 16379 info persistence | tr -d '\r')"
 if printf '%s\n' "$info" | grep -q '^aof_rewrite_in_progress:0$' &&
    printf '%s\n' "$info" | grep -q '^aof_rewrite_scheduled:0$' &&
    printf '%s\n' "$info" | grep -q '^aof_last_bgrewrite_status:ok$'; then break; fi
 n=$((n+1)); test "$n" -lt 300; sleep .1
done
fingerprint check
redis-cli -p 16379 shutdown nosave
# Prove the next ordinary appendonly=yes start reads the surviving state,
# preserving every value and absolute expiry (naturally expired keys may vanish).
start yes
fingerprint check
redis-cli -p 16379 shutdown nosave
trap - EXIT
rm -f /restore/.expected /restore/recovery.pid /restore/recovery.log
'''


def check_free_space(destination, minimum_mib):
    available = shutil.disk_usage(destination).free
    if minimum_mib is not None:
        require(available >= minimum_mib * 1024 * 1024,
                f"insufficient free space at destination: {available} bytes available, {minimum_mib} MiB required")
    return available


def backup(app_dir=None, backup_dir=None, *, dry_run=False, as_json=False, min_free_mib=None, no_prune=False):
    require(not as_json or dry_run, "backup --json requires --dry-run")
    app = absolute(os.environ.get("APP_DIR", "/opt/blue-mail") if app_dir is None else app_dir)
    base = absolute(os.environ.get("BACKUP_DIR", "/root/blue-mail-backups") if backup_dir is None else backup_dir)
    keep = None
    if not no_prune:
        keep = int(os.environ.get("KEEP_DAYS", "14"))
        require(keep >= 1, "KEEP_DAYS must be at least 1")
    require(app.is_dir() and (app / ".env").is_file(), "APP_DIR/.env is required")
    require(not base.is_relative_to(app) and not app.is_relative_to(base),
            "BACKUP_DIR must be outside APP_DIR (no recursive backup roots)")
    # Lock the source before discovery, even across different backup roots.
    # Wait until all runtime dependencies are known before touching the output.
    with ExitStack() as locks:
        app_fd = locks.enter_context(directory_lock(app, fcntl.LOCK_EX, "another backup or install is running"))
        summary = backup_locked(app, app_fd, base, keep, locks, dry_run=dry_run, min_free_mib=min_free_mib)
    if as_json:
        print(json.dumps(summary))
    elif dry_run:
        report("backup dry run passed:", f"{summary['binds']} binds, {summary['runtime_files']} files",
               f"{summary['runtime_bytes']} bytes excluding SQLite/Redis snapshots",
               f"{summary['available_bytes']} bytes available at destination", separator=", ")
        print("Live checks only. No stop, snapshot, write or retention. Queue and free space can change.")


def lock_destination(base, locks, *, dry_run):
    absolute(base)
    if dry_run:
        # Check the existing filesystem without creating even a lock file.
        parent = next(p for p in (base, *base.parents) if p.exists())
        require(parent.is_dir() and os.access(parent, os.W_OK | os.X_OK),
                "backup destination must be a writable directory")
        if parent != base:
            return parent, None
    else:
        base.mkdir(parents=True, exist_ok=True, mode=0o700)
    fd = locks.enter_context(directory_lock(base, fcntl.LOCK_EX, "another backup is running"))
    require(not (base / "SHA256SUMS").exists() or not (base / "FORMAT").exists(),
            "BACKUP_DIR must be a root, not an individual recovery set")
    # Keep the file lock for interoperability with older cron scripts.
    flags = os.O_WRONLY | os.O_NOFOLLOW | os.O_NONBLOCK
    if not dry_run:
        flags |= os.O_CREAT
    try:
        lock_fd = os.open(".backup.lock", flags, 0o600, dir_fd=fd)
    except FileNotFoundError:
        if dry_run:
            return base, fd
        raise
    locks.callback(os.close, lock_fd)
    require(stat.S_ISREG(os.fstat(lock_fd).st_mode), "invalid destination lock file")
    try:
        fcntl.flock(lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        raise Failure("another backup is running") from None
    if not dry_run:
        os.fchmod(fd, 0o700)
    return base, fd


def fingerprint(meta):
    return meta.st_dev, meta.st_ino, meta.st_size, meta.st_mtime_ns, meta.st_ctime_ns


SQLITE_SIDECARS = ("blue-mail.db-wal", "blue-mail.db-journal", "blue-mail.db-shm")
REDIS_LAYOUT = {"dir": "/data/redis", "appendonly": "yes",
                "appenddirname": "appendonly", "appendfilename": "appendonly.aof"}


def check_redis_manifest(data):
    # Without a manifest Redis can initialize a new, empty AOF even if old
    # segments and an RDB are present. Check before downtime and after shutdown.
    redis = data / "redis"
    segments = redis / REDIS_LAYOUT["appenddirname"]
    manifest = segments / (REDIS_LAYOUT["appendfilename"] + ".manifest")
    for directory in (redis, segments):
        require(directory.is_dir() and not directory.is_symlink(), "Redis AOF directory is missing or invalid")
    try:
        meta = manifest.lstat()
    except FileNotFoundError:
        raise Failure("Redis AOF manifest is missing") from None
    require(stat.S_ISREG(meta.st_mode) and meta.st_size > 0, "Redis AOF manifest is empty or invalid")
    # Standard multipart AOF records may carry extra metadata (e.g. startoffset).
    # History is not replayed and the files may already have been unlinked.
    active = False
    with os.fdopen(os.open(manifest, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as stream:
        require(os.path.samestat(meta, os.fstat(stream.fileno())), "Redis AOF manifest changed")
        for line in stream:
            if line.startswith(b"#"):
                continue
            fields = line.split()
            require(len(fields) >= 6 and fields[0] == b"file" and fields[2] == b"seq" and
                    fields[3].isdigit() and fields[4] == b"type" and fields[5] in (b"b", b"i", b"h"),
                    "invalid Redis AOF manifest record")
            if fields[5] == b"h":
                continue
            name = fields[1]
            require(name not in (b".", b"..") and b"/" not in name and b"\x00" not in name,
                    "invalid Redis AOF segment name")
            try:
                segment = (segments / os.fsdecode(name)).lstat()
            except FileNotFoundError:
                raise Failure("Redis AOF segment is missing") from None
            require(stat.S_ISREG(segment.st_mode), "invalid Redis AOF segment type")
            active = True
    require(active, "Redis AOF manifest has no active segments")


def snapshot_inputs(data, *, sizes=None):
    # The archive substitutes snapshots for these sources, so its normal
    # per-entry checks never see writes to the DB, journals or nested Redis AOF.
    # Include the parent to detect sidecars created and removed during the copy.
    check_redis_manifest(data)
    sqlite_bytes = redis_bytes = 0
    result = {str(path): fingerprint(path.stat()) for path in (data, data / "redis")}
    for suffix in ("", "-wal", "-journal"):
        path = data / ("blue-mail.db" + suffix)
        try:
            meta = path.lstat()
        except FileNotFoundError:
            if suffix:
                continue
            raise
        require(stat.S_ISREG(meta.st_mode), "unexpected SQLite snapshot input type")
        sqlite_bytes += meta.st_size
        result[str(path)] = fingerprint(meta)
    pending = [data / "redis"]
    while pending:
        for child in pending.pop().iterdir():
            meta = child.lstat()
            result[str(child)] = fingerprint(meta)
            if stat.S_ISDIR(meta.st_mode):
                pending.append(child)
            else:
                require(stat.S_ISREG(meta.st_mode), "unexpected Redis snapshot input type")
                redis_bytes += meta.st_size
    if sizes is not None:
        sizes.update(sqlite_input_bytes=sqlite_bytes, redis_input_bytes=redis_bytes)
    return result


POSTFIX_QUEUES = ("active", "incoming", "deferred", "hold", "maildrop", "corrupt", "saved")
# Emit a constant marker, never queue names, message IDs or recipients.
CHECK_QUEUE = """set -eu
cd "$1"
shift
for queue do
    if [ -d "$queue" ]; then
        find "$queue" -type f -printf queued -quit
    fi
done
"""


NATIVE_DIRECTORIES = ("backups/work", "backups/artifacts", "backups/restore")


def runtime_exclusions(data, native_paths):
    redis_path = data + "/redis"
    sqlite_files = {data + "/" + name for name in ("blue-mail.db", *SQLITE_SIDECARS)}

    def skip(name):
        if name in sqlite_files:
            return True
        if name.startswith(redis_path + "/"):
            return True
        if any(name.startswith(p + "/") for p in native_paths):
            return True
        # Historical rollback databases are not runtime dependencies.
        if name.startswith(data + "/blue-mail.db.") or name.startswith(data + "/.blue-mail-backup-"):
            return True
        return False

    return skip


def check_archive_paths(paths, binds, data, native_paths):
    # A separately declared dependency can be inside a subtree intentionally
    # omitted from the archive. A checksum alone cannot detect that omission.
    skip = runtime_exclusions(data, native_paths)
    for path in paths:
        require(path == data + "/blue-mail.db" or not skip(path),
                "runtime dependency is excluded from the recovery archive")
    # These directories are present but their contents are discarded or
    # rebuilt. They cannot also hold the live Maildir or DKIM keys.
    for target in ("/var/mail/vhosts", "/var/lib/rspamd/dkim"):
        require(binds[target] not in native_paths and binds[target] != data + "/redis",
                "mail or DKIM files would be excluded from the recovery archive")


def check_app_data(service, configured, binds, kinds, data, native_paths):
    # The DB path is independent of the application data root. Its snapshot can
    # succeed even when attachments, certificates and other files are missing.
    root = PurePosixPath((configured or "").strip() or "/data")
    message = "BLUE_MAIL_DATA_DIR must use storage preserved by the recovery archive"
    require(root.is_absolute() and root.anchor == "/" and ".." not in root.parts, message)
    mounts = [(mount["type"], raw, PurePosixPath(target))
              for mount, raw, target in snapshot_mounts(service)]
    covering = [(kind, raw, target) for kind, raw, target in mounts if root.is_relative_to(target)]
    require(covering, message)
    kind, raw, parent = max(covering, key=lambda entry: len(entry[2].parts))
    require(kind == "bind" and raw in binds and kinds.get(raw) == "directory" and
            sum(target == parent for _, _, target in covering) == 1, message)
    archived = (PurePosixPath(binds[raw]) / root.relative_to(parent)).as_posix()
    skip = runtime_exclusions(data, native_paths)

    def preserved(path):
        return path not in native_paths and path != data + "/redis" and not skip(path)

    require(preserved(archived), message)
    for kind, raw, target in mounts:
        if target == root or not target.is_relative_to(root):
            continue
        # The separate snapshot checks already proved these canonical mounts.
        if target.as_posix() in ("/data/blue-mail.db", "/data/redis"):
            continue
        require(kind == "bind" and raw in binds and preserved(binds[raw]), message)


def runtime_entries(roots, base, data, native_paths):
    """Use identical path, type and exclusion rules for the live scan and cold archive."""
    seen = set()
    skip = runtime_exclusions(data, native_paths)

    def walk(path, name, ancestors=(), parent_fd=None):
        relpath(name)
        if name in seen or skip(name):
            return
        # A regular leaf in a pinned, checked directory cannot redirect us.
        # Avoid resolving the entire Maildir ancestry again for each message.
        meta = os.stat(path.name, dir_fd=parent_fd, follow_symlinks=False) if parent_fd is not None else None
        if meta is None or not stat.S_ISREG(meta.st_mode):
            resolved = path.resolve(strict=True)
            require(resolved not in ancestors, "symlink directory cycle in runtime files")
            require(not resolved.is_relative_to(base) and not base.is_relative_to(resolved),
                    "symlink enters backup output")
            meta = resolved.stat()
        require(stat.S_ISDIR(meta.st_mode) or stat.S_ISREG(meta.st_mode),
                "runtime tree contains a socket/device/FIFO; cannot make a complete set")
        require(stat.S_ISDIR(meta.st_mode) or not meta.st_mode & 0o7000,
                "setuid/setgid file mode is forbidden")
        seen.add(name)
        yield path, name, meta
        if stat.S_ISDIR(meta.st_mode) and name not in native_paths:
            fd = os.open(resolved, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            try:
                require(os.path.samestat(meta, os.fstat(fd)), "runtime directory changed during scan")
                parents = (*ancestors, resolved)
                for child in sorted(os.listdir(fd)):
                    yield from walk(path / child, name + "/" + child, parents, fd)
            finally:
                os.close(fd)

    for path, relative in sorted(roots.items(), key=lambda item: (len(Path(item[0]).parts), item[0])):
        yield from walk(Path(path), relative)


def backup_locked(app, app_fd, base, keep, locks, *, dry_run, min_free_mib=None):
    container = os.environ.get("CONTAINER", "blue-mail-blue-mail-1")
    source = inspect(container)
    # Compose can reuse a name while a backup is in progress. Bind every
    # subsequent operation (including failure cleanup) to this exact instance.
    container = source["Id"]

    def ready(state):
        return state["Running"] and not state.get("Paused") and not state.get("Restarting")

    def check_source():
        state = inspect(container)["State"]
        require(ready(state) and state["StartedAt"] == source["State"]["StartedAt"],
                "source changed during backup preflight")

    def check_stopped():
        state = inspect(container)["State"]
        require(not state["Running"] and not state.get("Restarting") and
                state["StartedAt"] == source["State"]["StartedAt"], "source restarted during backup")
        require(not state.get("OOMKilled") and state.get("ExitCode") in (0, 143),
                "source container did not stop cleanly; no consistent recovery set can be claimed")

    require(ready(source["State"]),
            "source container must be running and unpaused")
    source_image = json.loads(run(["docker", "image", "inspect", source["Image"]]))[0]
    stable_image_identity = image_identity(source_image)
    labels = source["Config"].get("Labels") or {}
    # Compose joins absolute config paths with commas. A comma in the project
    # directory or filename is literal unless another absolute path follows it.
    label = labels.get("com.docker.compose.project.config_files", "")
    files = [Path(p) for p in re.split(r",(?=/)", label)] if label else []
    if not files:
        files = [app / "docker-compose.yml"]
        if (app / "docker-compose.override.yml").exists():
            files.append(app / "docker-compose.override.yml")
    require(all(p.is_absolute() and p.is_file() for p in files), "compose source files are missing")
    # A deployment started with -p can differ from APP_DIR and the cron environment.
    compose = compose_command(app, files)
    project = labels.get("com.docker.compose.project")
    if project:
        compose.extend(["--project-name", project])
    render = compose + ["config", "--format", "json"]
    config = json.loads(run(render))
    service = check_config(config)
    live_env = dict(item.split("=", 1) for item in source["Config"].get("Env", []) if "=" in item)
    expected_env = service.get("environment", {})
    # Removed .env keys disappear from Compose output. On recreation they revert
    # to the image default (or absence), even when the live DB still needs them.
    # Docker inspect returns literal values for both the image and the container.
    image_env = (source_image.get("Config") or {}).get("Env") or []
    defaults = dict(item.split("=", 1) for item in image_env if "=" in item)
    inherited = (live_env.keys() | defaults.keys()) - expected_env.keys()
    # `compose config` serializes literal dollars as $$ so its output can be
    # parsed again. Compare in that representation; never mutate the recovery
    # config or collapse dollars in live values (real $ and $$ must stay distinct).
    # Unresolved/null entries remove the variable; an empty string is different.
    require(all((key not in live_env if value is None else
                 key in live_env and live_env[key].replace("$", "$$") == value)
                for key, value in expected_env.items()) and
            all(live_env.get(key) == defaults.get(key) for key in inherited if key.startswith("BLUE_MAIL_")),
            "compose environment differs from running container; recreate it before backup (keys must stay paired with the database)")
    check_snapshot_stores(live_env)  # includes defaults inherited from the image
    actual = {m["Destination"]: m for m in source["Mounts"]}
    mounts = []
    bind_paths = []
    roots = {}
    spool_name = spool_path = None

    def include(path):
        path = Path(os.path.abspath(path))
        require(path.exists(), "a runtime dependency is absent or has a broken symlink")
        for candidate in (path, path.resolve()):
            require(not candidate.is_relative_to(base) and not base.is_relative_to(candidate),
                    "runtime bind includes the shell backup root")
        if path.is_relative_to(app) and path != app:
            relative = path.relative_to(app).as_posix()
        else:
            require(path != app and path != Path("/"), "mounting APP_DIR or / is unsupported")
            relative = "_host/" + hashlib.sha256(str(path).encode()).hexdigest()[:16]
        relpath(relative)
        roots[str(path)] = relative
        return relative

    spool_target = "/var/spool/postfix"
    for mount in service.get("volumes", []):
        if mount["type"] == "volume":
            if mount.get("target") != spool_target:
                continue
            live = actual.pop(spool_target, None)
            expected_name = config["volumes"][mount["source"]].get("name", "")
            actual_name = str(live.get("Name", "")) if live else ""
            require(live and live["Type"] == "volume" and
                    (actual_name == expected_name if expected_name else actual_name.endswith("_postfix-spool")),
                    "compose and live Postfix spool volume differ; reconcile deployment before backing up")
            spool_name = actual_name
            if live.get("Source"):
                spool_path = Path(live["Source"])
            continue
        if mount["type"] != "bind":
            continue
        path = Path(literal_path(mount["source"]))
        destination = literal_path(mount["target"])
        live = actual.pop(destination, None)
        require(live and live["Type"] == "bind" and
                Path(live["Source"]).resolve() == path.resolve(),
                "compose and live bind mounts differ; reconcile deployment before backing up")
        relative = include(path)
        bind_paths.append(path)
        mounts.append({"target": destination, "path": relative,
                       "kind": "directory" if path.is_dir() else "file"})
    require(not actual, "unaccounted live mounts; refusing an incomplete set")
    mapping = {m["target"]: m["path"] for m in mounts}
    require("/data" in mapping and "/var/mail/vhosts" in mapping and
            "/var/lib/rspamd/dkim" in mapping, "required data/mail/DKIM bind mounts are missing")
    check_snapshot_mounts(service, mapping)
    require(Path(next(p for p, r in roots.items() if r == mapping["/data"])) == app / "data",
            "this recovery format requires APP_DIR/data mounted at /data")
    # Docker inspect keeps the original pathname after a host-side rename.
    # Compare the mounted inodes in one exec, including directory binds.
    bound = run(["docker", "exec", container, "stat", "-Lc", "%d:%i", "--",
                 *(m["target"] for m in mounts)]).splitlines()
    require(len(bound) == len(bind_paths), "incomplete bind inode check")

    def check_source_paths():
        # A replacement project may reuse every bind while the directory
        # locked against install/upgrade is no longer the one at APP_DIR.
        require(same_directory(app, app_fd), "APP_DIR changed during backup")
        for path, inode in zip(bind_paths, bound):
            meta = path.stat()
            kind = "directory" if stat.S_ISDIR(meta.st_mode) else "single-file"
            require(inode == f"{meta.st_dev}:{meta.st_ino}",
                    f"{kind} bind inode differs from host path; recreate the source container first")

    check_source_paths()
    require((app / "data/blue-mail.db").is_file() and (app / "data/redis").is_dir(),
            "SQLite/Redis runtime data is missing")
    # Only the standard embedded Redis layout/config is supported, fail closed otherwise.
    settings = run(["docker", "exec", container, "redis-cli", "--raw", "config", "get", *REDIS_LAYOUT]).splitlines()
    require(len(settings) == 2 * len(REDIS_LAYOUT) and dict(zip(settings[::2], settings[1::2])) == REDIS_LAYOUT,
            "requires the embedded Redis AOF layout under /data/redis")
    check_redis_manifest(app / "data")
    for file in [app / ".env", *files]:
        include(file)
    for name in ("docker-compose.override.yml", "docker-compose.override.yaml", "compose.override.yml", "compose.override.yaml"):
        if (app / name).exists():
            include(app / name)
    for category in ("configs", "secrets"):
        for entry in config.get(category, {}).values():
            require(not entry.get("external"), "external configs/secrets are unsupported")
            if "file" in entry:
                include(Path(literal_path(entry["file"])))
    # Required runtime files can also be present beside an older compose definition.
    for name in ("nginx", "certs", "dkim", "acme-webroot"):
        if (app / name).exists():
            include(app / name)
    native = [app / name for name in NATIVE_DIRECTORIES]
    # These are recreated EMPTY, including separately bind-mounted native directories.
    native_paths = {include(p) for p in native if p.exists()}
    data = mapping["/data"]
    check_archive_paths(roots.values(), mapping, data, native_paths)
    check_app_data(service, live_env.get("BLUE_MAIL_DATA_DIR"), mapping,
                   {m["target"]: m["kind"] for m in mounts}, data, native_paths)
    # Avoid downtime for a queue already known to block publication. The
    # stopped spool still needs its own check for mail accepted in between.
    queued = run(["docker", "exec", container, "sh", "-c", CHECK_QUEUE, "sh",
                  spool_target, *POSTFIX_QUEUES])
    require(not queued, "Postfix has queued mail; drain it before backup")
    if min_free_mib is not None and not dry_run:
        # Reject a full filesystem before creating the output root or lock file.
        check_free_space(next(p for p in (base, *base.parents) if p.exists()), min_free_mib)
    destination, base_fd = lock_destination(base, locks, dry_run=dry_run)
    redis_path = data + "/redis"
    # Include both the recorded paths and their referents. A second container
    # with a writable ancestor or nested bind can keep writing after stop.
    protected = {p for root in roots for p in (Path(root), Path(root).resolve())}
    if spool_path is not None:
        protected.update((spool_path, spool_path.resolve()))

    def check_other_writers():
        for mount in running_container_mounts(exclude=container):
            if mount.get("Type") == "tmpfs" or mount.get("RW") is False:
                continue
            path = Path(mount["Source"])
            require(not (spool_name and mount.get("Name") == spool_name) and
                    not any(paths_overlap(p, root) for p in (path, path.resolve()) for root in protected),
                    "another running container can write backup inputs; stop it before backing up")

    if dry_run:
        sizes = {}
        snapshot_inputs(app / "data", sizes=sizes)
        file_count = file_size = 0
        for path, _, meta in runtime_entries(roots, base, data, native_paths):
            if stat.S_ISREG(meta.st_mode):
                require(os.access(path, os.R_OK), "runtime file is not readable")
                file_count += 1
                file_size += meta.st_size
        require(config == json.loads(run(render)), "compose/environment changed during backup preflight")
        available = check_free_space(destination, min_free_mib)
        check_other_writers()
        check_source()
        check_source_paths()
        # A dry run may only have found a writable ancestor of a missing root.
        if base_fd is not None:
            require(same_directory(base, base_fd), "backup root changed during preflight")
        return {"status": "preflight-passed", "binds": len(mounts), "runtime_files": file_count,
                "runtime_bytes": file_size, **sizes, "available_bytes": available}
    stamp = dt.datetime.now().strftime("%Y%m%d-%H%M%S")
    target = base / stamp
    require(not target.exists(), "backup timestamp already exists; retry next second")
    require(same_directory(base, base_fd), "backup root changed before staging")
    partial, partial_fd = locks.enter_context(staging_directory(base, ".incomplete-"))

    def resume():
        run(["docker", "start", container])
        require(ready(inspect(container)["State"]), "source did not resume")

    stopped = False
    try:
        # Use the original inode for local I/O. Recheck the host pathname
        # immediately before and after handing it to a Docker process.
        local_root = Path(f"/proc/self/fd/{partial_fd}")
        snapshot = local_root / ".snapshot"
        snapshot.mkdir(mode=0o700)
        if min_free_mib is not None:
            check_free_space(partial_fd, min_free_mib)
        # A space query on remote storage can block. Check the source last
        # so we do not take over a service stopped by an operator meanwhile.
        check_other_writers()
        check_source()
        # The final Docker and disk checks can outlive a mount or directory swap.
        check_source_paths()
        require(same_directory(base, base_fd), "backup root changed before stop")
        require(same_directory(partial, partial_fd), "backup staging directory changed before stop")
        # Set flag first: a timed-out stop may nevertheless have stopped the container.
        stopped = True
        run(["docker", "stop", "--time", "120", container], timeout=150)
        check_other_writers()
        check_stopped()
        require(same_directory(partial, partial_fd), "backup staging directory changed")
        boundary_start = utc()
        check_source_paths()
        fingerprints = snapshot_inputs(app / "data")
        # Postfix's container-layer spool is not a host bind. Never silently lose
        # mail already accepted by SMTP but still queued outside maildir/SQLite.
        spool = snapshot / "postfix-spool"
        require(same_directory(partial, partial_fd), "backup staging directory changed")
        run(["docker", "cp", container + ":/var/spool/postfix", str(partial / ".snapshot/postfix-spool")])
        require(same_directory(partial, partial_fd), "backup staging directory changed")
        for queue in POSTFIX_QUEUES:
            require(not (spool / queue).exists() or
                    not any(p.is_file() for p in (spool / queue).rglob("*")),
                    "Postfix has queued mail in the container layer; resume/drain it before backup")
        shutil.rmtree(spool)
        # Close gzip before taking the digest. verify_locked still reads the completed
        # file independently before the recovery set can be published.
        with ExitStack() as archive:
            writer = ArchiveWriter(archive.enter_context((local_root / "runtime.tar.gz").open("xb")))
            tar = archive.enter_context(tarfile.open("runtime.tar.gz", "w:gz", fileobj=writer, dereference=True))
            for path, name, meta in runtime_entries(roots, base, data, native_paths):
                info = tarfile.TarInfo("root/" + name)
                info.mode, info.uid, info.gid, info.mtime = stat.S_IMODE(meta.st_mode), meta.st_uid, meta.st_gid, meta.st_mtime
                fingerprints.setdefault(str(path), fingerprint(meta))
                if stat.S_ISDIR(meta.st_mode):
                    info.type = tarfile.DIRTYPE
                    tar.addfile(info)
                else:
                    info.size = meta.st_size
                    # Maildir uses file mtime as INTERNALDATE. Avoid rounding via float.
                    info.pax_headers["mtime"] = format(Decimal(meta.st_mtime_ns).scaleb(-9), "f")
                    # A late FIFO replacement must not hang a stopped service.
                    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NONBLOCK), "rb") as stream:
                        require(fingerprint(meta) == fingerprint(os.fstat(stream.fileno())),
                                "runtime file changed before archiving")
                        tar.addfile(info, stream)
                    require(fingerprints[str(path)] == fingerprint(path.stat()),
                            "runtime file changed while archived; no recovery set was published")
            # All host files now have fingerprints. Take the database snapshots
            # inside that window so a concurrent mail/attachment replacement
            # cannot silently become the first version observed by add().
            require(same_directory(partial, partial_fd), "backup staging directory changed")
            worker(source["Image"], ["--volumes-from", container + ":ro", "--mount",
                                     worker_mount(partial / ".snapshot", "/snapshot")], SNAPSHOT_WORKER)
            require(same_directory(partial, partial_fd), "backup staging directory changed")
            shutil.rmtree(snapshot / "redis-work")
            for path, relative in ((snapshot / "blue-mail.db", data + "/blue-mail.db"),
                                   (snapshot / "redis-dump.rdb", redis_path + "/dump.rdb")):
                info = tar.gettarinfo(str(path), "root/" + relative)
                original = app / "data" / ("redis" if relative.endswith("dump.rdb") else "blue-mail.db")
                meta = original.stat()
                info.uid, info.gid, info.mode = meta.st_uid, meta.st_gid, 0o600
                with path.open("rb") as stream:
                    tar.addfile(info, stream)
        for path, before in fingerprints.items():
            require(before == fingerprint(Path(path).stat()),
                    "runtime file changed during backup; no recovery set was published")
        check_source_paths()
        check_stopped()
        # Config must not change across discovery and the stopped archive window.
        again = json.loads(run(render))
        require(config == again, "compose/environment changed during backup")
        require(same_directory(partial, partial_fd), "backup staging directory changed")
        manifest = {"format": 2, "created": utc(), "source_app_dir": str(app),
                    "image": source["Config"]["Image"], "image_id": source["Image"],
                    "image_identity": stable_image_identity,
                    "consistency": "cold: sole application container stopped before both snapshots and all archives",
                    "stopped_at": boundary_start, "archive_finished_at": utc(),
                    "mounts": mounts, "paths": roots, "data_path": data,
                    "redis_path": redis_path, "native_empty_paths": sorted(native_paths),
                    "excluded": ["live SQLite WAL/SHM/rollback journal", "live Redis AOF (replaced by consistent RDB)",
                                 "historical blue-mail.db.* rollback files", "native backup work/artifacts/restore contents"],
                    "redis_snapshot_keyspace": (snapshot / "redis-keyspace.txt").read_text()}
        dump(local_root / "manifest.json", manifest)
        # Preserve an image-inherited root for offline verification and restore.
        if "BLUE_MAIL_DATA_DIR" not in expected_env and live_env.get("BLUE_MAIL_DATA_DIR"):
            service.setdefault("environment", {})["BLUE_MAIL_DATA_DIR"] = live_env["BLUE_MAIL_DATA_DIR"].replace("$", "$$")
        dump(local_root / "compose.json", config)
        (local_root / "FORMAT").write_bytes(FORMAT)
        shutil.copyfile(Path(__file__), local_root / "blue-mail-backup.py")
        for command in ("backup", "restore"):
            (local_root / f"blue-mail-{command}.sh").write_text(WRAPPER % command)
        shutil.rmtree(snapshot)
        for file in local_root.iterdir():
            file.chmod(0o600)
        digests = {name: sha(local_root / name) for name in PAYLOAD if name != "runtime.tar.gz"}
        digests["runtime.tar.gz"] = writer.digest.hexdigest()
        (local_root / "SHA256SUMS").write_text("".join(f"{digests[n]}  {n}\n" for n in sorted(PAYLOAD)))
        (local_root / "SHA256SUMS").chmod(0o600)
        require(same_directory(partial, partial_fd), "backup staging directory changed")
        _, check_set = verify_locked(partial, partial_fd)
        # A long checksum pass can span a complete start/exit cycle.
        check_other_writers()
        check_stopped()
        resume()
        stopped = False
        check_set()
        check_source_paths()
        require(same_directory(base, base_fd), "backup root changed before publication")
        try:
            rename_noreplace(base_fd, partial.name, target.name)
        except FileExistsError:
            raise Failure("backup timestamp already exists; retry next second") from None
        check_set(published=target)
        if keep is not None:
            prune_expired(base, base_fd, target, app, keep, check_set)
        check_set()
        report("backup done:", "cold snapshot, SHA256 verified, source resumed", path=target)
    finally:
        if stopped:
            resume()


def prune_expired(base, base_fd, target, app, keep, check_set):
    # Delete only verified sets of our own format, never unrelated date-named directories.
    cutoff = time.time() - keep * 86400
    for candidate in base.iterdir():
        if candidate == target or not SET_NAME.fullmatch(candidate.name):
            continue
        with ExitStack() as retention:
            try:
                fd = retention.enter_context(directory_lock(candidate, fcntl.LOCK_EX))
                if os.fstat(fd).st_mtime >= cutoff:
                    continue
                # Cron jobs sharing a destination can have different KEEP_DAYS.
                _, check_expired = verify_locked(candidate, fd, expected_source=str(app))
            except (Failure, OSError, ValueError):
                continue
            # Hashing an old archive can take minutes. Never sacrifice it if
            # the replacement disappeared or changed during that window.
            check_set()
            check_expired()
            # A path-based rmtree could recursively delete a replacement
            # which arrived after verification. Claim the name first, then
            # check the inode and payload actually moved before unlinking.
            retired = base / (".pruning-" + uuid.uuid4().hex)
            rename_noreplace(base_fd, candidate.name, retired.name)
            try:
                check_expired(published=retired)
                check_set()
            except (Failure, OSError, Interrupted):
                try:
                    rename_noreplace(base_fd, retired.name, candidate.name)
                except OSError:
                    raise Failure("retention interrupted; inspect the preserved .pruning-* entry") from None
                raise
            # Only verified flat recovery sets are eligible for retention.
            # Never descend into a newly created directory or follow a link.
            for name in PAYLOAD | {"SHA256SUMS"}:
                os.unlink(name, dir_fd=fd)
            require(same_directory(retired, fd), "retired recovery directory changed")
            os.rmdir(retired.name, dir_fd=base_fd)


def verify(backup_dir):
    with directory_lock(backup_dir, fcntl.LOCK_SH) as fd:
        manifest, _ = verify_locked(backup_dir, fd)
        return manifest


def read_index_locked(backup_dir, fd):
    """Check the file inventory and manifest digest without reading the archive."""
    # flock protects the directory inode, not its name or edits made by a
    # non-cooperating writer. Keep the verified generation through its last use.
    directory = fingerprint(os.fstat(fd))
    before = {}
    require({p.name for p in backup_dir.iterdir()} == PAYLOAD | {"SHA256SUMS"}, "unexpected/missing recovery set files")
    for name in PAYLOAD | {"SHA256SUMS"}:
        p = backup_dir / name
        meta = p.lstat()
        require(stat.S_ISREG(meta.st_mode), "backup components must be regular files")
        before[name] = fingerprint(meta)

    def check_set(*, published=None):
        nonlocal backup_dir, directory
        message = "recovery set changed during operation"
        try:
            if published is not None:
                # Rename changes the directory ctime only. Carry the original
                # inode and every component fingerprint across publication.
                moved = fingerprint(published.lstat())
                require(moved[:-1] == directory[:-1] and same_directory(published, fd), message)
                backup_dir, directory = published, moved
            require(fingerprint(backup_dir.lstat()) == directory and
                    all(fingerprint((backup_dir / name).lstat()) == original for name, original in before.items()),
                    message)
        except FileNotFoundError:
            raise Failure(message) from None

    check_set()
    require((backup_dir / "FORMAT").read_bytes() == FORMAT, "unsupported backup format (old sets cannot be safely auto-restored)")
    lines = (backup_dir / "SHA256SUMS").read_text().splitlines()
    found = {}
    for line in lines:
        match = re.fullmatch(r"([0-9a-f]{64})  ([A-Za-z0-9_.-]+)", line)
        if match is None:
            raise Failure("invalid SHA256SUMS format")
        digest, name = match.groups()
        require(name in PAYLOAD and name not in found, "unexpected/duplicate checksum name")
        found[name] = digest
    require(set(found) == PAYLOAD, "incomplete checksum list")
    # A shared destination may hold years of another installation's archives.
    # Reject those before reading gigabytes. Deletion still requires every hash.
    raw = (backup_dir / "manifest.json").read_bytes()
    require(hashlib.sha256(raw).hexdigest() == found.pop("manifest.json"), "SHA256 mismatch; restore refused")
    manifest = json.loads(raw)
    require(isinstance(manifest, dict) and manifest.get("format") == 2, "invalid manifest version")
    return manifest, found, check_set


def read_expected_index(backup_dir, fd, *, expected_source=None, normalize_source=False):
    manifest, found, check_set = read_index_locked(backup_dir, fd)
    if expected_source is not None:
        origin = manifest.get("source_app_dir")
        # Keep retention's exact ownership check. User-selected sets should
        # match the same spelling variants as the offline inventory.
        if normalize_source and isinstance(origin, str):
            origin = original_source(origin)
        require(origin == expected_source, "different backup source")
    return manifest, found, check_set


def verify_locked(backup_dir, fd, *, expected_source=None, normalize_source=False):
    manifest, found, check_set = read_expected_index(backup_dir, fd, expected_source=expected_source,
                                                     normalize_source=normalize_source)
    verify_payload(backup_dir, found, check_set)
    return manifest, check_set


def verify_payload(backup_dir, found, check_set, *, skip_archive=False):
    for name, digest in found.items():
        if skip_archive and name == "runtime.tar.gz":
            continue
        require(sha(backup_dir / name) == digest, "SHA256 mismatch; restore refused")
    check_set()


def original_source(value):
    # The source may refer to another machine. Never resolve it locally.
    path = Path(value)
    require(path.is_absolute() and ".." not in path.parts, "original APP_DIR must be absolute")
    return str(Path("/", *path.parts[1:]))


def source_filters(source):
    filters = {}
    if source is not None:
        values = [source] if isinstance(source, (str, Path)) else source
        for index, value in enumerate(values, 1):
            filters.setdefault(original_source(value), index)
    return filters


def inventory(base, source, *, deep):
    """List published timestamps only. Never trust unknown fields for display."""
    filters = source if isinstance(source, dict) else source_filters(source)
    require(base.is_dir(), "backup root must be an existing directory")
    # Keep the root inode open without locking out snapshot publication. Set
    # locks and the second scan still account for concurrent retention.
    base_fd = os.open(base, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        require(same_directory(base, base_fd), "backup root changed during inventory")
        entries = scan_inventory(base, base_fd, filters, deep=deep)
        require(same_directory(base, base_fd), "backup root changed during inventory")
        return entries
    finally:
        os.close(base_fd)


def scan_inventory(base, base_fd, filters, *, deep):
    names = set(os.listdir(base_fd))
    require(not {"FORMAT", "SHA256SUMS"} <= names,
            "list requires the backup root, not an individual recovery set")
    rows, checks = {}, {}
    candidates = {base / name for name in names if SET_NAME.fullmatch(name)}
    for candidate in sorted(candidates, reverse=True):
        failure_status = "invalid"
        try:
            with directory_lock(candidate, fcntl.LOCK_SH) as fd:
                manifest, found, check_set = read_index_locked(candidate, fd)
                origin = manifest.get("source_app_dir")
                require(isinstance(origin, str) and "\0" not in origin, "invalid source")
                origin = original_source(origin)
                created = dt.datetime.fromisoformat(manifest["created"])
                require(created.tzinfo is not None, "missing creation timezone")
                created = created.astimezone(dt.timezone.utc).isoformat()
                size = (candidate / "runtime.tar.gz").lstat().st_size
                check_set()
                if filters and origin not in filters:
                    if deep:
                        checks[candidate] = check_set
                    continue
                row = {"status": "metadata-only", "created": created, "archive_bytes": size}
                if len(filters) > 1:
                    row["source_index"] = filters[origin]
                if deep:
                    failure_status = "bad-checksum"
                    verify_payload(candidate, found, check_set, skip_archive=True)
                    failure_status = "bad-archive"
                    count, unpacked = archive_stats(candidate, manifest, check_set, found["runtime.tar.gz"])
                    row.update(status="verified", files=count, unpacked_bytes=unpacked)
                    checks[candidate] = check_set
        except Busy:
            row = {"status": "busy"}
        except BadArchiveChecksum:
            row = {"status": "bad-checksum"}
        except RECOVERY_READ_ERRORS:
            # Unknown ownership cannot be filtered out. Never print exception
            # details or unchecked fields from a private recovery set.
            row = {"status": failure_status}
        # Keep the origin internal. Paths and Compose data must stay out of cron output.
        rows[candidate] = (origin if row["status"] == "verified" else None, {"set": candidate.name, **row})
    if deep:
        # Retention can remove an earlier set while later archives are streaming.
        # Recheck even filtered manifests, without holding N locks or rehashing data.
        for path, check in checks.items():
            try:
                with directory_lock(path, fcntl.LOCK_SH):
                    check()
            except (Failure, OSError):
                rows[path] = (None, {"set": path.name, "status": "changed"})
        for name in os.listdir(base_fd):
            if SET_NAME.fullmatch(name) and (path := base / name) not in candidates:
                rows[path] = (None, {"set": name, "status": "changed"})
    return [rows[path] for path in sorted(rows, reverse=True)]


def print_inventory(rows, *, deep, show_age):
    # Cron and redirected output retain the original widths and exact byte counts.
    terminal = styled_terminal(sys.stdout)
    columns = [("set", "Set", 15), ("status", "Status", 13), ("archive_bytes", "Archive bytes", 13)]
    if any("source_index" in row for row in rows):
        columns.insert(1, ("source_index", "Source #", 8))
    if deep:
        columns.extend([("unpacked_bytes", "Unpacked bytes", 14), ("files", "Files", 8)])
    if show_age:
        columns.append(("freshness", "Age", 6))
    columns.append(("created", "Created (UTC)", 0))
    numeric = {"archive_bytes", "unpacked_bytes", "files", "source_index"}

    def value(row, key):
        item = row.get(key, "-")
        if terminal and key == "created":
            return item.replace("+00:00", "Z")
        return f"{item:,}" if terminal and key in numeric and key in row else str(item)

    def highlight(key, text):
        if terminal and key in ("status", "freshness") and text != "-":
            color = {"verified": 32, "recent": 32, "metadata-only": 36, "busy": 33, "old": 33}
            return f"\033[1;{color.get(text, 31)}m{text}\033[0m"
        return text

    def compact(row, width, number_width, inline):
        # Keep the result next to its set name even when the detail columns wrap.
        heading = f"\033[1m{row['set']}\033[0m"
        keys = [key for key in ("status", "freshness") if key in row]
        length = sum(2 + len(row[key]) for key in keys)
        gap = "  " if length + len(row["set"]) <= width else "\n  "
        between = "  " if length <= width else "\n  "
        print(heading + gap + between.join(highlight(k, row[k]) for k in keys))
        details = [(label, value(row, key)) for key, label, _ in columns if key in numeric and key in row]
        if inline and details:
            print("  " + "    ".join(f"{label}  {text}" for label, text in details))
        else:
            for label, text in details:
                if 18 + number_width <= width:
                    print(f"  {label:14}  {text:>{number_width}}")
                elif len(label) + len(text) + 4 <= width:
                    print(f"  {label}  {text}")
                else:
                    print(f"  {label}")
                    print(text.rjust(min(width, len(text) + 4)))
        if "created" in row:
            stamp = value(row, "created")
            if len(stamp) + 18 <= width:
                print(f"  Created (UTC)   {stamp}")
            else:
                print("  Created (UTC)")
                # Keep ISO timestamps copyable whenever the whole line fits.
                for part in stamp.split("T") if len(stamp) > width else (stamp,):
                    print(part.rjust(min(width, len(part) + 2)))
        print()

    if terminal:
        width = shutil.get_terminal_size().columns
        # Measure printable characters before adding ANSI escapes. A large archive
        # or fractional timestamp must not push the following rows out of alignment.
        widths = {key: max(len(value(row, key)) for row in rows) for key, _, _ in columns}
        columns = [(key, label, max(len(label), widths[key])) for key, label, _ in columns]
        if sum(size for _, _, size in columns) + 2 * (len(columns) - 1) > width:
            # Use one layout for all sets so small and large backups line up.
            fields = [(label, widths[key]) for key, label, _ in columns if key in numeric]
            number_width = max(size for _, size in fields)
            inline = sum(len(label) + 2 + size for label, size in fields) + 4 * (len(fields) - 1) + 2 <= width
            for row in rows:
                compact(row, width, number_width, inline)
            return

    def line(row=None):
        cells = []
        for key, label, size in columns:
            text = label.upper() if row is None else value(row, key)
            if key in numeric:
                cells.append(text.rjust(size))
            else:
                cell = text if row is None else highlight(key, text)
                cells.append(cell + " " * (size - len(text)))
        return "  ".join(cells).rstrip()

    print(f"\033[1m{line()}\033[0m" if terminal else line())
    for row in rows:
        print(line(row))


def check_points(entries, max_age_hours):
    """Count unique UTC instants per source, even when sets were copied or renamed."""
    now = dt.datetime.now(dt.timezone.utc)
    points = {}
    future = False
    for origin, row in entries:
        if origin is None:
            continue
        created = dt.datetime.fromisoformat(row["created"])
        age = (now - created).total_seconds()
        if age < 0:
            future = True
            freshness = "future"
        elif max_age_hours is not None and age > max_age_hours * 3600:
            freshness = "old"
        else:
            freshness = "recent"
            points.setdefault(origin, set()).add(created)
        if max_age_hours is not None:
            row["freshness"] = freshness
    return points, future


def list_sets(base, source, *, as_json, deep, max_age_hours, min_points=None):
    filters = source_filters(source)
    entries = inventory(base, filters, deep=deep)
    rows = [row for _, row in entries]
    check_history = max_age_hours is not None or min_points is not None
    if check_history:
        points, future = check_points(entries, max_age_hours)
    if as_json:
        print(json.dumps(rows))
    elif not rows:
        print("No matching recovery sets.")
    else:
        print_inventory(rows, deep=deep, show_age=max_age_hours is not None)
        if deep:
            hint = "Offline SHA256 and archive checks only. Use restore --dry-run to test Docker, SQLite and Redis."
        else:
            hint = "Metadata only. Run verify --backup-dir ROOT/SET --deep before recovery."
        print(textwrap.fill(hint, width=shutil.get_terminal_size().columns, break_on_hyphens=False)
              if styled_terminal(sys.stdout) else hint)
    if deep:
        require(rows, "no matching recovery sets")
        failed = sum(row["status"] != "verified" for row in rows)
        require(not failed, f"{failed} of {len(rows)} recovery sets could not be verified")
        sources = {origin for origin, _ in entries}
        # Report argument positions so cron logs identify a missing deployment
        # without exposing any original application paths.
        missing = [f"#{index}" for origin, index in filters.items() if origin not in sources]
        require(not missing, "no matching recovery sets for --app-dir " + ", ".join(missing))
        if check_history:
            require(not future, "recovery set creation time is in the future; check host clocks")
            required = min_points or 1
            short = {origin for origin in sources if len(points.get(origin, ())) < required}
            if short:
                window = f" within {max_age_hours} hours" if max_age_hours is not None else ""
                reason = "missing a verified set" if required == 1 else f"below {required} distinct verified points"
                positions = [f"#{index}" for origin, index in filters.items() if origin in short]
                detail = " (--app-dir " + ", ".join(positions) + ")" if positions else ""
                raise Failure(f"{len(short)} backup source(s) {reason}{window}{detail}")


def restore(backup_dir, app, *, dry_run=False, expected_source=None, as_json=False, min_free_mib=None):
    require(not as_json or dry_run, "restore --json requires --dry-run")
    # Retention must not remove a verified set while restore still needs its files.
    with directory_lock(backup_dir, fcntl.LOCK_SH) as fd, ExitStack() as locks:
        manifest, check_set = verify_locked(backup_dir, fd, expected_source=expected_source, normalize_source=True)
        app = restore_app_path(backup_dir, app)
        dest_fd = None
        if app.exists():
            require(app.is_dir(), "APP_DIR must be a directory")
            dest_fd = locks.enter_context(directory_lock(app, fcntl.LOCK_EX))
            require(not any(app.iterdir()),
                    "APP_DIR must be absent or empty; stop containers and move the old directory aside first")
        summary = restore_locked(backup_dir, app, manifest, dest_fd, check_set,
                                 dry_run=dry_run, min_free_mib=min_free_mib)
    # Only report success once the private copy is gone.
    if as_json:
        print(json.dumps(summary))
    elif dry_run:
        report("restore dry run passed:", "SHA256, Compose, SQLite integrity and Redis RDB to AOF restart verified.")
        print("Staging removed. No application directory published or mail service started.")


def restore_app_path(backup_dir, app):
    app = absolute(app)
    require(len(app.parts) >= 3, "APP_DIR must be a specific application directory")
    source = backup_dir.resolve()
    require(not source.is_relative_to(app) and not app.is_relative_to(source),
            "backup and APP_DIR must be outside each other")
    return app


def restore_parent(app):
    # Staging is a sibling of APP_DIR, even for an existing empty target.
    parent = next(p for p in app.parents if p.exists())
    require(parent.is_dir(), "restore staging parent must be a directory")
    return parent


def check_restore_target(app, dest_fd):
    absolute(app)
    if dest_fd is None:
        require(not app.exists(), "APP_DIR changed during restore")
    else:
        require(app.exists() and os.path.samestat(os.fstat(dest_fd), app.lstat()) and not any(app.iterdir()),
                "APP_DIR changed during restore")


def publish_restore(staging, staging_fd, app, dest_fd):
    check_restore_target(app, dest_fd)
    require(same_directory(staging, staging_fd), "restore staging directory changed")
    if dest_fd is not None:
        # Keep the existing empty directory locked until atomic replacement.
        # POSIX rename refuses to overwrite a nonempty directory.
        staging.rename(app)
    else:
        # The staging inode already holds the install lock. Publish it with
        # no intermediate empty APP_DIR another process could take over.
        parent_fd = os.open("..", os.O_RDONLY | os.O_DIRECTORY, dir_fd=staging_fd)
        try:
            require(same_directory(app.parent, parent_fd), "restore parent directory changed")
            rename_noreplace(parent_fd, staging.name, app.name)
        except FileExistsError:
            raise Failure("APP_DIR changed during restore") from None
        finally:
            os.close(parent_fd)
    require(same_directory(app, staging_fd), "APP_DIR changed during restore publication")


def running_container_mounts(*, exclude=None):
    # Bound command-line size and omit unrelated container environments.
    # Require exactly one mount list for every ID before accepting a batch.
    ids = [cid for cid in run(["docker", "ps", "-q", "--no-trunc"]).splitlines() if cid != exclude]
    for offset in range(0, len(ids), 128):
        batch = ids[offset:offset + 128]
        rows = run(["docker", "inspect", "--type", "container", "--format",
                    "{{.Id}} {{json .Mounts}}", *batch]).splitlines()
        pending = set(batch)
        for row in rows:
            cid, _, raw = row.partition(" ")
            require(cid in pending, "unexpected container in mount check")
            pending.remove(cid)
            mounts = json.loads(raw)
            require(isinstance(mounts, list), "invalid container mount list")
            yield from mounts
        require(not pending, "incomplete container mount check")


def paths_overlap(first, second):
    return first.is_relative_to(second) or second.is_relative_to(first)


def require_unmounted(app):
    for mount in running_container_mounts():
        if mount.get("Type") == "tmpfs":
            continue
        source = Path(mount["Source"])
        require(not any(paths_overlap(path, app) for path in (source, source.resolve())),
                "a running container uses APP_DIR; stop it before restore")


def check_restore_runtime(app, image, image_id):
    # Docker does not participate in the installer lock. A container can
    # attach the target, and a pull can move the reference Compose starts by.
    require_unmounted(app)
    current = json.loads(run(["docker", "image", "inspect", image]))
    require(len(current) == 1 and current[0]["Id"] == image_id, "image changed during restore")


def recovery_layout(backup_dir, manifest):
    """Match the portable dependency map against resolved Compose without invoking Docker."""
    config = json.loads((backup_dir / "compose.json").read_text())
    service = check_config(config)
    env = service.get("environment", {})
    check_snapshot_stores(env)
    data = relpath(manifest["data_path"])
    require(relpath(manifest["redis_path"]) == data + "/redis", "invalid Redis snapshot path")
    paths = manifest["paths"]
    for original, relative in paths.items():
        relpath(relative)
        require(Path(original).is_absolute(), "invalid original dependency path")
    binds = {}
    for volume in service.get("volumes", []):
        if volume["type"] == "bind":
            target = literal_path(volume["target"])
            source = literal_path(volume["source"])
            require(source in paths and target not in binds, "unmapped or duplicate runtime bind")
            binds[target] = paths[source]
    for category in ("configs", "secrets"):
        for entry in config.get(category, {}).values():
            require(not entry.get("external"), "external configs/secrets are unsupported")
            if "file" in entry:
                require(literal_path(entry["file"]) in paths, "unmapped runtime path")
    require(binds.get("/data") == data and "/var/mail/vhosts" in binds and "/var/lib/rspamd/dkim" in binds,
            "required data/mail/DKIM bind mounts are missing")
    check_snapshot_mounts(service, binds)
    native_paths = set(NATIVE_DIRECTORIES).intersection(paths.values())
    check_archive_paths(paths.values(), binds, data, native_paths)
    check_app_data(service, literal_path(env.get("BLUE_MAIL_DATA_DIR") or ""), binds,
                   {m["target"]: m["kind"] for m in manifest["mounts"]}, data, native_paths)
    for mount in manifest["mounts"]:
        require(mount["kind"] in ("file", "directory"), "invalid mount type")
        require(binds.pop(mount["target"], None) == relpath(mount["path"]),
                "manifest and Compose bind paths differ")
    require(not binds, "manifest is missing Compose binds")
    return config


class RecoveryTarInfo(tarfile.TarInfo):
    @classmethod
    def fromtarfile(cls, tar):
        try:
            return super().fromtarfile(tar)
        except tarfile.EOFHeaderError:
            # tarfile already consumed the first zero block. A complete tar
            # ends with two, independently of the gzip integrity check.
            require(tar.fileobj.read(tarfile.BLOCKSIZE) == bytes(tarfile.BLOCKSIZE),
                    "incomplete tar end marker")
            raise
        except tarfile.HeaderError:
            # TarFile.next can otherwise treat a bad header after a valid
            # member as the end of the archive and silently omit later data.
            raise Failure("invalid or missing tar header") from None


def checked_members(tar, manifest):
    """Validate headers and the complete recovery layout before creating any output."""
    members = tar.getmembers()
    # Drain any record padding so gzip checks its trailer even when the end
    # marker ends exactly at a buffer boundary.
    while chunk := tar.fileobj.read(1024 * 1024):
        require(not chunk.strip(b"\0"), "unexpected content after archive end")
    data, redis = manifest["data_path"], manifest["redis_path"]
    sidecars = {data + "/" + name for name in SQLITE_SIDECARS}
    kinds = {}
    for member in members:
        require(member.name.startswith("root/"), "archive entry outside recovery root")
        name = relpath(member.name[5:])
        require(name not in kinds, "duplicate archive entry")
        require(name not in sidecars, "unexpected SQLite sidecar beside standalone snapshot")
        require(member.isdir() or member.isfile(), "archive links/devices are forbidden")
        require(member.isdir() or not member.mode & 0o7000, "setuid/setgid file mode is forbidden")
        require(member.size >= 0 and (member.isfile() or member.size == 0), "invalid archive size")
        require(not name.startswith(redis + "/") or name == redis + "/dump.rdb",
                "unexpected Redis files in archive")
        kinds[name] = "directory" if member.isdir() else "file"
    for name in kinds:
        parent = name.rpartition("/")[0]
        while parent:
            require(kinds.get(parent) != "file", "archive file used as a directory")
            parent = parent.rpartition("/")[0]
    require(kinds.get(redis) == "directory" and
            all(kinds.get(path) == "file" for path in (data + "/blue-mail.db", redis + "/dump.rdb", ".env")),
            "missing database/Redis/environment snapshot")
    for mount in manifest["mounts"]:
        require(kinds.get(mount["path"]) == mount["kind"], "archive bind source missing or type mismatch")
    require(all(path in kinds for path in manifest["paths"].values()), "missing archived runtime dependency")
    return members


def archive_stats(backup_dir, manifest, check_set, digest):
    with (backup_dir / "runtime.tar.gz").open("rb") as raw:
        reader = ArchiveReader(raw)
        try:
            recovery_layout(backup_dir, manifest)
            # gzip.GzipFile validates the trailer. tarfile's streaming gzip
            # implementation does not, so give tarfile the decoded stream.
            with gzip.GzipFile(fileobj=reader, mode="rb") as decoded, \
                    tarfile.open(fileobj=decoded, mode="r:", tarinfo=RecoveryTarInfo) as tar:
                members = checked_members(tar, manifest)
                count = size = 0
                for member in members:
                    if member.isfile():
                        file_mtime_ns(member)
                        count += 1
                        size += member.size
        except RECOVERY_READ_ERRORS:
            reader.verify(digest)
            raise
        reader.verify(digest)
    check_set()
    return count, size


def verify_archive(backup_dir, *, deep=True, as_json=False, expected_source=None, space_for=None):
    require(space_for is None or deep, "--space-for requires verify --deep")
    target = restore_app_path(backup_dir, space_for) if space_for is not None else None
    with directory_lock(backup_dir, fcntl.LOCK_SH) as fd:
        manifest, found, check_set = read_expected_index(backup_dir, fd, expected_source=expected_source,
                                                         normalize_source=True)
        verify_payload(backup_dir, found, check_set, skip_archive=deep)
        if deep:
            count, size = archive_stats(backup_dir, manifest, check_set, found["runtime.tar.gz"])
        available = None if target is None else check_free_space(restore_parent(absolute(target)), None)
        if as_json:
            # Even a trusted set may have a private directory name. Only report
            # measured values, never the manifest or filesystem path.
            result = {"status": "checksum-only", "archive_bytes": (backup_dir / "runtime.tar.gz").lstat().st_size}
            if deep:
                result.update(status="verified", files=count, unpacked_bytes=size)
            if available is not None:
                result.update(available_bytes=available, space_ok=available >= size)
            check_set()
            print(json.dumps(result))
        elif not deep:
            report("recovery set:", "all SHA256 verified")
        else:
            check_set()
            report("recovery set:", "all SHA256 and archive structure verified",
                   f"{count} files, {size} unpacked bytes", separator=", ")
            if available is not None:
                report("restore space:", f"{available} bytes available at restore staging filesystem",
                       "Unpacked size excludes filesystem overhead and Redis reconstruction.")
            print("Offline check only. Use restore --dry-run to test Docker, SQLite and Redis.")
        if available is not None:
            require(available >= size, "insufficient free space for uncompressed recovery files")


def restore_locked(backup_dir, app, manifest, dest_fd, check_set, *, dry_run, min_free_mib=None):
    if min_free_mib is not None:
        check_free_space(restore_parent(app), min_free_mib)
    require_unmounted(app)
    check_set()
    config = recovery_layout(backup_dir, manifest)
    service = config["services"]["blue-mail"]
    image_id = recovery_image(manifest)
    check_set()
    data, redis_path = manifest["data_path"], manifest["redis_path"]
    with tarfile.open(backup_dir / "runtime.tar.gz", "r:gz", tarinfo=RecoveryTarInfo) as tar:
        members = checked_members(tar, manifest)
        check_set()
        if dry_run:
            # Exercise the destination filesystem without leaving missing parents behind.
            parent = restore_parent(app)
        else:
            parent = app.parent
            parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        with staging_directory(parent, ".blue-mail-restore-") as (staging, staging_fd):
            if min_free_mib is not None:
                check_free_space(staging_fd, min_free_mib)
            # Keep host writes on the locked inode even if the staging name
            # changes during extraction. Compose and Docker run in separate
            # processes and must still receive checked host paths.
            local_root = Path(f"/proc/self/fd/{staging_fd}")
            require(same_directory(staging, staging_fd), "restore staging directory changed")
            # Extract manually: no tar symlink following, no absolute names, no overwrite.
            directories = []
            count = unpacked = 0
            for member in members:
                out = local_root / member.name[5:]
                out.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
                if member.isdir():
                    out.mkdir(exist_ok=True, mode=0o700)
                    directories.append((out, member))
                else:
                    content = tar.extractfile(member)
                    require(content is not None, "archive file content is absent")
                    assert content is not None
                    with out.open("xb") as stream, content:
                        shutil.copyfileobj(content, stream)
                        stream.flush()
                        fd = stream.fileno()
                        os.utime(fd, ns=(os.fstat(fd).st_atime_ns, file_mtime_ns(member)))
                        os.fchown(fd, member.uid, member.gid)
                        os.fchmod(fd, member.mode)
                    count += 1
                    unpacked += member.size
            check_set()
            require(same_directory(staging, staging_fd), "restore staging directory changed")
            for mount in manifest["mounts"]:
                out = local_root / mount["path"]
                require(out.is_file() if mount["kind"] == "file" else out.is_dir(),
                        "restored bind source type mismatch")

            def remap(rendered):
                original = literal_path(rendered)
                require(original in manifest["paths"], "unmapped runtime path")
                return str(app / manifest["paths"][original]).replace("$", "$$")

            # A different directory can still select the original project via
            # its basename or COMPOSE_PROJECT_NAME. Keep the restored services
            # and their default networks separate even on the original daemon.
            restored_project = "blue-mail-restored-" + uuid.uuid4().hex
            for mount in service.get("volumes", []):
                if mount["type"] == "bind":
                    mount["source"] = remap(mount["source"])
                    mount.setdefault("bind", {})["create_host_path"] = False
                elif mount["type"] == "volume":
                    # A resolved Compose file pins the old physical name even with
                    # a new -p. Never submit queued mail from the rollback volume.
                    spool = config["volumes"][mount["source"]]
                    spool["name"] = restored_project + "_postfix-spool"
            for category in ("configs", "secrets"):
                for entry in config.get(category, {}).values():
                    if "file" in entry:
                        entry["file"] = remap(entry["file"])
            project = config.get("name")
            config["name"] = restored_project
            for key, network in config.get("networks", {}).items():
                if project and network.get("name") == f"{project}_{key}":
                    network.pop("name")
            service.pop("build", None)
            service["image"] = manifest["image"]
            # The source may request an unconditional pull. Recovery is tied to
            # the local image checked above, even when its tag is latest.
            service["pull_policy"] = "never"
            dump(local_root / "docker-compose.restore.json", config)
            require(same_directory(staging, staging_fd), "restore staging directory changed")
            # Parse the actual config users will start, without printing resolved secrets.
            compose = ["docker", "compose", "--project-directory", str(app), "--project-name", restored_project]
            run([*compose, "-f", str(staging / "docker-compose.restore.json"), "config", "--quiet"])
            require(same_directory(staging, staging_fd), "restore staging directory changed")
            redis = local_root / redis_path
            require(not any(p.name != "dump.rdb" for p in redis.iterdir()), "unexpected Redis files in archive")
            worker(image_id, ["--mount", worker_mount(staging / redis_path, "/restore")], RESTORE_WORKER)
            require(same_directory(staging, staging_fd), "restore staging directory changed")
            # Full SQLite integrity check in the original image (no host SQLite dependency).
            worker(image_id, ["--mount", worker_mount(staging / data, "/check", readonly=True)],
                   "test \"$(sqlite3 /check/blue-mail.db 'PRAGMA integrity_check;')\" = ok")
            require(same_directory(staging, staging_fd), "restore staging directory changed")
            redis_meta = next(m for out, m in directories if out == redis)
            for path in redis.rglob("*"):
                os.chown(path, redis_meta.uid, redis_meta.gid)
            for path, meta in sorted(directories, key=lambda item: len(item[0].parts), reverse=True):
                os.chown(path, meta.uid, meta.gid)
                path.chmod(meta.mode)
            (local_root / ".env").chmod(0o600)
            # Keep a private provenance/checksum record outside the Compose runtime.
            dump(local_root / ".blue-mail-recovery.json", manifest)
            check_restore_runtime(app, manifest["image"], image_id)
            check_set()
            require(same_directory(staging, staging_fd), "restore staging directory changed")
            if not dry_run:
                publish_restore(staging, staging_fd, app, dest_fd)
                report("restore done:", "all SHA256 verified", "SQLite integrity ok",
                       "Redis RDB→AOF→restart per-key digest/absolute-expiry verified", path=app)
                start = [*compose, "-f",
                         str(app / "docker-compose.restore.json"), "up", "-d", "--no-build"]
                report("Start explicitly:", shlex.join(start), kind="action")
    if dry_run:
        # A large Maildir can take minutes to remove. Recheck while the caller
        # still holds the set and target locks, before reporting success.
        check_restore_runtime(app, manifest["image"], image_id)
        check_set()
        check_restore_target(app, dest_fd)
        return {"status": "rehearsal-passed", "files": count, "unpacked_bytes": unpacked}


class CompactHelpFormatter(argparse.RawDescriptionHelpFormatter):
    def __init__(self, prog):
        # Give each option its own line and leave the full width for its description.
        super().__init__(prog, max_help_position=4, width=shutil.get_terminal_size().columns)

    def _split_lines(self, text, width):
        return textwrap.wrap(text, width, break_on_hyphens=False, break_long_words=False)

    def _fill_text(self, text, width, indent):
        # Preserve the epilog's indented command examples as copyable whole lines.
        return "\n".join(indent + line if line.startswith("  ") else textwrap.fill(
            line, width, initial_indent=indent, subsequent_indent=indent,
            break_on_hyphens=False, break_long_words=False) for line in text.splitlines())


def command_parser():
    # Shell wrappers already supply the action. Only use their invocation
    # for display, and keep the marker out of the Compose environment.
    wrapper = os.environ.pop("BLUE_MAIL_RECOVERY_WRAPPER", None)
    commands = ("backup", "restore", "verify", "list")
    action = sys.argv[1] if len(sys.argv) > 1 and sys.argv[1] in commands else None
    prog = epilog = None
    if action and wrapper in ("installed", "embedded"):
        name = "blue-mail-restore" if action == "restore" else "blue-mail-backup"
        prog = f"bash {name}.sh" if wrapper == "embedded" else name
        if action in ("list", "verify"):
            prog += " " + action
        elif action == "backup":
            epilog = f"Offline commands with read access\n  {prog} list --help\n  {prog} verify --help"
    elif action:
        prog = f"{Path(sys.argv[0]).name} {action}"

    def describe(**usage):
        if action:
            return usage.get(action, argparse.SUPPRESS)
        return " ".join(f"{command}: {description}" for command, description in usage.items())

    usage = None
    formatter = argparse.RawDescriptionHelpFormatter
    if shutil.get_terminal_size().columns < 76:
        formatter = CompactHelpFormatter
        # A short synopsis leaves room for long embedded command names. The
        # option list below shows the full flags and their arguments.
        usage = "%(prog)s\n  " + ("" if action else "{" + ",".join(commands) + "} ") + "[options]"
    parser = argparse.ArgumentParser(prog=prog, usage=usage, description=__doc__, epilog=epilog,
                                     formatter_class=formatter)
    parser.add_argument("command", choices=commands, help=argparse.SUPPRESS if action else
                        "list and verify work offline with read access. backup and restore require root")
    parser.add_argument("--backup-dir", metavar="PATH", help=describe(
        backup="output root (defaults to BACKUP_DIR or /root/blue-mail-backups)",
        list="required root containing timestamped sets. Reads metadata only by default",
        verify="required recovery set directory. Checks all SHA256 hashes by default",
        restore="required trusted recovery set directory"))
    parser.add_argument("--app-dir", metavar="PATH", action="append", help=describe(
        backup="source (defaults to APP_DIR or /opt/blue-mail)",
        restore="required destination, absent or empty",
        verify="optional expected original application directory",
        list="repeat to select original sources in one scan. Multiple sources are numbered by argument position "
             "(source_index starts at 1). Unknown sets remain visible"))
    parser.add_argument("--source-app-dir", metavar="PATH", action="append", help=describe(
        restore="require this original absolute APP_DIR in the manifest, including during --dry-run. "
                "This guards against selecting the wrong set, not against forgery"))
    parser.add_argument("--json", action="store_true", help=describe(
        backup="with --dry-run, emit one JSON object with runtime counts, SQLite and Redis input bytes "
               "and free space on success. Input sizes are not a prediction of snapshot or archive sizes",
        restore="with --dry-run, emit one JSON object with file count and unpacked bytes after successful cleanup",
        list="emit a JSON array, including audit failures. Check the exit status",
        verify="emit one JSON object (checksum-only, or verified with --deep). With --space-for, "
               "check the exit status even when archive verification succeeds"))
    parser.add_argument("--space-for", metavar="APP_DIR", help=describe(
        verify="with --deep, compare unpacked bytes with free space at the proposed restore location. "
               "Excludes filesystem overhead and Redis reconstruction; does not reserve space. "
               "Insufficient space exits nonzero and includes the result in --json"))
    parser.add_argument("--max-age-hours", type=int, metavar="N", help=describe(
        list="with --deep, require a verified set from the last N hours per source"))
    parser.add_argument("--min-points", type=int, metavar="N", help=describe(
        list="with --deep, require N distinct verified creation times per source, within --max-age-hours if "
             "specified. Future timestamps fail the audit"))
    parser.add_argument("--min-free-mib", type=int, metavar="N", help=describe(
        backup="require N MiB free at the destination before stopping or passing --dry-run. Does not reserve space",
        restore="require N MiB free on the staging filesystem before extraction, including --dry-run. "
                "Does not reserve space"))
    parser.add_argument("--no-prune", action="store_true", help=describe(
        backup="skip retention for this run and ignore KEEP_DAYS (normally 14 days). "
               "Later backups can still prune these sets"))
    parser.add_argument("--dry-run", action="store_true", help=describe(
        backup="check live dependencies, Postfix queue and output without stopping or writing",
        restore="unpack and test in private temporary storage, then discard without publishing APP_DIR "
                "(requires Docker and space for a full restore)"))
    checks = "check all hashes, archive structure, snapshots and bind paths offline without extraction"
    parser.add_argument("--deep", action="store_true", help=describe(
        verify=checks, list=checks + ". Exits nonzero on any unverified set, empty selection or missing source "
                                   "specified by --app-dir"))
    return parser


def main():
    os.umask(0o077)
    def interrupted(signum, _frame):
        # The surrounding finally blocks clean workers and restart a stopped source.
        signal.signal(signum, signal.SIG_IGN)
        raise Interrupted("operation interrupted")
    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    parser = command_parser()
    args = parser.parse_args()
    if args.no_prune and args.command != "backup":
        parser.error("--no-prune requires backup")
    if args.deep and args.command not in ("verify", "list"):
        parser.error("--deep requires verify or list")
    if args.space_for is not None and (args.command != "verify" or not args.deep):
        parser.error("--space-for requires verify --deep")
    if args.dry_run and args.command not in ("backup", "restore"):
        parser.error("--dry-run requires backup or restore")
    if args.json and args.command in ("backup", "restore") and not args.dry_run:
        parser.error(f"{args.command} --json requires --dry-run")
    if args.source_app_dir and (args.command != "restore" or len(args.source_app_dir) != 1):
        parser.error("--source-app-dir requires restore and a single original source")
    if args.max_age_hours is not None and (args.command != "list" or not args.deep or args.max_age_hours <= 0):
        parser.error("--max-age-hours requires list --deep and a positive number of hours")
    if args.min_points is not None and (args.command != "list" or not args.deep or args.min_points <= 0):
        parser.error("--min-points requires list --deep and a positive count")
    if args.min_free_mib is not None and (args.command not in ("backup", "restore") or args.min_free_mib <= 0):
        parser.error("--min-free-mib requires backup or restore and a positive number of MiB")
    if args.command != "backup":
        require(args.backup_dir is not None, "--backup-dir is required")
    if args.command == "list":
        list_sets(absolute(args.backup_dir), args.app_dir, as_json=args.json, deep=args.deep,
                  max_age_hours=args.max_age_hours, min_points=args.min_points)
        return
    if args.app_dir and len(args.app_dir) > 1:
        parser.error("only list accepts multiple --app-dir arguments")
    app_dir = args.app_dir[0] if args.app_dir else None
    if args.command == "verify":
        expected = original_source(app_dir) if app_dir is not None else None
        verify_archive(absolute(args.backup_dir), deep=args.deep, as_json=args.json, expected_source=expected,
                       space_for=args.space_for)
        return
    require(os.geteuid() == 0, "run as root to preserve mail ownership and access Docker")
    if args.command == "backup":
        backup(app_dir, args.backup_dir, dry_run=args.dry_run, as_json=args.json,
               min_free_mib=args.min_free_mib, no_prune=args.no_prune)
    else:
        require(app_dir is not None, "--app-dir is required (there is no restore default)")
        expected = original_source(args.source_app_dir[0]) if args.source_app_dir else None
        restore(absolute(args.backup_dir), app_dir, dry_run=args.dry_run, expected_source=expected,
                as_json=args.json, min_free_mib=args.min_free_mib)


if __name__ == "__main__":
    try:
        main()
    except RECOVERY_READ_ERRORS + (Interrupted,) as error:
        # OSError/JSON exceptions may embed secret material; emit only curated Failure text.
        report("ERROR:", str(error) if isinstance(error, (Failure, Interrupted)) else type(error).__name__,
               "operation failed closed", kind="error")
        sys.exit(1)
