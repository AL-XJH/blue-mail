# LapisMail Docker 部署说明

不使用 Docker、需要完整自建邮件服务时，见[Debian 13 / SQLite 原生部署指南](../docs/native-deployment.md)，包含 API、Nginx、Postfix、Dovecot、Rspamd 和 systemd 配置及验收步骤。原生指南尚未完成真实 Linux 端到端验收。

## 最简单部署：单容器镜像版

服务器上不需要源码构建，一条命令装完（自动装缺少的 Docker、生成 `.env` 与密钥、拉镜像、等就绪）：

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash
```

安装器自动推断 Webmail 地址（默认 `http://<本机IP>`），未指定邮箱时从终端询问管理员邮箱。密码留空会随机生成并在安装成功时回显一次。自动化安装应给管道右侧的 Bash 传环境变量。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | \
  env BLUE_MAIL_ADMIN_EMAIL=admin@example.com bash
```

默认目录为 `/opt/blue-mail`（`BLUE_MAIL_DIR` 可改），默认镜像版本见 [install.sh](../install.sh) 中的 `VERSION`（`BLUE_MAIL_VERSION` 可改）。可设 `BLUE_MAIL_PUBLIC_BASE_URL` 和 `BLUE_MAIL_ADMIN_PASSWORD` 覆盖自动选择的值。
安装器在生成配置前检查本机 TCP 监听和 Docker 已发布端口，拉取镜像后再次检查。宿主 `80` 或 `443` 被占用时，分别从 `8080–8179`、`8443–8542` 选择可用端口。请按汇总中的实际地址访问，按需调整防火墙和反向代理。容器内部仍使用 `80` 和 `443`，邮件端口不变。HTTPS 在证书生效后可用。

安装器管理 `docker-compose.yml`。请为每个实例使用独立目录。若目录中有优先级更高的 `compose.yaml` 或 `compose.yml`，安装器会在写入前停止。升级时请先核对正在运行的项目及其数据目录，避免切换到空目录启动新实例。

安装器会备份并保留单个自定义覆盖文件，支持 `compose.override.yml`、`compose.override.yaml`、`docker-compose.override.yml` 和 `docker-compose.override.yaml`。当前标准模板下，仅增加挂载或普通环境变量的覆盖文件也能随安装器自动切换端口。若同时存在多个覆盖文件，请先手动合并，并用 `docker compose config --quiet` 校验。

也可以完全手工：

```bash
cd deploy
cp .env.example .env
chmod 600 .env
# 设置 BLUE_MAIL_PUBLIC_BASE_URL、BLUE_MAIL_ADMIN_EMAIL 和独立持久的 BLUE_MAIL_NOTIFICATION_SECRET_KEY
# 可选设置 BLUE_MAIL_ADMIN_PASSWORD
# 如临时使用 http://<服务器IP>，同步设置 BLUE_MAIL_ALLOW_INSECURE_HTTP=true
docker compose pull
docker compose up -d
```

手动部署时初始密码留空会随机生成，首次建库后可在宿主 `./data/initial-admin-password.txt`（0600）查看。启用 HTTPS 后将访问地址改为 HTTPS，并关闭 `BLUE_MAIL_ALLOW_INSECURE_HTTP`。修改 `.env` 后执行 `docker compose up -d` 重新创建容器。

默认只启动一个业务容器：

```text
blue-mail
```

容器内部包含：

- Go API
- Web 静态站点
- Nginx
- Postfix
- Dovecot
- Rspamd、Redis 和 Unbound

默认发布 SMTP 25、465、587，IMAPS 993、POP3S 995 和 Web 80/443。持久化挂载为 `./data:/data`、`./mail:/var/mail/vhosts`、`./dkim:/var/lib/rspamd/dkim`、`./logos:/app/logos`，另有 `postfix-spool:/var/spool/postfix` 命名卷。重建服务时保留这些挂载，勿用 `docker compose down -v` 删除队列卷。

常用命令：

```bash
# 查看日志
docker compose logs -f blue-mail

# 更新镜像并重启
docker compose pull
docker compose up -d

