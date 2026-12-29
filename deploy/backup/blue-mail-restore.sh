#!/usr/bin/env bash
# 只恢复本脚本产生的 v2 完整恢复集；必须显式指定空的 --app-dir。
# bash blue-mail-restore.sh --backup-dir /root/blue-mail-backups/<时间戳> --app-dir /opt/blue-mail
# 加 --dry-run 可在临时目录完整解包并验证数据库，结束后清理，不发布目标目录。需预留完整恢复空间。
# --dry-run --json 在验证与清理完成后输出文件数和解包字节数，失败时请检查退出码。
# 共享备份库可加 --source-app-dir /opt/blue-mail 核对原应用目录，--app-dir 仍指定新目标。
# 恢复后请使用输出的 Compose 命令。后续管理请沿用该命令的 --project-name 与 -f。
set -euo pipefail
umask 077
export BLUE_MAIL_RECOVERY_WRAPPER=installed
exec python3 "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/blue-mail-backup.py" restore "$@"
