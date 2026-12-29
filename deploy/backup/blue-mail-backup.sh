#!/usr/bin/env bash
# Shell/cron 整机恢复集；与应用内 age 加密备份无关。
# APP_DIR=/opt/blue-mail BACKUP_DIR=/root/blue-mail-backups CONTAINER=... blue-mail-backup
# 加 --dry-run 可在线检查依赖、队列与目标目录，不停服、不写备份、不清理历史。
# --dry-run --json 成功时输出运行文件统计、SQLite / Redis 输入字节数和可用空间，不预测压缩大小。
# --no-prune 本次跳过历史清理并忽略 KEEP_DAYS，后续备份仍按各自的保留策略清理。
# 离线清单示例（只读，默认只检查元数据）
# blue-mail-backup list --backup-dir /root/blue-mail-backups --json
# 单集离线校验（只需读取权限，成功输出 JSON 对象，失败退出非零）
# blue-mail-backup verify --backup-dir /root/blue-mail-backups/20261227-041000 --deep --json
# verify 可加 --app-dir /opt/blue-mail 核对原应用目录。路径核对无法验证备份来源的真实性。
# 加 --space-for /opt/blue-mail-restored 可对照解包字节数检查目标文件系统。空间不足也输出 JSON，退出非零。
# 此检查不预留磁盘空间，未计入文件系统开销和 Redis 重建，仍建议运行恢复演练。
# 定时巡检示例（逐集校验，指定来源无备份、超时或任一集合无法验证时退出非零）
# blue-mail-backup list --backup-dir /root/blue-mail-backups --app-dir /opt/blue-mail --deep --max-age-hours 26
# 共享目录可重复指定 --app-dir。多来源结果用参数序号标识来源，巡检要求每个来源均有通过校验的备份。
# 加 --min-points 2 --max-age-hours 50 要求每个来源在最近 50 小时内至少有两个不同创建时间的恢复点。
# 完整依赖发现、停容器冷备、快照和 SHA256 校验均由同目录 helper 执行。
set -euo pipefail
umask 077
action=backup
case ${1:-} in list|verify) action=$1; shift ;; esac
export BLUE_MAIL_RECOVERY_WRAPPER=installed
exec python3 "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/blue-mail-backup.py" "$action" "$@"