# 停止
docker compose down
```

用安装脚本管理的实例也可以执行下列升级命令。自定义安装目录仍用 `BLUE_MAIL_DIR` 指定。升级会沿用已有设置，涉及迁移时先备份并验证回滚路径。

```bash
curl -fsSL https://raw.githubusercontent.com/AL-XJH/blue-mail/main/install.sh | bash -s -- upgrade v1.1.52
```

升级或回滚时，先停止处理同一出站队列的所有 API 实例，再启动目标版本。旧版本无法识别正文传输阶段的租约。回滚到旧版本前，用当前版本处理完仍处于 `sending` 状态的任务，并核对投递结果未知的任务，避免重复发送。

### 端口与配置回退

升级会识别当前项目已发布的端口，沿用 `.env` 中的映射。若非默认端口被其他程序占用，安装器会停止，请通过 `BLUE_MAIL_HTTP_PORT` 或 `BLUE_MAIL_HTTPS_PORT` 重新指定。自定义访问地址会保留，需自行核对代理、后台访问地址和端口是否一致。

使用自定义覆盖文件时，安装器在拉取镜像前核对 Compose 合并结果。例如选定 8080 和 8443 后，`blue-mail` 必须保留 TCP 映射 `8080:80` 和 `8443:443`，容器中的 `BLUE_MAIL_HTTP_PORT` 和 `BLUE_MAIL_HTTPS_PORT` 也应分别为 8080 和 8443。若不一致，安装器会回退配置。请移除覆盖文件中写死的网页端口和相应环境变量，让标准模板读取 `.env` 后重试。

安装器会检查 `blue-mail` 合并后的固定 TCP 映射。即使指向同一容器端口，绑定范围重叠也会在拉取镜像前停止并回退配置。例如，直接追加 `127.0.0.1:8080:80` 时，Compose 可能仍保留模板的 `8080:80`，使网页入口继续面向所有地址。若只需本机访问，请在支持 `!override` 的 Compose 中用 `ports: !override` 替换整个端口列表，列全所需的网页和邮件映射。不同具体地址可以复用同一端口。

安装和升级会在拉取镜像前和启动前，检查 `blue-mail` 的固定 TCP 端口，包括邮件端口 25、465、587、993、995 和自定义端口。若端口已被其他程序占用，安装器会提示冲突并回退本次配置。邮件端口不会自动改号。请用 `ss -ltn` 和 `docker ps` 确认占用方，或调整覆盖文件后重试。

例如将 `25:25` 替换为 `127.0.0.1:2525:25` 后，安装器会检查宿主的 `127.0.0.1:2525`。其他程序监听 `0.0.0.0:2525` 会阻止启动，仅监听 `127.0.0.2:2525` 则可以共存。未指定地址的 `2525:25` 会检查 IPv4 和 IPv6 两类监听。升级时只忽略本项目已发布的对应监听，同端口其他地址上的占用仍会参与检查。

主网页端口在读取新模板之前选定，仍按所有地址检查。系统无法区分监听地址时，安装器也会按整个端口判断。由 Docker 动态分配的端口和其他服务的映射请自行核对。

容器健康后，安装和升级会用 `docker port` 核对容器 `80/tcp` 的实际映射，只在本次选定的宿主端口检查 `/readyz`。若同一端口发布了双栈，先访问 `127.0.0.1`，失败后再访问 `[::1]`。两次都失败时会显示两个地址各自的失败原因。仅发布 IPv6 时直接使用 `[::1]`。输出中的回环地址仅供本机检查，外部访问请使用配置的站点地址。运行 `bash install.sh status` 时以运行中的映射为准，也只在同一端口内回退。宿主机没有 `curl` 时，脚本只检查容器健康状态并提示已跳过 HTTP 检查。

如果脚本暂时读不到端口映射，安装和升级会自动重试。如果实际端口不符或只绑定了局域网地址，脚本会立即提示无法从回环地址确认就绪。此时容器可能已经启动。请在安装目录运行 `docker compose port blue-mail 80` 核对绑定，按需给同一端口增加回环映射。修改后执行 `docker compose up -d`，再用 `bash install.sh status` 复查。

当前标准模板直接从 `.env` 读取网页端口。升级到该模板时，安装器会把旧版自动生成且未经修改的 `docker-compose.override.yml` 备份为同目录下的 `docker-compose.override.yml.bak-*` 并停用。原有备用端口会保留，今后修改 `.env` 后执行 `docker compose up -d` 即可更新映射。如果手动改端口，请同步核对 `BLUE_MAIL_PUBLIC_BASE_URL`。升级到固定端口的旧模板时，使用备用端口仍需 Compose 支持 `!override`。

释放宿主 80 和 443 后，可在有安装脚本的目录执行以下命令。自定义目录、镜像或版本请同时传入原有参数。脚本会同步更新 `.env` 中的端口和默认访问地址。

```bash
BLUE_MAIL_HTTP_PORT=80 BLUE_MAIL_HTTPS_PORT=443 bash install.sh upgrade
bash install.sh status
```

配置校验、拉取镜像或启动前复检失败时，安装器会回退本次已发布的配置。若文件被其他进程修改，请按报错核对保留下来的文件。执行过 `docker compose up -d` 后，容器或数据库可能已经更新，此时保留现场。在安装目录执行 `docker compose ps --all blue-mail` 和 `docker compose logs --tail 40 blue-mail` 排查。若需回退，先确认旧镜像与数据兼容，再从提示的备份目录恢复原配置。如果备份中没有本次新增的 `docker-compose.override.yml`，核对后将它移走。检查原端口可用后执行 `docker compose config --quiet && docker compose up -d`。配置备份不含邮件和数据库。

## 备份与恢复（宿主 cron 完整恢复集）

这里维护的是 `deploy/backup/` 的 **shell/cron 备份链**，与后台的 [应用内加密备份](#后台加密备份)是两套独立机制。宿主需要 root、Python 3.9+ 标准库、Docker 和支持 `config --format json` 的 Compose 插件；不需要 PyYAML、宿主 sqlite3 或 redis。只支持当前单容器、SQLite + 内嵌 Redis 布局；除默认 Postfix 队列卷外，发现其他命名卷、外部 secret/network、遗漏挂载或部署配置与运行态漂移时会报错，不生成“成功但不完整”的恢复集。

### 安装并手动跑一份

仓库更新不会自动更新 `/usr/local/bin`，下列三个文件必须一起安装：

```bash
install -m 700 deploy/backup/blue-mail-backup.py /usr/local/bin/blue-mail-backup.py
install -m 700 deploy/backup/blue-mail-backup.sh /usr/local/bin/blue-mail-backup
install -m 700 deploy/backup/blue-mail-restore.sh /usr/local/bin/blue-mail-restore
APP_DIR=/opt/blue-mail
CONTAINER="$(cd "$APP_DIR" && docker compose ps -q blue-mail)"
APP_DIR="$APP_DIR" CONTAINER="$CONTAINER" \
  BACKUP_DIR=/root/blue-mail-backups KEEP_DAYS=14 /usr/local/bin/blue-mail-backup
# 将成功输出的实际目录填入；不输出 .env 或解析后的 Compose 内容。
SET=/root/blue-mail-backups/20261227-041000
python3 /usr/local/bin/blue-mail-backup.py verify --backup-dir "$SET"
(cd "$SET" && sha256sum -c SHA256SUMS)
```

备份命令也接受 `--app-dir` 和 `--backup-dir`：命令行选项分别优先于 `APP_DIR`、`BACKUP_DIR` 环境变量；未提供选项及对应环境变量时，分别使用 `/opt/blue-mail`、`/root/blue-mail-backups`。两个目录可独立指定，例如：

```bash
CONTAINER="$CONTAINER" /usr/local/bin/blue-mail-backup \
  --app-dir /opt/blue-mail --backup-dir /root/blue-mail-backups
