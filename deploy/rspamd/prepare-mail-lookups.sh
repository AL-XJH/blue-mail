#!/bin/sh
# 分容器模式下 Rspamd 已挂载共享数据库并带有 SQLite 客户端。
# 只在 API 完成建表后运行一次，失败时保持原有投递和认证行为。
set -eu
case "${BLUE_MAIL_DB_DRIVER:-}" in
sqlite|sqlite3) ;;
*) exit 0 ;;
esac
indexes=${1:?missing index script}
db=${BLUE_MAIL_DB_PATH:-/data/blue-mail.db}
failures=0
for _ in $(seq 1 180); do
	if [ -s "$db" ] && curl --noproxy '*' -fs --max-time 3 http://api:8080/readyz >/dev/null; then
		if sqlite3 -bail -cmd '.timeout 3000' "$db" <"$indexes"; then
			exit 0
		fi
		# 数据库暂时被锁时有限重试，避免对异常库持续执行 DDL。
		failures=$((failures + 1))
		[ "$failures" -lt 3 ] || break
	fi
	sleep 5
done
echo 'warning: failed to prepare Postfix and Dovecot lookup indexes' >&2
exit 1
