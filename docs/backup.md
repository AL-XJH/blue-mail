# 加密备份命令行指南

[Go 备份工具](../apps/api/cmd/backup/main.go) 在镜像内的路径是 `/usr/local/bin/blue-mail-backup`。宿主机上同名的 [cron 脚本](../deploy/README.md#备份与恢复宿主-cron-完整恢复集) 使用独立的停机备份格式，不能互相解包。管理后台的启用步骤见[后台加密备份](../deploy/README.md#后台加密备份)。

## 创建 SQLite 在线快照

从源码根目录编译单独的工具。以下示例在 Linux 宿主机上使用默认安装目录，执行账户须能访问数据库、Maildir 和私有工作区。按实际挂载调整路径。每次使用新的输出路径，工作区和输出都放在数据目录与 Maildir 之外。

```bash
(cd apps/api && CGO_ENABLED=0 go build -trimpath -o ../../backup-cli ./cmd/backup)
base=/srv/blue-mail-recovery
umask 077
install -d -m 0700 "$base" "$base/work"
```

在受信目录内准备仅执行账户可读写的 `$base/password`（`0600`）。新密码要求 8–128 个 Unicode 字符，至少一个可见字符且不含控制字符。工具只去掉末尾的一个换行，保留首尾空格。密码要另行保管。确认 SQLite 已使用 WAL，再执行以下命令。

```bash
./backup-cli create-online --database /opt/blue-mail/data/blue-mail.db \
  --data-dir /opt/blue-mail/data --maildir-root /opt/blue-mail/mail \
  --workspace "$base/work" --password-file "$base/password" --out "$base/backup.age"
```

将输出中 `sha256=` 后的密文摘要独立保存在可信位置。在线快照不包含部署密钥、Postfix 队列或远端尚未落地的 IMAP 内容。仅缓存的外部邮件记录不含上游原始 MIME。整机恢复还需保管部署配置和密钥。

- 使用 age 公钥时，先用 `./backup-cli keygen --identity-file "$base/identity"` 生成密钥对。私钥离线保管，创建时用 `--recipient` 传入输出的 X25519 公钥，替换 `--password-file`。
- 离线 `create` 要求先停止全部写入者，准备包含 `data/`、`mail/`、`dkim/` 的快照目录，再用 `--snapshot` 指向它并显式传入 `--confirm-offline-snapshot`。工具不会代为停服。

## PostgreSQL 和 MySQL 原生快照的升级兼容性

支持 IMAP 删除记录的 LapisMail 会在外部数据库中补建 `external_imap_deleted_messages`，schema 版本仍为 v14。升级前的 v14 原生快照可恢复到新版的空库，删除记录表初始为空。新版快照会保留这些记录，防止同步重新导入已删除的邮件。

外部数据库启动时也会补建 `allowed_senders`、`external_imap_pending_fetches` 和 `external_imap_folder_snapshots`，分别保存允许发件人名单、待重试的取信 UID 和远端文件夹列表快照。恢复较早的 v14 原生快照时，其中缺少的表初始为空。

升级前请保留可用于旧版本的完整恢复点。旧程序会拒绝带有新表的外部数据库和原生快照。需要回滚到旧版本时，请将升级前的恢复点恢复到隔离目标再切换服务，并单独处理升级之后的写入。直接删除新表会丢失其中的数据。删掉 IMAP 删除记录可能使已删除的邮件重新出现。

## 上传与回读

将[地点示例](./backup-destinations.example.json)复制到 `$base/destinations.json` 后编辑。它供 `upload`、`fetch`、`discover` 和 `publish-index` 的 `--config` 使用，与后台保存的凭据独立。文件最大 1 MiB，`version` 为 1，含 1–64 个 ID 唯一的地点。未知字段或配置错误会导致校验失败，禁用的条目也要符合格式。

示例仅启用 `r2`。替换占位地址、区域、桶名及目录，按需启用其他地点。`*_env` 填环境变量名，凭据由执行环境提供。

- S3 使用不带路径的 HTTPS 端点。临时凭据可指定 `session_token_env`。
- WebDAV 的 HTTPS 地址指向已有目录。私网访问需要显式指定 `--network-policy-env BLUE_MAIL_BACKUP_NETWORK_ALLOWLIST_JSON`，策略格式见 [环境示例](../deploy/.env.example)。
- Google Drive 需要目标文件夹 ID 和有效的访问令牌，CLI 不会自动使用后台的 OAuth 授权。

在同一终端把 `sha` 设为独立保存的密文摘要。`--destinations` 接受逗号分隔的 ID，省略时上传到所有启用地点。

```bash
./backup-cli upload --config "$base/destinations.json" --destinations r2 \
  --in "$base/backup.age" --expected-sha256 "$sha"
```

核对退出状态、JSON 报告的 `sha256`、`bytes` 和 `destinations`。找到 `destination_id` 为 `r2` 且 `state` 为 `succeeded` 的条目，将其 `object_key` 保存为变量 `key`。Drive 使用文件 ID。回读到新文件，再解包到尚不存在的隔离目录。

```bash
./backup-cli fetch --config "$base/destinations.json" --destination r2 \
  --object-key "$key" --expected-sha256 "$sha" --out "$base/fetched.age"
./backup-cli restore --password-file "$base/password" --in "$base/fetched.age" \
  --expected-sha256 "$sha" --out "$base/attempt-001"
```

公钥归档用 `--identity-file` 替换 `--password-file`。成功后检查 `attempt-001/snapshot/` 和 `READY` 标记。在线快照还会输出 `report-sha256`，这是安装报告摘要，须与密文摘要分开保存。此时运行库未被覆盖。

需要远端发现时，上传时加 `--index-key-env BLUE_MAIL_BACKUP_SECRET_KEY` 并核对 `index_state`。该变量为 32 字节密钥的标准 Base64 编码，后续 `discover` 须使用原密钥。索引不能代替密码或私钥。

## 主机维护计划

**当前默认部署不能直接执行维护切换。** [Compose](../deploy/docker-compose.yml) 以读写方式挂载 `/app/logos`，并使用 `postfix-spool` 命名卷。[维护控制器](../apps/api/internal/backup/maintenance/compose.go) 只允许只读的头像目录和限定的额外绑定挂载，运行时预检会拒绝这套配置。不要移除队列卷或绕过校验。此限制不影响隔离解包和宿主 cron 恢复集。

[计划示例](../deploy/maintenance-plan.example.json) 用于核对 Linux 主机上的 SQLite 维护参数。将副本存为 `$base/plan.json`（`0600`），按部署逐项填写。

1. 使用可信绝对路径，核对 Docker 可执行文件、项目名、数据目标和容器内路径。预建相互独立的私有 `stateDir` 和 `workspace`。`staged` 指向上面的 `attempt-001`，`expectedReportSHA256` 填安装报告摘要。
2. 按启动顺序列全实际 Compose 文件，包括覆盖文件。用 `sha256sum` 分别计算每份文件和 `.env` 的摘要，替换所有全零占位值。
3. `owners` 必须显式填写非负 UID/GID。示例值仅用于展示格式，尤其不能照抄 105 和 106。在项目目录执行 `docker compose exec blue-mail id postfix`、`docker compose exec blue-mail id vmail` 和 `docker compose exec blue-mail sh -c 'id _rspamd || id rspamd'`，核对宿主映射和实际目录属主。`sqliteGroupRead: true` 会授予数据组 SQLite 读取权限，要求 `owners.data.gid` 大于零。

回到源码根目录，用 `./backup-cli maintain-plan --config "$base/plan.json"` 检查计划及文件摘要。命令输出 `configSHA256`，不会启动服务，也不验证运行容器的挂载。

`maintenance-host` 仅在 Linux 上由 root 运行，要求 `--confirm-maintenance-service`。它的 `--config` 指向独立的[主机服务配置](../apps/api/internal/backup/maintenancehost/types.go)（`version`、`socket`、`stateDir`、`apiUid`、`plans`）。每项批准计划引用维护模板的路径和文件摘要，并预设恢复任务来源。API 通过 `BLUE_MAIL_BACKUP_MAINTENANCE_SOCKET` 访问受限 Unix socket，默认关闭。不要给 API 挂载 Docker socket。后台交接的认证与状态见 [API 指南](./API.md#备份与恢复)。