```

默认目录为 `/root/blue-mail-backups/YYYYmmdd-HHMMSS/`、保留 14 天。滚动清理只删除本格式校验通过的旧集合；旧版集合和其他文件不会被清理。备份根目录必须在应用目录外，目录权限 `0700`、恢复集内全部文件 `0600`。它包含明文密钥与全部邮件，应把**整个集合**复制到受保护的异机位置；同机副本不能防宿主磁盘丢失。SHA256 用于检测损坏，不提供加密或来源认证，只恢复自己保存且可信的集合。

以下 cron 每天 04:10 运行，适用于默认目录 `/opt/blue-mail` 和默认容器名 `blue-mail-blue-mail-1`。若修改了目录、Compose 项目名或文件组合，在 cron 中设置实际 `APP_DIR` 和 `CONTAINER`。用原部署的 `-p`、`-f` 等参数查询容器，cron 中优先填稳定的实际容器名。

```bash
cat > /etc/cron.d/blue-mail-backup <<'CRON'
SHELL=/bin/bash
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
10 4 * * * root /usr/local/bin/blue-mail-backup >> /var/log/blue-mail-backup.log 2>&1
CRON
chmod 644 /etc/cron.d/blue-mail-backup
```

### 备份包含什么、快照边界是什么

- 从运行容器的 Compose 文件标签、`compose config --format json` 和实际 mounts 收集全部 bind source，并核对运行态。包含 `.env`（通知、备份等根密钥）、实际 Compose 文件与 override、证书和 DKIM 私钥、整个运行数据目录（头像、附件、auth-policy-secret 等）、maildir，以及其他已挂载的运行文件。默认 Nginx 站点由镜像模板生成，只有另行绑定挂载的宿主配置才随挂载归档。
- 证书等 symlink 会物化为目标内容，不把对旧主机 `/etc/letsencrypt/...` 的悬空链接留给恢复机。外部 bind source 收入 `_host/`，恢复时重新映射；保留文件/目录类型、UID/GID 和运行文件权限，避免单文件挂载被 Docker 自动创建成目录。
- `backups/{work,artifacts,restore}` 只保留空目录及权限；不会递归打包后台加密备份历史/临时数据。SQLite 历史 `blue-mail.db.*` 回滚副本、WAL/SHM 不打包。Redis 的活动 AOF 不直接归档，而是从停止后的持久化状态生成独立 RDB。后台加密备份历史如需保留，应使用其自身的异地备份管理。
- **这是短暂停机冷备**：发现和预检完成后停止唯一业务容器；容器停止后才执行 SQLite `.backup` 和 `quick_check`、从 Redis 私有副本生成 RDB，再归档 maildir/附件/配置等全部依赖。容器必须正常退出；Postfix 队列仍有已接受但未投递邮件时会拒绝发布备份并恢复源容器，需先排空队列再重跑，恢复集不归档队列。归档完成并通过源文件与配置一致性核对后恢复原容器，再读取独立归档生成并校验 SHA256 清单；校验通过后才发布时间戳目录。数据库不再先在线快照、邮件稍后在线打包，因此不存在把两者宣称为同一时间点的问题。停机持续时间取决于数据量；SMTP 客户端/上游在此窗口需正常重试。
- 不得同时运行其他写入者、后台加密备份任务、证书续期或外部脚本修改这些目录。文件与目录元数据会在归档前后核对；发生变化、依赖缺失、任一快照/校验失败或容器意外重启都会返回非零并不发布时间戳目录。正常失败会尝试恢复源容器；宿主断电或 `kill -9` 无法执行清理，需检查容器并手动启动。未完成目录以 `.incomplete-` 开头，不是有效恢复集。
- 恢复集自带恢复工具与严格 SHA256 清单、依赖路径清单、原始解析配置及 `runtime.tar.gz`；不是旧版 `config.tgz/mail.tgz` 格式。旧版缺失依赖的集合不会被自动当作完整备份恢复。

### 丢主机后恢复到新目录

先在目标机安装 Docker、Compose、Python；拉取原集合 `manifest.json` 中的 `image`（只查看镜像名，不要打印 `compose.json`，其中可能有密钥）。恢复按集合记录的稳定 RepoDigest 与平台身份校验镜像；没有 RepoDigest 时验证 config 内容摘要。不同 Docker 存储引擎的本地 image ID 可能不同，不能据此判定内容不同；也不能直接接受已经漂移的 `latest`。镜像不随数据集打包，需保留固定 tag/digest 或另存离线镜像；防火墙、证书自动续期账户/定时器和镜像仓库凭据仍需按目标机环境重配，当前证书内容已包含在集合中。新版单容器的递归 DNS 随镜像提供，缓存及运行期信任锚可重建，不依赖宿主 Unbound；恢复旧配置里显式的外部 `BLUE_MAIL_RSPAMD_DNS` 时，应核对该地址或改用容器内默认值。

**`--app-dir` 无默认值，必须不存在或为空；脚本不会覆盖旧目录，也不会自动停止现有容器。** 原地恢复前显式停止原应用，保留整个旧目录作回滚点。下例的 `down` 适用于默认 Compose 部署，若启动时显式指定了项目名或 Compose 文件，停服时要沿用原来的 `-p`、`-f` 等参数。

```bash
APP_DIR=/opt/blue-mail
SET=/root/blue-mail-backups/20261227-041000
# 确保 APP_DIR/SET 为你要恢复的绝对路径。
# 先校验，再停服务；此命令使用现有部署的 base + 自动加载 override。
python3 "$SET/blue-mail-backup.py" verify --backup-dir "$SET"
cd "$APP_DIR"
docker compose down
cd /
# 此目录名需尚不存在；整个目录保留，禁止删库/清 WAL 后在旧目录上覆盖。
mv "$APP_DIR" "${APP_DIR}.before-restore"
python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["image"])' "$SET/manifest.json"
# docker pull <上一行镜像名>；离线环境用 docker load 导入相同镜像。
bash "$SET/blue-mail-restore.sh" --backup-dir "$SET" --app-dir "$APP_DIR"
# 恢复程序生成已重映射全部 bind/config/secret 路径的配置；以后使用这份文件。
# 原 compose/override 也保留供审查，但可能含旧主机的绝对路径，勿直接启动它们。
docker compose --project-directory "$APP_DIR" -f "$APP_DIR/docker-compose.restore.json" config -q
docker compose --project-directory "$APP_DIR" -f "$APP_DIR/docker-compose.restore.json" up -d --no-build
# 等待 healthy 后，检查就绪、TLS/IMAP/SMTP 和头像/邮件/附件，完成后再恢复公网流量。
docker compose --project-directory "$APP_DIR" -f "$APP_DIR/docker-compose.restore.json" ps
```

全新主机无需执行 `down/mv`，直接对不存在或空的目标目录运行 `blue-mail-restore.sh`。恢复会先完整核对 SHA256、格式与归档路径；拒绝绝对路径、`..`、重复成员、symlink/hardlink 和设备条目。所有文件先放隔离 staging；SQLite `integrity_check`、Redis 恢复和路径类型验证全部通过才移入目标目录。现有目录或活跃挂载不会被覆盖，恢复失败不会留下可被误启用的半成品应用目录。

**旧 v2 集合自带的工具不会随应用升级自动更新。** 恢复升级前的集合时，先在目标机安装当前版本的 `blue-mail-backup.py`、`blue-mail-backup`、`blue-mail-restore`，保留集合全部文件及原 SHA256 清单不变，再运行：

```bash
python3 /usr/local/bin/blue-mail-backup.py verify --backup-dir "$SET"
/usr/local/bin/blue-mail-restore --backup-dir "$SET" --app-dir "$APP_DIR"
```

这样使用新版的 Redis TTL 和跨 Docker 镜像身份校验，仍严格验证旧集合本身；不要直接覆盖归档内 helper 或重算清单。上述空目录和停服务要求保持不变。旧版 `config.tgz/mail.tgz` 集合不属于 v2，不适用这条兼容入口。

`docker-compose.restore.json` 是运行配置快照，内部含解析后的环境值，权限 `0600`。之后修改运行环境需同时维护该文件或把重映射后的挂载合回原 compose，再检查并重新创建容器；仅编辑 `.env` 不会覆盖已解析进该文件的变量。原始 `.env` 根密钥不得重新生成。恢复配置保留 Postfix 命名卷定义，启动前确认实际使用的新卷为空。保留旧卷供回滚，尤其不要让恢复后的服务直接提交旧卷上的邮件。单文件 bind 的后续配置更新应原地覆写，或用 `up -d --force-recreate` 重新挂载；不能只 `mv` 新文件后 reload。

### Redis：RDB 恢复后必须先生成 AOF，再启动完整应用

当前配置是 `appendonly yes`。只清旧 AOF、复制 `dump.rdb` 然后直接启动，会使 Redis 优先创建/加载空 AOF 并忽略 RDB，表现为应用 healthy 但 Bayes/灰名单全部清空。恢复脚本实际执行以下流程，不要求操作者临时改生产配置：

1. 从经过校验的集合提取 Redis RDB，确保恢复目录没有旧 AOF；在 `--network none` 的临时容器中执行 `redis-check-rdb`。
2. 临时 Redis 使用原镜像配置，显式 `appendonly no` 启动，加载 RDB；分批扫描所有 DB，记录逐键 `DEBUG DIGEST-VALUE` 和 `PEXPIRETIME` 绝对到期时间（不打印键值，不导出整份值；校验只依赖镜像自带 Python 标准库）。
3. `CONFIG SET appendonly yes` 触发首次 AOF rewrite，等待 `aof_rewrite_in_progress=0`、`aof_rewrite_scheduled=0`、`aof_last_bgrewrite_status=ok`；核对永久键、仍存在键的值摘要与绝对到期时间不变，只允许已经到期的键消失，拒绝额外键或未到期键丢失。
4. 关闭临时 Redis，再按 `appendonly yes` 重启一次，执行同一逐键校验，关闭后保留生成的 AOF。不会延长 TTL 或删除全部过期类键；恢复文件归属还原为原 Redis 目录 UID/GID。
5. 上述验证及 SQLite 检查成功后才发布恢复目录；完整应用正常的 `appendonly yes` 启动会加载已验证的 AOF。

恢复程序从未启动完整邮件服务或开放端口；正式启动仍由操作者在验收窗口完成。过期键自然按 Redis 的绝对过期时间处理，备份不能延长 TTL。

### 可复用的隔离演练

下面脚本创建全新的合成 fixture，所有临时容器均 `--network none`、不发布端口，不读取 demo 或生产数据；保留证据目录，完成后删除自己创建的容器。目录必须尚不存在，镜像应已在测试机上：

```bash
# 在隔离测试机的源码根目录执行。
python3 -u deploy/backup/verify-recovery.py \
  --work-dir /srv/blue-mail-recovery-check --image ghcr.io/al-xjh/blue-mail:v1.1.52
