#!/usr/bin/env bash
# 只恢复本脚本产生的 v2 完整恢复集；必须显式指定空的 --app-dir。
# bash blue-mail-restore.sh --backup-dir /root/blue-mail-backups/<时间戳> --app-dir /opt/blue-mail
set -euo pipefail
umask 077
exec python3 "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/blue-mail-backup.py" restore "$@"