```

成功标准为 `ALL PASS`：完整备份 → `sha256sum -c` → 空目录恢复 → 真正启动恢复后的全部 bind mounts → nginx TLS 配置通过、SQLite 记录和 Redis DB0/DB3 合成键保留；并验证头像/附件/通知密钥/备份密钥/override 存在、证书 symlink 已物化、后台加密备份目录为空、篡改/逃逸/链接/危险覆盖被拒绝，以及快照失败后源容器恢复且无假成功集合。Redis 另测 200ms/1s 自然到期、二进制键值与多种数据类型，并确认值损坏、永久键或活键缺失、TTL 延长、额外键、AOF 重启后丢状态仍会被拒绝。生产安装后仍须由运维手动执行一次备份并校验，测试 fixture 通过不代替生产恢复演练。

## 后台加密备份

按需叠加 [备份 Compose 文件](docker-compose.backup.yml)。从 Compose 项目目录预建私有目录，在 `.env` 设置独立且持久的 `BLUE_MAIL_BACKUP_SECRET_KEY`。安装脚本会自动生成该值，已有密钥请原样保留。手工配置时用 `openssl rand -base64 32` 生成，标准 Base64 解码后必须为 32 字节。在后台设置并确认备份密码后再新建或计划备份。主密钥保护地点凭据、密码配置和恢复索引，不能代替恢复密码。另行保管密码、可信接收凭据和密文，演练恢复。

```bash
install -d -m 0700 backups backups/work backups/artifacts backups/restore
docker compose -f docker-compose.yml -f docker-compose.backup.yml up -d
```

有自定义 override 时在两份文件之间显式加上 `-f docker-compose.override.yml`；后续 Compose 命令沿用同一组文件。后台接口见 [API 指南](../docs/API.md#备份与恢复)。镜像内的 Go 工具与宿主 cron 入口同名，用途不同。密文回读、隔离解包和 Linux 主机维护计划见 [备份命令行指南](../docs/backup.md)。

**默认 Compose 的挂载无法通过当前主机维护控制器的预检。** 后台恢复到隔离目录后仍需核对数据与部署条件。不要为通过预检移除 Postfix 队列卷。

## GHCR 镜像权限

默认镜像：

```text
ghcr.io/al-xjh/blue-mail:latest
```

如果拉取时报：

```text
unauthorized
```

说明 GHCR Package 还是私有，二选一：

1. 到 GitHub Packages 把镜像改成 Public。
2. 在服务器上预设 `GITHUB_USER` 和可读取镜像的 `GHCR_TOKEN`，再登录 GHCR。

```bash
printf '%s\n' "$GHCR_TOKEN" | docker login ghcr.io -u "$GITHUB_USER" --password-stdin
```

## 本地源码构建

如果你是在完整源码仓库里本机构建，使用 build override：

```bash
cd deploy
cp .env.example .env
chmod 600 .env
# 按上文手动部署说明配置 .env
docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build
```

这样会使用 `deploy/all-in-one/Dockerfile` 构建单容器镜像。

## DNS

进入 Web 管理后台后，在域名管理中查看每个域名需要配置的：

- 邮件主机 A、可用时的 AAAA，以及服务商设置的公网 IP PTR
- MX（指向邮件主机，SMTP/IMAP 主机使用 DNS-only）
- 域名 SPF TXT
- `BLUE_MAIL_PUBLIC_HOSTNAME` 的 HELO SPF TXT
- DKIM TXT
- DMARC TXT

配置完成后点击“检测”。

## 反垃圾（Rspamd）

Rspamd 通过 Postfix milter 签名并为垃圾邮件打标，Dovecot 在投递时按标记分拣。

### 1. 单容器内置递归 DNS

Spamhaus（`zen.spamhaus.org` / `dbl.spamhaus.org`）和 URIBL 都拒绝来自公共 DNS（1.1.1.1 / 8.8.8.8 / 9.9.9.9）的查询，返回的是 `127.255.255.254`、`127.0.0.1` 这类错误码。Rspamd 识别到这种返回值会把对应黑名单标记为不可靠并停用，日志里只有一句：

```
rspamd_monitored_dns_cb: DNS reply returned 'no error' for zen.spamhaus.org while
'no records with this name' was expected ... (likely DNS spoofing or BL internal issues)
```

这会使相应 DNSBL 查询失效；SPF、DKIM、DMARC 查询超时也会削弱判定。转发型的 DNS（smartdns、dnsmasq 转发公共上游）无法解决公共解析器访问限制——黑名单看到的仍是上游的 IP。

配置项：

```dotenv
# 单容器默认值；可不填。不依赖宿主网桥或额外安装。
BLUE_MAIL_RSPAMD_DNS=127.0.0.1:5353
```

Unbound 随 all-in-one 镜像安装，由 supervisord 在 Rspamd 前启动并在异常退出后重启；只监听容器 `127.0.0.1:5353`，没有宿主 DNS 端口映射，也不修改宿主 DNS 或 `/etc/resolv.conf`。使用镜像自带根提示、DNSSEC 根信任锚，从权威服务器真正递归，不向公共解析器转发。缓存与 `/run/unbound` 可随容器重建，不新增宿主数据卷。

健康检查向内置解析器请求带 DNSSEC 的根 NS，要求有效应答及 AD 标记；配置外部递归覆盖时也会额外检查该地址。此为有界实时查询，缓存命中正常，不承诺每 10 秒向互联网冷查。容器必须允许出站 UDP/TCP 53，受限网络会保持不健康而非悄悄回落公共 DNS。首次冷启动需等待递归预热。验收：

```bash
docker compose exec blue-mail /usr/local/bin/blue-mail-dns-check
docker compose exec blue-mail /usr/local/bin/blue-mail-healthcheck
# Rspamd 的 configdump options 中 nameserver 应为 127.0.0.1:5353。
```

从旧版本升级：把 `.env` 中显式的宿主网桥 DNS 地址改为 `127.0.0.1:5353` 后重建容器；确认内置递归、DNSSEC 与 RBL 查询可用后，才停用旧专用宿主 Unbound，并保留配置作回退。不要停止无关 SmartDNS。

### 2. 判定结果要写进邮件头

Debian 打包的 `milter_headers` 默认 `use = []`，判定完一个头都不写——下游拿不到任何信号。这个分支用 `deploy/rspamd/override.d/milter_headers.conf` 打开：

```
X-Spam-Status: Yes, score=15.5 required=6.0 ...
X-Spam-Level: ***************
X-Spamd-Bar: +++++++++++++++
X-Spamd-Result: default: False [15.50 / 999.00]; RBL_SPAMHAUS_XBL(4.00)...
```

注意 rspamd 3.x 没有 `x-spam` / `x-spam-score` / `x-spam-flag` 这几个 routine，写进去只会得到 `routine does not exist`。

### 3. 收信阶段就分拣进「垃圾邮件」

Dovecot 2.4 在 `sieve_script spam` 中配置 `sieve_script_type = before`。LMTP 投递时，`deploy/dovecot/sieve/spam.sieve` 将 `X-Spam-Status` 或 `X-Spam` 值匹配 `Yes*` 的邮件直接投到 `Spam` 文件夹。

### 4. 阈值

`deploy/rspamd/local.d/actions.conf` 保持保守策略：`reject = 999`（不拒信）、`add_header = 6`（打分即标记）、`greylist = 999`（未启用）。

想更强硬可以把 `reject` 调到 15~20，但那是 SMTP 阶段拒收，会直接产生退信，建议先观察一段时间标记效果再决定。

### 5. Rspamd 安装来源

[一体化 Dockerfile](all-in-one/Dockerfile) 在 Debian trixie 中从 Rspamd 官方稳定源安装。可用构建参数 `RSPAMD_REPO` 指定镜像源。检查运行容器中的版本。

```bash
docker compose exec blue-mail rspamd --version
```

### 6. Redis + Bayes

`milter_headers` 之类的模块只要配置就能跑，但 Bayes、灰名单、ratelimit、reputation 都需要一个跨进程的后端存储——rspamd 是多 worker 模型，进程间不共享内存，重启即归零。

**单容器模式**：镜像里已经装了 redis-server（官方源），由 supervisord 托管，配置在 `/etc/redis-blue-mail.conf`——只 bind `127.0.0.1`、不映射端口、AOF 落在 `/data/redis`。rspamd 通过 `BLUE_MAIL_REDIS_ADDR=127.0.0.1:6379` 连它。**整个服务仍然只有一个容器。**


`BLUE_MAIL_REDIS_ADDR` 留空时回退到 `127.0.0.1:6379`。

Bayes 的自动学习用的是 Rspamd 原生 `autolearn`，不需要外部脚本跑 `rspamc learn_*`：

| 参数 | 值 | 含义 |
|---|---|---|
| `spam_threshold` | 12.0 | 分数 ≥ 12 当 spam 学 |
| `junk_threshold` | 6.0 | 已进垃圾箱且 ≥ 6 当 spam 学 |
| `ham_threshold` | 1.0 | 分数 ≤ 1 当 ham 学 |
| `check_balance` | true | 保持 spam/ham 学习量平衡 |

门槛刻意定得比 `add_header`(6) 高：6~12 是"不确定"区间，拿这区间去训练等于把自己的犹豫当标准答案。

`min_learns = 200`，所以在攒够样本之前 Bayes 一个分都不出——**这是设计如此，不是没配上**。

验证：

```bash
docker compose exec blue-mail rspamc stat | grep -E "learned|learns"
docker compose exec blue-mail redis-cli info keyspace
```

灰名单（greylist）现在也具备条件了，但它会延迟首次通信的陌生发件人几分钟，默认仍然关着（`actions.conf` 里 `greylist = 999`）。要开就把这个值调到 4~5。

## Linux.do SSO

1. 确认 `BLUE_MAIL_PUBLIC_BASE_URL` 是用户实际访问的 HTTPS 地址。
2. 前往 [Connect.Linux.Do](https://connect.linux.do/) 的“我的应用接入 > 申请新接入”创建应用。
3. 使用管理后台“系统设置 > 安全”中显示的只读地址作为回调地址，格式为：

```text
https://你的站点/api/auth/linuxdo/callback
```

4. 在同一区域填写 Client ID、Client Secret，开启“Linux.do 登录”；按需独立开启“允许 Linux.do 用户注册本站账号”。

Client Secret 保存在现有 `system_settings` 中，接口和前端只显示“已配置”状态，后续留空保存不会清除。关闭 SSO 不会删除 `oauth_identities` 中已有绑定。既有用户应先使用本站邮箱密码登录，再在个人设置中绑定；系统不会按 Linux.do 用户名自动匹配本站账号。启用了本地 TOTP 的用户通过 SSO 登录时仍需输入 TOTP。

## 邀请码注册

在管理后台“系统设置 > 安全”开启“邀请码注册”，然后在同一区域创建邀请码并设置可用次数。邀请码会完整保存在数据库中，管理员之后仍可查看和复制；每次普通账号注册成功会原子扣减一次。普通“开放注册”开启时不要求邀请码，两种开关都关闭时普通注册入口不可用。Linux.do 注册不受邀请码开关影响。

## 邮件服务边界

- Postfix 读取 `/data/blue-mail.db` 中的 `domains`、`mailboxes`、`aliases`。
- Dovecot 读取同一个 SQLite 数据库进行邮箱认证，并使用 `/var/mail/vhosts` 作为 Maildir 根目录。
- 第三方客户端可使用 IMAP SSL `993`、POP3 SSL `995`、SMTP SSL `465` 或 Submission `587`。
- Rspamd 通过 milter 接入 Postfix，负责 DKIM 签名和垃圾邮件标记。
- Rspamd 会周期性从 SQLite 导出域名 DKIM 私钥到容器内 `/var/lib/rspamd/dkim`。
- 后台“别名转发”是 Postfix 地址别名投递；用户收件箱保留邮件后再自动转发，请先在“个人设置 → 收件规则”中通过验证码验证目标邮箱，再添加“自动转发到”动作。历史邮件、自动生成邮件和已自动转发邮件不会再次转发。
- Go API 是 Webmail 和管理后台入口；浏览器不直接连接 SMTP/IMAP/POP3。
- Go API 会读取 `BLUE_MAIL_MAILDIR_ROOT=/var/mail/vhosts`，周期扫描 Maildir，把 Postfix/Dovecot 入站邮件同步成 Webmail 索引。
- 第三方客户端可通过 LapisMail API 提供的 SMTP `465/587` 发信；Webmail/API 和第三方客户端的“已发送”都由 API 写入，外发投递进入发送队列并由 API worker relay/retry，客户端后续 IMAP APPEND 到 Sent 会按 `Message-ID` 去重。
- 用户可在个人邮箱管理中接入外部 IMAP 账号；默认关闭，可在后台“系统设置 > 外部 IMAP”开启并配置密钥/OAuth。本地存储模式会同步到 LapisMail，远端直连模式每次从远端读取。启用前必须配置外部 IMAP 密码加密密钥，默认不允许连接 localhost / 内网 / link-local IMAP 主机。Gmail / Microsoft 365 / Outlook OAuth2 需要在对应控制台配置回调地址：`/api/external-imap-oauth/gmail/callback` 或 `/api/external-imap-oauth/outlook/callback`。
- send-as v1 支持本人邮箱、启用的别名转发 source 指向本人邮箱，或数据库表 `send_as_grants` 中显式授权的地址。

## 域名与证书（后台配置）

首次安装不需要域名。安装时可用 `BLUE_MAIL_PUBLIC_BASE_URL` 设定初始访问地址。部署后可由超级管理员在后台 `/admin` 的「域名证书」中修改访问地址和主机名，保存到数据库的设置优先于环境变量。证书来源和自动续期也在该页设置。

- 访问地址：没证书时写 `http://<IP>`；签好证书后改成 `https://域名`（匹配配置主机名的 80 请求会跳转至 HTTPS）。
- 证书来源三选一：「无（仅 HTTP）」、「手动上传 PEM」（证书链叶子证书在前，加私钥）、「ACME 自动签发（Let's Encrypt）」。ACME 选验证方式：
  - **HTTP-01**（推荐，不需要任何 DNS 凭据）：要求证书域名的 A/AAAA 记录已指向本机，且 80 端口从公网可达。签发时 API 把校验文件写进 `./data/acme/.well-known/acme-challenge/`，由同一容器的 nginx 在 80 端口给出。
  - **DNS-01**：选服务商（Cloudflare、阿里云 DNS、腾讯云 DNSPod）填 API Token。Token 格式：Cloudflare 为 API Token；阿里云为 `AccessKeyId:AccessKeySecret`；DNSPod 为 `SecretId:SecretKey`。公网 80 端口不通时可用。切换 DNS 提供商需要重新填写凭据。两种验证方式都应填写具体主机名，后台拒绝含 `*` 的域名。
- 续期：保存 ACME 设置后需点击「续期」立即申请。启用自动续期后，服务启动时检查一次，此后每天检查，进入到期前 30 天窗口时续期。ACME 只能签发给域名，不能给 IP。
- 证书私钥与 DNS Token 需要 `BLUE_MAIL_NOTIFICATION_SECRET_KEY`。未配置时保存会被 400 拒绝。
- 手动上传或签发成功后，证书链与私钥写到宿主机 `./data/tls/fullchain.pem` 与 `./data/tls/privkey.pem`（私钥权限 0600），随即由容器内的 `blue-mail-tls-apply` 渲染 nginx 配置、reload nginx，并把同一份证书写给 Postfix 与 Dovecot。

### HTTP-01 端口检测

Web 内部接口 `GET /api/admin/domain-certificate/port-status` 需要登录和 `admin.settings.view` 权限。无需参数，每次请求重新检测，响应禁止缓存。未登录返回 401，权限不足返回 403。检测未通过仍返回 200，例如

```json
{"httpPort":8080,"httpsPort":8443,"http01Available":false,"reason":"port_80_required"}
```

`httpPort` 和 `httpsPort` 是配置的宿主端口。每次检测尝试从 80 端口读回临时挑战文件，随后清理文件。默认映射检查本机回环地址，失败时 `reason` 为 `challenge_unreachable`。HTTP 已改端口时，须将公网 80 的 `/.well-known/acme-challenge/` 路径转发到实际 HTTP 入口，并配置可公开解析的站点域名。无法确认转发时返回 `port_80_required`。检测通过时 `http01Available` 为 `true`，`reason` 为空字符串。前端可在证书页定期复查，恢复后重新启用 HTTP-01。

本机检测无法验证外部防火墙，代理不支持从内网访问公网地址时也可能检测失败。检测不会发起签发或改变续期策略。裸机继续使用原有 Nginx 和证书工具，端口设置只用于描述 Web 入口，API 监听地址仍由 `BLUE_MAIL_ADDR` 控制。

### 443 与证书的生效方式

[默认 Compose](docker-compose.yml) 不挂载宿主站点文件。容器启动和后台更新证书时，[tls-apply.sh](all-in-one/tls-apply.sh) 根据证书状态选择 [HTTP](all-in-one/nginx-http.conf) 或 [HTTPS](all-in-one/nginx-https.conf) 模板，写入 `/etc/nginx/conf.d/default.conf`。两份模板都引用 [nginx-app.conf](all-in-one/nginx-app.conf)。

如果旧 override 绑定了站点文件，脚本可能无法替换目标，额外的 443 站点也可能冲突。升级前备份并迁移自定义规则，移除冲突的站点挂载。在项目目录沿用原 Compose 文件组合执行 `docker compose up -d --force-recreate`，再用 `docker compose exec blue-mail nginx -t` 验证。

网页证书和邮件证书是同一份文件（`./data/tls/`），不需要两处分别配置：

- 容器启动时，`blue-mail-tls-apply` 检查 `./data/tls/` 有没有证书。无可用证书时网页只走 HTTP，Postfix 和 Dovecot 使用镜像自带的 snakeoil。API 的 465/587 默认监听，TLS 握手仍需 API 配置路径上的可读有效证书。
- 在 `/admin` 保存证书或签发成功后，API 调用同一个脚本：切到 `nginx-https.conf`（443 TLS，80 仅匹配配置主机名时跳转）、`nginx -s reload`、`postconf smtpd_tls_*`、`dovecot ssl_server_*` 并 reload。**不需要重启容器**。
- 提交端口 465/587 由 API 自己监听，证书按 mtime 热载，证书换掉后下一个连接就是新证书。
- 想把证书放在别处（例如宿主 `/etc/letsencrypt`）：挂载进容器并在 `.env` 填 `BLUE_MAIL_TLS_CERT_FILE` / `BLUE_MAIL_TLS_KEY_FILE`。API 默认读取 `/data/tls/`。容器脚本优先选用 `/data/tls/` 下可读的文件对，验证失败会回退到 HTTP 和 snakeoil。改用外部证书时应避免遗留后台生成的文件对，并核对 API、Nginx、Postfix、Dovecot 的证书一致。
- 宿主 nginx/Caddy 反代容器 80 的老做法仍然可用（外层覆盖客户端提供的转发头，限制容器 HTTP 直连，将 `BLUE_MAIL_TRUSTED_PROXY_COUNT` 设为实际可信代理层数，含容器 Nginx），但现在不是必需的了。

用 `docker compose logs blue-mail | grep 'tls:'` 查看启动时的判定，用 `docker compose exec blue-mail postconf myhostname smtpd_tls_cert_file` 核对 Postfix 主机名和证书路径。

## SMTP 发信排查

单容器部署时，Webmail 发信默认提交给同容器内的 Postfix：

```env
BLUE_MAIL_SMTP_HOST=127.0.0.1
BLUE_MAIL_SMTP_PORT=25
BLUE_MAIL_SMTP_REQUIRE_TLS=false
```

如需把上游服务商或 DSN 处理器的最终送达、退信、投诉、拒收事件写回开放 API，请设置：

```env
BLUE_MAIL_DELIVERY_WEBHOOK_SECRET=replace-with-a-long-random-secret
```

回调地址、签名算法和事件格式见仓库中的 `docs/API.md` 与 `docs/openapi.json`。该接口未配置密钥时返回 `503`。

如需把状态变化主动推送到集成方，可额外设置：

```env
BLUE_MAIL_STATUS_WEBHOOK_URL=https://integration.example.com/hooks/blue-mail
BLUE_MAIL_STATUS_WEBHOOK_SECRET=replace-with-another-long-random-secret
BLUE_MAIL_STATUS_WEBHOOK_ALLOW_PRIVATE_HOSTS=false
```

事件先写入数据库 outbox，再由后台 worker 投递；非 2xx 响应会按退避策略重试，最多 10 次。默认只允许公网 HTTPS，禁止重定向、URL 用户信息和私网/本机目标。只有可信内网或本地测试才应开启 `BLUE_MAIL_STATUS_WEBHOOK_ALLOW_PRIVATE_HOSTS`。

如需启用用户级 Telegram 收件通知，先配置独立的加密主密钥：

```env
BLUE_MAIL_NOTIFICATION_SECRET_KEY=replace-with-a-long-random-secret
```

该值不需要向 Telegram 申请：它是部署级 AES-GCM 根密钥，也用于保护 TOTP、证书等加密配置。请在部署机使用密码学安全随机源生成并写入 `.env`（PowerShell：`$b = New-Object byte[] 32; [Security.Cryptography.RandomNumberGenerator]::Fill($b); [Convert]::ToBase64String($b)`；OpenSSL：`openssl rand -base64 32`），然后执行 `docker compose up -d` 重建容器。务必备份并限制 `.env` 权限；更换或丢失此密钥会使已有 Token 无法解密。出于密钥分层和轮换安全，系统不会通过后台 UI 保存该根密钥。

重启服务后，拥有“管理收件规则”权限的用户可在“个人中心 > 收件规则”中填写自己的 Bot Token 和 Chat ID，并把“发送 Telegram 通知”添加为规则动作。Token 使用该主密钥加密后保存；更换或丢失主密钥会导致已有 Token 无法解密。通知先写入 outbox，再异步投递并按退避策略最多重试 10 次。

如果发送队列里出现 relay 失败，通常是 Postfix 会话被中断或外部 SMTP 配置错误。优先检查：

```bash
docker compose exec blue-mail postconf -M smtp/inet
# SMTP 提交 465/587 由 LapisMail API 提供，不再由 Postfix 监听。
docker compose exec blue-mail sqlite3 /data/blue-mail.db "select key,value from system_settings where key in ('smtpHost','smtpPort','smtpRequireTls') order by key;"
docker compose exec blue-mail sqlite3 /data/blue-mail.db "select status,attempt_count,last_error from send_queue order by created_at desc limit 10;"
docker compose logs --tail=200 blue-mail
docker compose ps
```

容器内没有 `supervisorctl` 的 unix socket（supervisord 以 `-c conf.d/blue-mail.conf` 启动），进程状态用 `docker compose ps` 的 health 或 `docker logs` 判断。

确认后台“系统设置”里没有把本机 Postfix 的 `SMTP Require TLS` 打开；本机 `127.0.0.1:25` 必须保持 TLS=false。

## 数据库

随附邮件栈使用 SQLite。Postfix、Dovecot 和 DKIM 导出读容器内的 `/data/blue-mail.db`（宿主 `./data/blue-mail.db`），不要单独改 API 的驱动或 DSN。备份时使用前面的冷备脚本，勿在运行中单独复制数据库文件。外部数据库改用 SQLite 需迁移并校验数据，仓库没有自动转换脚本。

## 生产注意

- 建议在服务器或边缘网关配置 HTTPS。
- 云厂商通常默认封禁 25 端口，需要单独申请解封。
- 单实例 SQLite 之上不要再起多个 API 副本共享同一个库文件。

## 健康检查

API 提供三个无需认证的健康端点，响应不会包含数据库 DSN、文件路径或底层错误：

- `GET /livez`：只表示 API 进程仍在运行，始终不检查外部依赖，适合作为 Kubernetes liveness probe。
- `GET /readyz`：检查数据库连接、schema 初始化/外部数据库版本、附件与 Maildir 目录，以及所有实际启用的后台 worker；任一检查失败返回 `503`，适合作为 readiness probe 和负载均衡摘流量依据。
- `GET /healthz`：保留给旧部署的兼容入口，语义与 `/readyz` 相同。

Compose 已为单容器配置 healthcheck，检查 API readiness、Nginx、Postfix、Dovecot、Rspamd、Redis 和递归 DNS。初次启动或数据库迁移期间短暂显示 `starting` 属正常现象。
