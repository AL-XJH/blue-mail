# LapisMail API

LapisMail exposes versioned integration APIs under `/api/open/v1`. The original `/api/open` paths remain compatibility aliases.

这些接口用于外部系统集成，稳定版本入口为 `/api/open/v1`。原 `/api/open` 路径继续作为兼容别名。它们不是匿名公开接口，集成接口使用 API Token，投递事件回调使用签名且没有不带版本的别名。会话认证接口单独列出。

Machine-readable OpenAPI 3.1 contract: [`docs/openapi.json`](./openapi.json).

机器可读的 OpenAPI 3.1 契约见 [`docs/openapi.json`](./openapi.json)。

## Base URL

All API endpoints are relative to your LapisMail instance:

所有接口地址都相对于你的 LapisMail 实例：

```
https://your-instance.example.com
```

## HTTP Status Codes

The API uses standard HTTP status codes:

接口使用标准 HTTP 状态码：

| Code 状态码 | Meaning 含义 |
|------|---------|
| `200 OK` | Request succeeded / 请求成功 |
| `201 Created` | Resource created successfully / 资源创建成功 |
| `206 Partial Content` | Partial attachment / 返回附件指定范围 |
| `304 Not Modified` | Attachment unchanged / 附件未修改 |
| `400 Bad Request` | Invalid request parameters or validation error / 请求参数无效或校验失败 |
| `401 Unauthorized` | Authentication failed / Token、会话或回调签名验证失败 |
| `403 Forbidden` | Access denied / 权限或角色不足，或请求来源不符 |
| `404 Not Found` | Resource does not exist / 资源不存在 |
| `409 Conflict` | Idempotency key conflict or concurrent status change / 幂等键冲突或状态并发变化 |
| `413 Payload Too Large` | Payload exceeds limit / 请求内容过大 |
| `416 Range Not Satisfiable` | Invalid attachment range / 附件请求范围无法满足 |
| `429 Too Many Requests` | Rate limit exceeded / 超过频率限制 |
| `500 Internal Server Error` | Server error / 服务器错误 |
| `503 Service Unavailable` | Service unavailable / 服务不可用 |
| `507 Insufficient Storage` | Insufficient storage / 存储空间不足 |

Validation failures — including a duplicate domain name — return `400 Bad Request`, not `409`.

校验失败（包括域名重复）会返回 `400 Bad Request`，而不是 `409`。

## Permission Group Fallback / 权限组回退规则

- Non-admin users without custom groups use the regular-user group. Explicit custom groups replace that fallback; their permissions are combined by union and their quota limits retain the existing merge rules (zero means unlimited).
- 未分配自定义组的普通用户使用“普通用户”默认组；已分配自定义组时，仅合并显式分配的组，不再叠加默认组。多组功能权限取并集，配额沿用原有合并规则（数值 `0` 表示不限额，而不是禁止使用）。
- A group with no permissions does not grant access to protected mail or admin APIs. It does not deny permissions granted by another explicit group, disable the account, or block public login pages.
- 零功能组不授予受保护的邮箱或后台 API 权限，但不会否决另一个显式组授予的权限，也不等同于停用账户或禁止访问公开登录页。已有登录会话和 API Token 在后续请求中使用最新权限。

**Upgrade note / 升级注意：** existing custom-group users no longer inherit regular-user permissions or higher default quotas. Before upgrading, explicitly add required permissions and quotas to their custom groups. This authorization tightening does not delete existing mailboxes or messages.

现有自定义组用户升级后不再继承普通组的功能权限或较高配额。升级前应核对并在自定义组中显式补齐所需权限与配额；该权限收紧不会删除已有邮箱或邮件。

## 备份与恢复

These session-authenticated routes require an actual super administrator (`user.role=admin`), not a permission group with `admin.settings.*`. They are not part of the bearer-token `/api/open/v1` API described by `openapi.json`.

以下接口仅允许真正的超级管理员，普通系统设置管理员不能调用；所有响应均不回显凭据。启用步骤及密钥说明见 [部署指南中的后台加密备份](../deploy/README.md#后台加密备份)。已接通 SQLite 在线快照、每日计划、Drive OAuth、既有密文上传及历史，以及远端发现和隔离恢复。可选主机维护交接只接受预批准计划 ID 和已认证恢复任务，不给 API Docker socket 或任意命令权限；操作、停服及覆盖由独立 root helper 控制。

| Endpoint | Semantics / 语义 |
|------|---------|
| `GET /api/admin/backups/destinations` | `{encryptionConfigured, maxKeepLast, revision, items}`，仅返回配置元数据和凭据存在标志 |
| `POST /api/admin/backups/destinations` | 新增独立地点；传入当前 `revision` 及完整初始凭据，成功 `201` |
| `POST /api/admin/backups/destinations/{id}` | 更新地点；传入当前 `revision`，同地址下凭据留空保留，类型不可变 |
| `DELETE /api/admin/backups/destinations/{id}` | JSON body 为 `{revision}`；仅删除配置，不删除远端备份 |
| `GET /api/admin/backups/artifacts` | `{available, items, maxBytes, skippedCount}`，仅列出宿主机发布的认证密文目录；不接收文件路径 |
| `GET /api/admin/backups/capabilities` | `{onlineBackupAvailable, restoreAvailable, discoveryAvailable, restoreMaxBytes, driveOAuthAvailable, encryptionMode?, recipient?, reason?}`；独立发现不依赖本地归档目录，恢复大小上限以 `restoreMaxBytes` 为准；Drive 标志仅表示 OAuth 客户端配置可用，地点是否授权看 `credentialsSet`；不返回密码、私钥、客户端 secret 或本地路径 |
| `GET /api/admin/backups/encryption` | `{mode,configured,passwordSet,recipient,revision}`；`mode` 仅为 `password`；未设置密码（含旧公钥配置）时 `configured/passwordSet=false`、`recipient=""`，初始无记录的 `revision="0"`；设置后 `recipient` 为不透明密码配置代，不返回密码 |
| `POST /api/admin/backups/encryption` | `{revision,mode,password,confirmPassword,currentPassword?}`；仅接受 `mode=password`，管理员须自行输入并确认新密码；已有密码时修改须原备份密码；不自动生成密码，不接受切换到公钥模式 |
| `GET /api/admin/backups/schedules` | `{revision, items}`，每地点独立计划，返回启停、执行周期及适用参数、IANA 时区、下次触发、最近入队 ID 和安全错误码；不返回私有锚点、配置代或凭据 |
| `POST /api/admin/backups/destinations/{id}/schedule` | `{revision,destinationsRevision,expectedRecipient,enabled,timezone,period?,time?,minute?,weekdays?,dayOfMonth?,interval?,unit?}`；周期参数见下文，启用前绑定当前加密配置及地点配置，CAS 防陈旧更新 |
| `POST /api/admin/backups/destinations/{id}/retention` | `{revision, keepLast, confirm}`；`keepLast` 为 0–100，0 禁用旧备份清理，正数须 `confirm=true`；地点配置版本须匹配，成功 `200 {ok:true}` |
| `GET /api/admin/backups/drive/client` | 返回 `{source,configured,editable,clientId,clientSecretSet,revision,redirectUri}`；来源为 `environment/database/none`，不返回 Client Secret |
| `POST /api/admin/backups/drive/client` | `{revision,clientId,clientSecret}`；仅未由环境变量管理时可写，加密保存后即时生效；同 Client ID 可留空保留密钥，换 ID 必须填写新密钥；成功 `200 {ok:true}` |
| `POST /api/admin/backups/destinations/{id}/drive/authorize` | `{revision}`，返回固定 Google `authorizationUrl`；不接受客户端令牌、私钥或回调 URL |
| `GET /api/admin/backups/drive/oauth/callback` | 同发起超级管理员会话完成授权；单次 state/PKCE，成功或失败均重定向固定管理页，不回显 provider 信息 |
| `POST /api/admin/backups/snapshots` | `{destinationIds, requestId, destinationsRevision, expectedRecipient}`；须已自设备份密码，绑定当前密码配置代并入队，立即返回 `202` 及任务，不接受本地路径或私钥 |
| `POST /api/admin/backups/discoveries` | `{destinationId, destinationsRevision, requestId, sourceFolderId?}`；单地点后台读取认证云索引，立即返回 `202` 的 `kind=discover` 任务；仅 Drive 可显式选原文件夹，不修改地点配置 |
| `GET /api/admin/backups/jobs/{id}/discovery?cursor=...` | 仅成功且 ready 的发现任务可读；每页最多 32 条 `{id,originalDestinationId,objectKey,sha256,bytes,completedAt}`，服务端返回 `nextCursor`，最多 128 条；游标不能跨任务 |
| `POST /api/admin/backups/restores` | `{sourceJobId,destinationId,expectedSHA256,destinationsRevision,requestId,encryptionMode?,identity?,backupPassword?,password,twoFactorCode?,confirm}`；`encryptionMode=key`（默认）用 `identity`，`password` 模式用 `backupPassword`，不可混传；`password` 字段始终是当前管理员重新认证密码；从发现结果恢复再附 `discoveryEntryId`；绝不接受对象名、endpoint 或本地路径 |
| `GET /api/admin/backups/maintenance/plans` | `{available,items:[{id,templateSHA256,driver,queueQuarantine}]}`；仅返回 root helper 预批准计划的安全元数据；未配置/不可用时 `200 {available:false,items:[]}`，不返回 socket、路径或密钥 |
| `POST /api/admin/backups/maintenance/requests` | `{sourceJobId,planId,templateSHA256,requestId,password,twoFactorCode?,confirm:true}`；源必须为成功、ready、未取消的在线恢复任务，driver 与计划匹配；密码/TOTP 重新认证和限流后提交本地主机 helper，返回 `202` 安全状态；不接受私钥、路径、命令、UID/GID 或 DSN |
| `GET /api/admin/backups/maintenance/requests/{id}` | 查询 helper 的持久安全状态 `{version,id,planId,webJob,state,phase,errorCode?,createdAt,updatedAt,progress?:{step,startedAt}}`；仅当前超级管理员会话，不依赖原恢复数据库仍保留旧任务或原发起人会话 |
| `GET /api/admin/backups/jobs?cursor=...` | `{items,nextCursor,skippedCount,total,statusCounts}`，按创建时间和 ID 倒序，每页最多 10 条；沿用原筛选条件传回游标 |
| `GET /api/admin/backups/queue` | `{active,activeLeaseExpired,pending,queueLimit,queueSlots,restoreBusy}`，只读队列快照，`active` 可为 null |
| `POST /api/admin/backups/destinations/{id}/schedule/preview` | 使用保存计划的请求体，返回 `{enabled,timezone,period,items:[{runAt,localTime}]}`，预览五次触发 |
| `POST /api/admin/backups/destinations/{id}/retention/preview` | `{revision,keepLast}`，返回候选条数、字节数、待处理数及截断标志 `hasMore` |
| `POST /api/admin/backups/restores/preflight` | `{sourceJobId,destinationId,expectedSHA256,destinationsRevision,discoveryEntryId?}`，返回 `{sourceKind,bytes,encryptionMode,workspaceSlots,workspaceLimit,remoteVerified:false}` |
| `POST /api/admin/backups/maintenance/requests/preflight` | `{sourceJobId,planId,templateSHA256,requestId}`，返回 `{id,sourceJobId,archiveCreatedAt,plan,workspaceVerified:false}` |
| `POST /api/admin/backups/jobs/{id}/resume/preflight` | `{destinationsRevision}`，返回 `{jobId,artifactBytes,targets,remainingAttempts,queueSlots,contentVerified:false,remoteVerified:false}` |
| `GET /api/admin/backups/jobs/{id}/delete/preview` | `{jobId,kind,copies,candidateBytes,blocked,remoteVerified:false}`，仅按本地记录计算删除计划 |
| `POST /api/admin/backups/jobs` | `{artifactId, destinationIds, requestId, destinationsRevision}`，校验后入队并立即返回 `202` 及任务，不在 HTTP 请求中上传 |
| `GET /api/admin/backups/jobs/{id}` | 查询任务及逐地点结果；`?download=1` 下载同一脱敏 JSON 报告 |
| `POST /api/admin/backups/jobs/{id}/cancel` | 返回 `202`；排队任务移出队列，运行任务异步取消，不删除远端对象 |
| `POST /api/admin/backups/jobs/{id}/resume` | `{destinationsRevision}`；返回 `202` 及任务，仅续传符合条件的失败密文目标，保留已成功结果；限制见下文 |
| `DELETE /api/admin/backups/jobs/{id}` | 仅终态任务；先对每个已成功副本完整回读校验再条件删除远端对象，全部拿到终态回执后删任务行与发现分页；恢复任务记录不可删，排队/执行中返回 `409`，远端删除失败返回 `502` 且保留记录 |

任务历史可按 `kind/status/destinationId/artifactId/sourceJobId/discoveryEntryId/ready/canResume/copyState/indexState/retentionState` 筛选。历史与发现结果均支持 `from/to/sha256/minBytes/maxBytes`，时间和字节区间均含边界，日期按 UTC 日处理。历史按任务创建时间筛，发现结果按远端收据时间筛。预检和预览不执行远端读写或生产切换。

并发修改返回 `409`，错误/缺失加密密钥返回 `503`，无效配置返回 `400`，数量或配置体积达到上限返回 `413`。改变远端地址须重新填写完整凭据；更新 S3 密钥对时不会保留旧会话令牌。

备份新密码须为 8–128 个 Unicode 字符（按码点计数）、非全空白且不含控制字符，首尾空格不修剪；当前备份密码错误返回 `403`。密码通过 `BLUE_MAIL_BACKUP_SECRET_KEY` 加密后保存在既有 `system_settings`；GET 仅返回状态与不透明配置代。未设置密码时不能新建或启用计划备份，即使旧 `.env` 仍有 `BLUE_MAIL_BACKUP_RECIPIENT` 也不会自动启用或生成密码。更换密码只影响新归档，旧归档不会自动改密，仍需当时的历史密码或 age 私钥；历史公钥归档恢复及原始 CLI 显式公钥参数仍兼容。密码归档可用 CLI `restore --password-file` 跨服务器离线解密，但云端自动发现仍要求原索引主密钥与云端访问权限；`BLUE_MAIL_BACKUP_SECRET_KEY` 是加密配置/索引认证主密钥，不是归档恢复密码，备份密码不能替代索引信任。

8–128 字符限制仅用于新设置或修改的密码；旧规则下已保存的密码继续可读、可执行备份及验证旧密码，历史归档恢复也不受新长度限制影响。字符按 Unicode 码点计数，不按 UTF-8 字节或浏览器 UTF-16 长度计数，不进行 Unicode 归一化。

计划 `period` 省略时兼容旧 `daily`；仅提交所选周期适用的字段：

| period | 周期参数与语义 |
| --- | --- |
| `daily` | `time:"HH:MM"`，按 `timezone` 每日执行 |
| `hourly` | `minute:0..59`，每个本地小时的指定分钟；重复小时只选早一次 |
| `weekly` | `time` 与 `weekdays:[0..6]`，0 为星期日，至少一天，不可重复 |
| `monthly` | `time` 与 `dayOfMonth:1..31`；月份不足所选日时取月底 |
| `interval` | `interval` 与 `unit:"minutes"|"hours"|"days"`；分别为 5–527040 分钟、1–8760 小时或 1–366 天，以服务端新配置锚点计算固定时长，首轮在一个完整间隔后执行 |

所有周期仍要求明确 IANA `timezone`，`hourly/interval` 可省略 `time`；固定间隔按绝对时长计算，不受 DST 影响。客户端不能提交 `anchorAt`。暂不支持秒级计划、任意 cron 或脚本。保存新计划不会立即创建备份；立即执行复用 `POST /api/admin/backups/snapshots`，可在计划关闭时单地点手动创建，不改变计划游标。去重以地点、配置代和实际 UTC 触发点为准；错过多期只补最近一期，队列满时保留未消费的触发点。

上传任务最多选择 16 个已启用地点，`requestId` 为 16–80 个字母、数字、`_` 或 `-`，同一用户、同一 ID 和同一请求重试不重复建任务；更换请求内容返回 `409`。地点版本必须来自当前列表；最多 16 个待执行任务，队列满返回 `429`。逐地点失败不是 HTTP 入队失败，需查询任务结果。取消/进程中断时远端可能已接收数据，不能把取消当作回滚。地点列表的 `lastSuccessAt` 仅代表同一配置下最近被远端接受的上传，不代表恢复演练通过。

续传仅接受 `failed/partial/interrupted`、未请求取消、存在传输检查点且仍有失败密文目标的非恢复任务，每个任务最多续传 10 次。服务端重新验证本地认证密文、当前地点版本、失败目标配置及检查点；目标须仍启用，Drive 须仍授权。已进入排队或运行的续传请求重试返回同一任务。不符合续传条件返回 `409 backup_resume_unavailable`；仅恢复索引发布失败而密文全部成功时不能通过此接口重发索引。

逐地点结果可包含 `index_state`（`succeeded` 或 `failed`）和安全分类 `index_error_code`，表示密文完整回读后认证云端恢复索引的发布结果；它们与密文的 `state/object_key/completed_at` 分开。索引失败仍保留成功密文收据，任务报告 `partial` 和 `recovery_index_publish_failed`，该地点不执行本轮旧备份清理。旧任务没有这些字段，不追认为已发布独立恢复索引。索引主密钥和 HMAC 派生材料不进入响应。

自动清理和清理预览按同一规则选取要保留的历史副本。已确认发布恢复索引的副本优先，未记录索引状态的旧回执可补足剩余保留名额。同一优先级按工件发布时间从新到旧保留。索引明确失败或删除结果未确认的副本不占名额。合格副本不足以达到 `keepLast` 时，跳过自动清理。写入待删除回执前和发起远端删除前均复核当前策略与授权。检测到变更时停止清理，已经确认的远端结果仍会记账。

重新上传旧工件时，本轮不会删除发布时间更晚的快照，因此远端可能暂时多于 `keepLast` 份。相同工件的多份副本按上传完成时间区分。预览假设此刻发布并上传一份新快照，候选项的 `completedAt` 仍表示该副本的上传完成时间。

发现任务复用队列、跨进程租约、取消和中断处理，`phase=queued/discovering/completed`，返回 `discovery:{count,ready,sourceFolderId?}`。结果按 32 条独立加密分页，只在成功完成后开放，失败不返回部分库存。发现不改变最近上传成功时间或触发清理；从其条目恢复仍验证当前地点配置、签名来源、摘要/字节数和重新认证。Drive 保留索引原地点 ID 与原 folder，用当前已授权凭据下载，不把新配置 ID 当作旧媒体归属。索引认证仅证明观察到历史收据，不证明列表完整、最新或文件当前仍存在。

维护请求的 host ID 是 `SHA256(UTF8(user.id + ":" + requestId))` 的前 16 字节小写 hex，不带前缀；客户端应在 POST 前持有它，响应丢失后查询同一 ID，不自动重新 POST。`409 backup_maintenance_conflict` 表示原批准摘要/请求不匹配，`404 backup_maintenance_not_found` 不表示已回滚或安全失败，未知 helper 错误统一 `503 backup_maintenance_unavailable`。状态 `state` 仅为 `queued/preparing/maintaining/succeeded/failed/needsRecovery`，`phase` 仅为 `queued/preparing/importing/maintenance/completed/interrupted`；不能把已排队或 Web 验证完成当成生产切换成功。可选 `progress` 只返回固定阶段 `step` 与该阶段起始时间 `startedAt`，不返回执行器日志、主机路径或文件名；旧 helper/历史记录省略时以 `phase` 降级显示。阶段为 `queued/checking-source/copying/checking-copy/importing/preflight/stopping/installing/validating/committing/starting/health-check/rolling-back/recovering-original/completed`；数据库类型和失败恢复路径可跳过不适用阶段，阶段序号不代表百分比或剩余时间。主机停服会导致 API 短时不可达，安装会撤销旧会话；断连时客户端应明确显示最后已知状态与时间，不能把本地计时器当作实时进度。仅重试 GET，重新登录后才可继续认证查询；401、404 或网络恢复均不能视为切换成功。默认 Compose 的挂载不满足当前维护预检要求，详见[主机维护计划](./backup.md#主机维护计划)。

新建备份复用同一队列与资源限额，不另开无限并发 worker。任务 `kind` 为 `upload`、`snapshot`、`restore` 或 `discover`，`status` 沿用排队/运行/终态。`phase` 是阶段而非百分比：备份/上传使用 `queued/collecting/encrypting/uploading/retaining/completed` 中适用的阶段，隔离恢复使用 `downloading/decrypting/completed`，发现使用 `queued/discovering/completed`。snapshot 未生成归档时 `artifact.id` 为空，不应展示虚假的 SHA 或时间；生成后才附入经过认证发布的 artifact。`summary` 只包含日期、计数、字节及备份运行态清理标志，不含原始清单、来源路径、邮件 ID 或凭据。所有运行阶段可请求取消；配置变化后排队任务不会悄悄更改加密目标，而会失败要求重新确认。

## Health Endpoints / 健康检查

Health endpoints do not require authentication and never include database DSNs, storage paths, or underlying errors in their responses.

健康检查接口无需认证，响应不会包含数据库 DSN、存储路径或底层错误。

| Endpoint | Semantics / 语义 |
|------|---------|
| `GET /livez` | Process liveness only; returns `200` while the API process can serve HTTP / 仅检查 API 进程存活，能处理 HTTP 时返回 `200` |
| `GET /readyz` | Checks database, schema, storage, and enabled workers; returns `503` when unavailable / 检查数据库、schema、存储和已启用 worker，不可用时返回 `503` |
| `GET /healthz` | Backward-compatible alias of `/readyz` / `/readyz` 的向后兼容别名 |

响应为 `{ok,time,status}`，就绪检查可附 `checks`。存活状态为 `alive`，就绪状态为 `ready`（200）或 `not_ready`（503）。

## Error Responses

Handler errors normally return this JSON structure. File responses, router errors and reverse proxies can use other formats.

业务处理错误通常返回下面的 JSON 结构。附件响应、路由错误和反向代理可能使用其他格式。

```json
{
  "error": "error message"
}
```

大多数请求体会拒绝未知字段并返回 `400`。签名投递回调允许第三方额外字段。

Examples:

示例：

```json
{
  "error": "api token required"
}
```

```json
{
  "error": "domain not found"
}
```

```json
{
  "error": "localPart is required"
}
```

## Authentication

Bearer-authenticated Open API operations use this header.

Bearer 接口按以下方式传入 API Token。

```http
Authorization: Bearer lq_xxx
```

Create tokens in **Profile / API Token**. The plain token is shown only once after creation, so store it securely and revoke it if it may have leaked.

请在 **个人中心 / API Token** 中创建 Token。明文 Token 只会在创建后显示一次，请安全保存；如果怀疑泄露，应立即撤销并重新创建。

Created token example:

创建后的 Token 示例：

```json
{
  "token": "lq_xxx"
}
```

Tokens created without a custom expiration default to 90 days. You can disable or revoke tokens from the same profile page.

如果没有自定义到期时间，Token 默认 90 天后过期。你可以在同一个个人中心页面中禁用或撤销 Token。

Each token has independent scopes. Scopes only reduce the permissions of the owning user; they never grant permissions the user does not already have. Existing tokens created before scope support are migrated to `*` for compatibility.

每个 Token 都有独立 scope。scope 只会收缩 Token 所属用户已有的权限，不会授予用户原本没有的权限。scope 功能上线前创建的 Token 会迁移为 `*`，以保持兼容。

| Scope | Purpose |
|---|---|
| `domains:read` / `domains:write` | View or manage sending domains |
| `mailboxes:read` / `mailboxes:write` | View or manage mailboxes |
| `users:reset-password` | Reset a mailbox owner's login password (requires `admin.users.reset_password`) |
| `messages:read` / `messages:send` / `messages:manage` | Read messages/status, send, or retry/cancel |
| `aliases:read` / `aliases:write` | View or manage aliases |
| `dns:read` / `dns:check` | View required records or execute DNS checks |
| `*` | Compatibility wildcard; avoid for new integrations |

## Permissions

Bearer Open API operations enforce token scopes, current user permissions and any role requirements.

下表适用于 Bearer 接口。各操作的具体权限见 [OpenAPI 定义](openapi.json)。

| Endpoint group | Required scope | Role |
|---|---|---|
| Domain collection and local delivery diagnostics | `domains:read` or `domains:write` | Super administrator |
| Domains | `domains:read` or `domains:write` | admin |
| Mailboxes | `mailboxes:read` or `mailboxes:write` | admin |
| Mailbox password reset | `users:reset-password` | admin |
| DNS | `dns:read` or `dns:check` | admin |
| Aliases | `aliases:read` or `aliases:write` | admin |
| Send / status / messages | `messages:send`, `messages:read`, or `messages:manage` | user or admin |

**Notes:**
- Management endpoints require `requireAdminAccess`, i.e. the token's owner holds at least one `admin.*` permission (delegated administrators included; not limited to `role=admin`). A few superadmin-only routes (settings that affect the whole site, session-authenticated admin APIs) still require `role=admin`.
- Message lists and details are owner-only. Attachment reads also support eligible mailbox shares.

**说明：**
- 域名和邮箱管理接口要求 `requireAdminAccess`，即 token 所属用户至少持有一个 `admin.*` 权限（包含委派管理员，不限于 `role=admin`）。少数超管专属路由（影响全站的设置、会话认证的管理端接口）仍要求 `role=admin`。
- 发信和读信对普通用户开放。发信、列表和详情按邮箱归属校验，附件另支持具有附件授权的共享邮箱。

分页接口使用 `{items,nextCursor}`，无下一页时 `nextCursor` 为空字符串。域名、邮箱和别名按名称或地址及 ID 升序，发件队列和收件列表按相应时间及 ID 倒序。保持筛选条件不变，将服务端游标原样回传。无效或非正的 `limit` 使用默认值，超过 100 时按 100 处理。统一收件本地任务有独立的分页规则。

## Domains

### List domains

```http
GET /api/open/v1/domains
Authorization: Bearer lq_xxx
```

**Status:** `200 OK`

**Response:**

```json
{
  "items": [
    {
      "id": "dom_xxx",
      "name": "example.com",
      "status": "active",
      "dkimSelector": "blue-mail",
      "dkimPublicKey": "v=DKIM1; k=rsa; p=MIIBIjANBgkq...",
      "dnsStatus": "unchecked",
      "createdAt": "2026-06-29T00:00:00Z"
    }
  ],
  "nextCursor": ""
}
```

**Field descriptions:**
- `status`: `active` or `disabled`
- `dnsStatus`: `unchecked` (initial), `ok` (all DNS records verified), `unknown` (resolver failures prevented a definitive result), or `error` (verification found a definite failure)
- `dnsCheckedAt`: Timestamp of last DNS check (omitted before the first check)
- `dkimPublicKey`: Public key for DKIM signing (omitted in some contexts)

**字段说明：**
- `status`：`active` 或 `disabled`
- `dnsStatus`：`unchecked`（初始）、`ok`（所有 DNS 记录校验通过）、`unknown`（解析器故障导致无法判定）或 `error`（存在确定的校验失败）
- `dnsCheckedAt`：上次 DNS 检查时间，尚未检查时省略
- `dkimPublicKey`：用于 DKIM 签名的公钥（部分场景下会省略）

**Pagination:** `limit` defaults to `50` (maximum `100`); pass `nextCursor` back as `cursor` for the next page. Results are ordered by name.

**分页：** `limit` 默认 `50`（最大 `100`）；把响应里的 `nextCursor` 原样作为 `cursor` 传回获取下一页。结果按名称排序。

### Create domain

```http
POST /api/open/v1/domains
Authorization: Bearer lq_xxx
Content-Type: application/json

{
  "name": "example.com"
}
```

**Status:** `201 Created`

**Response:**

```json
{
  "id": "dom_xxx",
  "name": "example.com",
  "status": "active",
  "dkimSelector": "blue-mail",
  "dkimPublicKey": "v=DKIM1; k=rsa; p=MIIBIjANBgkq...",
  "dnsStatus": "unchecked",
  "createdAt": "2026-06-29T00:00:00Z"
}
```

**Notes:**
- Domain name is automatically normalized to lowercase
- DKIM keys are generated automatically
- Initial `dnsStatus` is `unchecked`

**说明：**
- 域名会自动规范化为小写
- DKIM 密钥会自动生成
- 初始 `dnsStatus` 为 `unchecked`，域名重复返回 400

### Get domain

```http
GET /api/open/v1/domains/{id}
Authorization: Bearer lq_xxx
```

**Status:** `200 OK` or `404 Not Found`

**Response:** Same as domain object in list response.

**响应：** 与列表接口中的 domain 对象结构相同。

### Update domain status

```http
POST /api/open/v1/domains/{id}
Authorization: Bearer lq_xxx
Content-Type: application/json

{
  "status": "active"
}
```

**Status:** `200 OK` or `404 Not Found`

**Request body:**
- `status`: Must be `active` or `disabled`

**请求体：**
- `status`：必须为 `active` 或 `disabled`

**Response:** Updated domain object.

**响应：** 更新后的 domain 对象。

无效状态返回 400。停用统一收件目标所在域名可能返回 409。

### Delete domain

```http
DELETE /api/open/v1/domains/{id}
Authorization: Bearer lq_xxx
```

**Status:** `200 OK`, `404 Not Found`, or `400 Bad Request`

**Response:**

```json
{
  "ok": true
}
```

**Error cases:**
- `400`: Domain still has mailboxes (must delete mailboxes first)
- `404`: Domain not found

**错误情况：**
- `400`：域名下仍有邮箱（需先删除邮箱）
- `404`：域名不存在
- `409`：域名受统一收件引用保护

## Mailboxes

### List mailboxes

```http
GET /api/open/v1/mailboxes
Authorization: Bearer lq_xxx
```

**Status:** `200 OK`

**Response:**

```json
{
  "items": [
    {
      "id": "mbx_xxx",
      "userId": "usr_xxx",
      "userEmail": "alice@example.com",
      "domainId": "dom_xxx",
      "localPart": "alice",
      "address": "alice@example.com",
      "displayName": "Alice",
      "quotaMb": 1024,
      "status": "active",
      "createdAt": "2026-06-29T00:00:00Z"
    }
  ]
}
```

**Pagination:** `limit` defaults to `50` (maximum `100`); pass `nextCursor` back as `cursor` for the next page. Results are ordered by address.

**分页：** `limit` 默认 `50`（最大 `100`）；把响应里的 `nextCursor` 原样作为 `cursor` 传回获取下一页。结果按地址排序。

`q` matches the mailbox address, display name, or owner email before pagination. Display-name matching uses Unicode lowercase conversion on SQLite, so `Équipe` and `équipe` match the same names. `%`, `_`, and `!` in `q` are treated literally. The same matching applies to the management mailbox list.

`q` 在分页前匹配邮箱地址、显示名或所属用户邮箱。SQLite 的显示名与查询词使用相同的 Unicode 小写转换，`Équipe` 和 `équipe` 可匹配同名邮箱；`%`、`_`、`!` 按字面匹配。管理端邮箱列表沿用相同规则。

### Create mailbox

The management UI's **Add mailbox** action (`POST /api/admin/mailboxes`) only attaches a mailbox to an active, existing `userId` and inherits that user's password. Create login users separately in **User Management** (`POST /api/admin/users`). It does not create users or change their password or role; legacy `password`, `role`, and `ownerEmail` fields are ignored. The public OpenAPI endpoint below retains its existing owner-resolution and password behavior.

管理界面的**添加邮箱**（`POST /api/admin/mailboxes`）仅向已启用的已有 `userId` 追加邮箱，并沿用该用户的密码。登录用户应在**用户管理**（`POST /api/admin/users`）中单独创建；添加邮箱不会创建用户，也不会修改用户密码或身份，旧客户端传入的 `password`、`role` 和 `ownerEmail` 字段会被忽略。下方对外 OpenAPI 保持原有的拥有者解析和密码行为。

```http
POST /api/open/v1/mailboxes
Authorization: Bearer lq_xxx
Content-Type: application/json

{
  "domainId": "dom_xxx",
  "localPart": "alice",
  "displayName": "Alice",
  "password": "T8m-river!orbit-46",
  "quotaMb": 1024,
  "ownerEmail": "alice@example.com"
}
```

**Status:** `201 Created`

**Request fields:**

| Field 字段 | Required 必填 | Description 说明 |
|-------|----------|-------------|
| `domainId` | Yes | ID of an existing domain / 已存在域名的 ID |
| `localPart` | Yes | Local part of the address. Normalized to lowercase; invalid characters are rejected; `+` is rejected (`+` is the delivery alias separator, mail is delivered to the address without the suffix) / 地址本地部分。去除首尾空格并转小写，最多 64 字节，允许 `a-z0-9._%-`，首尾不得为点，不接受加号地址 |
| `password` | Yes | 10–72 UTF-8 bytes, including a letter and a digit. Weak or account-like passwords are rejected / 10–72 个 UTF-8 字节，包含字母和数字，拒绝弱密码及与账号过于相似的密码 |
| `displayName` | No | Defaults to the mailbox address if omitted / 省略时默认使用邮箱地址 |
| `quotaMb` | No | Mailbox quota in MB, from 0 to 8796093022207; omitted defaults to 1024, `0` means unlimited. Values outside this range return 400 / 邮箱配额（MB），范围 0 至 8796093022207；省略默认 1024，`0` 为不限，超出范围返回 400 |
| `ownerEmail` | No | Owner's email. See owner resolution below / 拥有者邮箱，见下方拥有者解析规则 |
| `userId` | No | Bind to an existing user by ID. Takes precedence over `ownerEmail` / 绑定到已有用户的 ID，优先级高于 `ownerEmail` |

**Owner resolution:**
- If `userId` is provided, the mailbox is bound to that existing user (must be an active user).
- Otherwise, if `ownerEmail` is provided, LapisMail looks up an active user with that email.
- If `ownerEmail` is omitted, the mailbox address is used as the owner email.
- Creating a new owner requires `admin.users.create`. An existing owner retains their mailbox password.

**拥有者解析规则：**
- 如果传了 `userId`，邮箱会绑定到该已有用户（必须是启用状态的用户）。
- 否则，如果传了 `ownerEmail`，系统会查找该邮箱对应的启用用户。
- 如果省略 `ownerEmail`，则使用邮箱地址作为拥有者邮箱。
- 如果未找到拥有者，需同时具有 `admin.users.create` 权限才能新建。已有用户的邮箱密码会沿用，但入参 `password` 仍需通过校验，停用用户不能作为拥有者。

**Response:** Created mailbox object (same shape as list response).

**响应：** 创建后的 mailbox 对象（结构与列表接口相同）。地址已存在返回 409。

This endpoint is not blocked by the owner's permission group mailbox limits (`maxMailboxes`, `maxMailboxesPerDay`), but the mailbox still counts towards both, which may leave the owner unable to create further mailboxes themselves.

本接口不受拥有者所在权限组的邮箱数量上限（`maxMailboxes`）与每日新建上限（`maxMailboxesPerDay`）约束，但创建的邮箱仍会计入两者，可能导致拥有者之后无法再自助创建邮箱。

### Get mailbox

```http
GET /api/open/v1/mailboxes/{id}
Authorization: Bearer lq_xxx
```

**Status:** `200 OK` or `404 Not Found`

**Response:** Mailbox object (same shape as list response).

**响应：** mailbox 对象（结构与列表接口相同）。

### Update mailbox

```http
POST /api/open/v1/mailboxes/{id}
Authorization: Bearer lq_xxx
Content-Type: application/json

{
  "displayName": "Alice Work",
  "quotaMb": 2048,
  "status": "active",
  "userId": "usr_xxx"
}
```

**Status:** `200 OK`, `400`, `401`, `403`, `404`, `409` or `500`

所有字段均可选，省略时保留原值。`displayName`、`status` 和 `userId` 传空字符串也保留原值。`quotaMb=0` 为不限额，允许范围为 0 至 8796093022207，超出范围返回 400，且保留邮箱原值。`status` 为 `active` 或 `disabled`。转移归属时，新拥有者须已启用，操作者须有权管理两方账号，邮箱密码随归属更新。停用或转移统一收件目标返回 409。

转移会移除原拥有者的外部 IMAP 账号及导入邮件、撤销共享，并取消待发或失败的定时邮件。若清理不完整或提交前无法核实更新结果，服务返回 500 并回滚，保留原归属、邮件和附件。仅在提交成功后才清理对应文件。此行为也适用于 `POST /api/open/mailboxes/{id}`。

**Response:** Updated mailbox object.

**响应：** 更新后的 mailbox 对象。

### Delete mailbox

```http
DELETE /api/open/v1/mailboxes/{id}
Authorization: Bearer lq_xxx
```

**Status:** `200 OK`, `404 Not Found`, or `400 Bad Request`

**Response:**

```json
{
  "ok": true
}
```

**Notes:**
- Deleting a mailbox also deletes all of its messages.
- If the token owner is deleting their own mailbox, it cannot be their last remaining mailbox (returns `400`).

**说明：**
- 删除邮箱会同时删除该邮箱下的所有邮件。
- 如果 Token 拥有者删除的是自己的邮箱，则不能删除最后一个邮箱（会返回 `400`）。
- 邮箱仍是统一收件目标时返回 `409`。

## Send Mail

```http
POST /api/open/v1/send
Authorization: Bearer lq_xxx
Idempotency-Key: invoice-2026-0001
Content-Type: application/json

{
  "mailboxId": "mbx_xxx",
  "to": ["bob@example.com"],
  "cc": [],
  "bcc": [],
  "subject": "Hello",
  "text": "Plain text body",
  "html": "<p>HTML body</p>",
  "attachments": [
    {
      "filename": "report.pdf",
      "contentType": "application/pdf",
      "contentBase64": "JVBERi0xLjQK..."
    }
  ]
}
```

**Status:** `201 Created`

Local and SMTP jobs are queued in one transaction. A `201` response confirms acceptance for delivery. Final delivery may still be pending.

站内和 SMTP 外发任务在同一事务中入队。`201` 表示已接受投递，部分收件人可能仍在等待投递或重试。

**Request fields:**

| Field 字段 | Required 必填 | Description 说明 |
|-------|----------|-------------|
| `mailboxId` | No | Owned active mailbox ID / 自有启用邮箱 ID，省略时使用默认启用邮箱 |
| `to` | No | Recipient addresses (at least one recipient across to/cc/bcc, at most 100 after deduplication) / 收件人地址（to/cc/bcc 至少需有一个收件人，去重后最多 100 个） |
| `from` / `fromName` | No | 发信地址和显示名，指定地址须通过发件身份授权 |
| `inReplyTo` / `references` | No | 回复用的报文标识与引用链，均为字符串 |
| `clientToken` | No | 客户端提交字段，参与请求摘要；集成幂等使用请求头 |
| `cc` | No | CC addresses / 抄送地址 |
| `bcc` | No | BCC addresses / 密送地址 |
| `subject` | No | Message subject / 邮件主题 |
| `text` | No | Plain text body / 纯文本正文 |
| `html` | No | HTML body / HTML 正文 |
| `attachments` | No | List of attachments, at most 20 (see below) / 附件列表，最多 20 个（见下方） |

**Attachment fields:**

| Field 字段 | Description 说明 |
|-------|-------------|
| `filename` | Attachment file name / 附件文件名 |
| `contentType` | MIME type, e.g. `application/pdf` / MIME 类型，如 `application/pdf` |
| `contentBase64` | Base64-encoded file content / Base64 编码的文件内容 |

Each attachment is limited by the sender's permission group (`maxAttachmentMb`, default 25 MB), and one message carries at most 20 attachments. Exceeding either returns `400`. An oversized request or message can also return `413`.

每个附件的大小受发信人所在权限组限制（`maxAttachmentMb`，默认 25 MB），单封邮件最多 20 个附件。超出任一限制都会返回 `400`。请求体或整封邮件过大则可能返回 `413`。

**Response:**

```json
{
  "id": "mail_xxx",
  "queueId": "snd_xxx",
  "status": "queued",
  "queueStatus": "queued",
  "messageId": "mail_xxx",
  "rfcMessageId": "<msg_xxx@example.com>",
  "mailboxId": "mbx_xxx",
  "mailboxAddress": "alice@example.com",
  "subject": "Hello",
  "recipients": ["bob@example.com"],
  "maxAttempts": 5,
  "createdAt": "2026-06-29T00:00:00Z"
}
```

**Response fields:**

| Field 字段 | Description 说明 |
|-------|-------------|
| `id` | Send identifier; use it with `GET /api/open/v1/send/{id}` / 发信标识，可配合 `GET /api/open/v1/send/{id}` 使用 |
| `queueId` | SMTP queue item id. Omitted when the message was only `accepted` / SMTP 队列项 ID；仅 `accepted` 时不返回 |
| `status` | Delivery status, see values below / 投递状态，见下方取值 |
| `messageId` | Internal stored message id / 内部存储的消息 ID |
| `rfcMessageId` | RFC 5322 `Message-ID` header / RFC 5322 的 `Message-ID` 头 |
| `mailboxAddress` | Sending mailbox address / 发信邮箱地址 |
| `recipients` | Deduplicated recipients (to + cc + bcc) / 去重后的收件人（to + cc + bcc） |
| `attemptCount` / `maxAttempts` | Delivery attempt counters (queue only) / 投递尝试次数（仅队列项返回） |
| `nextAttemptAt` / `lastError` | Next retry time / last delivery error (present when applicable) / 下次重试时间 / 最近一次投递错误（在适用时返回） |
| `updatedAt` / `deliveredAt` | Update / delivery timestamps (present when applicable) / 更新 / 投递时间戳（在适用时返回） |

When SMTP delivery is not configured, the message can be stored as accepted without a queue item:

如果没有配置 SMTP 投递，邮件可能只会进入 `accepted` 状态，不会产生 `queueId`。

`id` 优先使用内部发送邮件 ID（`mail_*`），缺失时回退到队列 ID（`snd_*`）。`queueStatus` 独立于最终投递状态，例如队列的 `delivered` 对应上游 SMTP 接受，外部状态为 `relayed`。`attemptCount` 为 0 时省略，`recipientStatuses` 按需返回。

`Idempotency-Key` 去除首尾空白后最多 128 字节，按用户保留 24 小时。同一键与相同有效请求重放返回 `200` 和 `Idempotency-Replayed: true`。同键请求仍在处理或请求内容不同时返回 `409`。

Current status values:

当前状态取值：

- `accepted`: message was accepted and stored, but no SMTP queue item exists.
- `queued`: queued for SMTP delivery.
- `sending`: currently being delivered.
- `relayed`: the configured upstream SMTP server accepted the message; this is not final recipient delivery.
- `failed`: delivery failed and may be retried.
- `canceled`: delivery was canceled.
- `delivered`, `bounced`, `complained`, `rejected`, `deferred`: final per-recipient provider/DSN event.
- `partial`: final events differ between recipients or cover only part of the delivery. If receipts indicate `delivered` but any local target is still queued or sending, the overall status remains `partial`. Local targets include mailboxes reached through aliases.

<br>

- `accepted`：邮件已被接受并存储，但没有 SMTP 队列项。
- `queued`：已进入 SMTP 投递队列。
- `sending`：正在投递中。
- `relayed`：配置的上游 SMTP 已接受邮件，但这不代表最终收件成功。
- `failed`：投递失败，可能会重试。
- `canceled`：投递已取消。
- `delivered`、`bounced`、`complained`、`rejected`、`deferred`：每个收件人的最终供应商或 DSN 事件。
- `partial` 表示收件人的最终状态不同，或仅部分投递已有回执。如果回执汇总结果为 `delivered`，但还有站内目标在排队或投递中，整封邮件仍显示 `partial`。站内目标按别名展开后的实际邮箱计算。

**Error cases:**

| Status 状态码 | Cause 原因 |
|--------|-------|
| `400` | No recipients / more than 100 recipients / invalid MIME / attachment too large or too many attachments / 无收件人、收件人超过 100 个、MIME 无效、附件过大或附件数量过多 |
| `403` | Sender address is not authorized / 发信地址未被授权 |
| `404` | Mailbox not found or not owned by the token user / 邮箱不存在或不属于 Token 拥有者 |
| `409` | Idempotency or concurrent send conflict / 幂等键或并发发信冲突 |
| `413` | Request body or message too large / 请求体或邮件过大 |
| `429` | SMTP send rate limit exceeded / 超过 SMTP 发信频率限制 |
| `500` | Internal error, including failure to queue delivery jobs / 内部错误，包括投递任务入队失败 |
| `507` | Mailbox quota exceeded / 邮箱配额已满 |

Final delivery events are exposed in `recipientStatuses` and through `GET /api/open/v1/send/{id}/events`.

最终投递事件会出现在 `recipientStatuses`，完整时间线可通过 `GET /api/open/v1/send/{id}/events` 获取。

## Send Status

```http
GET /api/open/v1/send/{id}
Authorization: Bearer lq_xxx
```

**Status:** `200 OK` or `404 Not Found`

`id` can be the value returned by `POST /api/open/v1/send`. If a queue item exists, it can also be the queue id.

`id` 可以使用发信接口返回的 `id`；如果存在队列项，也可以使用 `queueId`。

**Response:** Same shape as the `POST /api/open/v1/send` response. Only messages belonging to the token user's mailboxes are returned; otherwise `404`.

**响应：** 结构与 `POST /api/open/v1/send` 的响应相同。只会返回属于 Token 拥有者邮箱的邮件，否则返回 `404`。

## Received Messages

```http
GET /api/open/v1/mailboxes/{id}/messages?folder=Inbox&limit=30&cursor=opaque&q=keyword
Authorization: Bearer lq_xxx
```

**Status:** `200 OK` or `404 Not Found`

Query parameters:

查询参数：

- `folder`: folder name. Defaults to `Inbox`; use `all` for all folders.
- `limit`: page size, defaults to `30`, maximum `100`.
- `cursor`: opaque stable cursor. Pass back `nextCursor` unchanged. Numeric offsets remain accepted for compatibility.
- `q`: optional search keyword. Matches subject, sender name/address, recipients including CC/BCC, snippet, text body, and attachment filenames. Double quotes group a phrase; use `\"` for a literal double quote and `\\` for a literal backslash. For example, `"click \"Confirm\""` searches for `click "Confirm"`, preserving the inner quotes and spaces.

Queries containing only grouping quotes and whitespace return `400`. Omitting `q` or passing an empty value keeps the normal unfiltered list.

<br>

- `folder`：文件夹名称。默认为 `Inbox`；使用 `all` 表示所有文件夹。
- `limit`：每页数量，默认 `30`，最大 `100`。
- `cursor`：不透明游标，把响应的 `nextCursor` 原样传回。数字偏移量仍为兼容旧客户端接受。
- `q`：可选搜索关键词。匹配主题、发件人姓名/地址、含抄送和密送的收件人、摘要、纯文本正文及附件名。双引号用于包住短语；`\"` 表示字面双引号，`\\` 表示字面反斜杠。例如 `"请点\"确认\"按钮"` 搜索 `请点"确认"按钮`，保留内部引号与空格。

仅包含分组引号和空白的查询返回 `400`。省略 `q` 或传入空值仍返回正常的未筛选列表。

Response:

响应：

```json
{
  "items": [
    {
      "id": "mail_xxx",
      "mailboxId": "mbx_xxx",
      "folderId": "fld_xxx",
      "folder": "Inbox",
      "messageUid": "msg-uid",
      "imapUid": 1,
      "imapModseq": 2,
      "messageId": "<message@example.com>",
      "subject": "Hello",
      "from": "sender@example.com",
      "to": ["alice@example.com"],
      "cc": [],
      "sentAt": "2026-06-29T00:00:00Z",
      "receivedAt": "2026-06-29T00:00:00Z",
      "snippet": "Preview text",
      "isRead": false,
      "isStarred": false,
      "hasAttachments": false,
      "sizeBytes": 128,
      "authentication": {"authenticationResults": "", "receivedSpf": "", "spf": "", "dkim": "", "dmarc": ""}
    }
  ],
  "nextCursor": ""
}
```

`nextCursor` is empty when there are no more pages. Otherwise pass the opaque cursor unchanged in the next request.

当没有更多分页时，`nextCursor` 为空字符串；否则应将它原样作为下一次请求的 `cursor` 传入。

列表和详情只读取自有且启用的邮箱。`GET /api/open/v1/messages/{id}` 按需返回 `bodyText/bodyHtml` 和 `attachments` 元数据。`GET /api/open/v1/attachments/{id}` 支持 Range，`HEAD` 返回响应头且无正文。`inline=1` 仅允许通过校验的图片。附件需要 `messages:read` scope 和 `mail.attachments` 权限，读取共享附件还须具有邮件可见性和附件授权。无权或外部导入附件返回 404。

## Additional V1 Endpoints / 其他 V1 接口

以下路径以 `/api/open/v1` 为前缀。

| 接口 | 请求和响应 |
|---|---|
| `GET /send` | `limit` 默认 30、上限 100，支持 `cursor/mailboxId/status`。`status` 筛选内部队列状态 `queued/sending/delivered/failed/canceled`。返回 `{items,nextCursor}`，仅包含自有邮箱的队列记录，兼容旧数字偏移游标 |
| `GET /send/{id}/events` | 队列 ID 或可解析到队列的发件 ID。返回 `{auditEvents,deliveryEvents}`，无队列项返回 404 |
| `POST /send/{id}/retry` | 仅重试仍保留正文且投递结果明确的失败任务。成功返回 200 及更新的发件状态，状态不适用返回 400，状态变化、结果不明或正文已清理返回 409 |
| `POST /send/{id}/cancel` | 取消排队或失败项并清理队列正文。成功返回 200 及更新的发件状态，状态不适用返回 400，并发变化返回 409 |
| `POST /mailboxes/{id}/password` | `{password}`，遵循账号密码校验和管理员目标保护规则。重置拥有者登录密码和其所有邮箱的密码，并撤销其全部会话和 API Token。返回 `{ok,affectedMailboxes}`，归属并发变化返回 409 |
| `GET /domains/{id}/dns-records` | `{items:[{type,name,value,ttl}]}` |
| `POST /domains/{id}/dns-check` | 无请求体，返回 `{domain,status,checks}`，每项有 `ok/message`，可附 `uncertain/found`。DNS 校验未通过仍返回 200，域名不存在返回 404 |
| `GET /aliases` | `limit` 默认 50、上限 100，接受 `cursor`，返回 `{items,nextCursor}` |
| `POST /aliases` | `{domainId,source,destination,enabled?}`，`source` 为域内完整地址或本地部分，`destination` 为逗号分隔的地址，`enabled` 默认 true。成功为 201，非法或重复地址返回 400 |
| `GET /aliases/{id}` | 返回 `{id,domainId,source,destination,enabled,createdAt}`，不存在返回 404 |
| `POST /aliases/{id}` | 局部更新 `{source?,destination?,enabled?}`，返回更新后的别名。并发变更或违反统一收件引用保护返回 409 |
| `DELETE /aliases/{id}` | 返回 `{ok:true}`，不存在返回 404 |

SMTP recovery waits briefly for the original result when a lease expires after DATA has started. If no result is available after that wait, the send is marked failed with an unknown outcome. Automatic and manual retries are blocked to avoid duplicate delivery.

SMTP 租约在正文传输开始后过期时，恢复流程会短暂等待原投递结果。等待结束仍无结果时，任务标记为失败且投递结果未知，并禁止自动和手动重试，以免重复发送。

域名名称和邮箱地址创建后固定。涉及重命名时需另外迁移存储路径和身份信息。

## Delivery Event Webhook / 投递事件回调

Configure `BLUE_MAIL_DELIVERY_WEBHOOK_SECRET`, then post up to 100 events to `POST /api/open/v1/delivery-events`. This endpoint does not accept an API Token. Set the Unix timestamp in `X-BlueMail-Timestamp`, compute `HMAC-SHA256(secret, timestamp + "." + rawBody)`, and send the lowercase hexadecimal digest as `X-BlueMail-Signature: sha256=<digest>`. Timestamps outside five minutes are rejected. `(provider, event id)` is idempotent.

配置 `BLUE_MAIL_DELIVERY_WEBHOOK_SECRET` 后，可向 `POST /api/open/v1/delivery-events` 一次提交最多 100 条事件。该接口不接受 API Token。将 Unix 时间戳放入 `X-BlueMail-Timestamp`，计算 `HMAC-SHA256(secret, timestamp + "." + 原始请求体)`，再以 `X-BlueMail-Signature: sha256=<小写十六进制>` 发送。超过五分钟的时间戳会被拒绝；`(provider, event id)` 具备幂等性。

请求体为 `{events:[...]}`，共 1–100 条，最大 1 MiB。每条必填 `id/provider/recipient/status/occurredAt`（RFC 3339），另至少填一个 `queueId/messageId/rfcMessageId`，可填 `reason`。状态为 `delivered/bounced/complained/rejected/deferred`。成功返回 `{ok,accepted,skipped,duplicates}`，匹配不到发送记录或收件人的事件计入 `skipped`。非法事件返回 400 并回滚整批，签名或时间不符返回 401，未配置密钥返回 503。

The webhook uses `queueId` when present. Otherwise it looks up `messageId` if supplied, or `rfcMessageId`, and chooses the newest send by creation time and then by descending queue ID. Any additional identifiers must match that send. To address a specific send, supply its `queueId`.

回调优先按 `queueId` 查找。缺少时，按已提供的 `messageId` 或 `rfcMessageId` 查找，取创建时间最新的发送记录，同一时间取队列 ID 降序首条。其余已提供的标识必须与该记录一致。指定某条发送记录时，请传它的 `queueId`。

## Outbound Status Webhook / 主动状态推送

Set `BLUE_MAIL_STATUS_WEBHOOK_URL` and `BLUE_MAIL_STATUS_WEBHOOK_SECRET` to receive status changes proactively. Events are persisted in a SQLite outbox before delivery. Non-2xx responses are retried with backoff up to 10 attempts. Delivered and retry-exhausted records are removed after 30 days.

设置 `BLUE_MAIL_STATUS_WEBHOOK_URL` 和 `BLUE_MAIL_STATUS_WEBHOOK_SECRET` 后，可主动接收状态变化。事件会先持久化到 SQLite outbox，非 2xx 响应会按退避策略重试，最多 10 次；已送达和重试耗尽的记录会在 30 天后清理。

Outbound requests include `X-BlueMail-Webhook-Id`, `X-BlueMail-Timestamp`, and `X-BlueMail-Signature`. Signature calculation is the same HMAC-SHA256 construction used by the inbound delivery-event endpoint: `HMAC(secret, timestamp + "." + rawBody)`. Event types include `send.accepted`, `send.queued`, `send.retry`, `send.delivered` (upstream SMTP accepted), `send.failed`, `send.canceled`, and `delivery.<final-status>`.

出站请求包含 `X-BlueMail-Webhook-Id`、`X-BlueMail-Timestamp` 和 `X-BlueMail-Signature`。签名算法与入站投递事件相同：`HMAC(secret, timestamp + "." + 原始请求体)`。事件类型包括 `send.accepted`、`send.queued`、`send.retry`、`send.delivered`（上游 SMTP 接受）、`send.failed`、`send.canceled` 和 `delivery.<最终状态>`。

The target must be a public HTTPS URL by default. Redirects, URL credentials, loopback, private, link-local, and unspecified addresses are rejected. `BLUE_MAIL_STATUS_WEBHOOK_ALLOW_PRIVATE_HOSTS=true` relaxes this for explicitly trusted private deployments and also permits HTTP.

目标地址默认必须是公网 HTTPS。重定向、URL 用户信息、loopback、私网、链路本地和未指定地址都会被拒绝。只有明确可信的私有部署才应设置 `BLUE_MAIL_STATUS_WEBHOOK_ALLOW_PRIVATE_HOSTS=true`；开启后也允许 HTTP。

## Webmail Settings and Mail Stats / Webmail 设置与邮箱统计

前端内置接口仍使用原路径与字段名。

| 接口 | 契约 |
| --- | --- |
| `GET /api/public/settings`、`GET /api/admin/settings` | 默认 `siteTitle` 为 `LapisMail`，`defaultTheme` 为 `blue`（海蓝），`availableThemes` 为 `["blue","ultramarine","jade","iris","amber"]`。群青 `ultramarine` 是独立 ID。 |
| `GET /api/me/stats/summary` | 提供总数、未读、星标、存储与配额，供个人概览及邮件页复用。 |
| `GET /api/me/stats` | 同一范围的公共计数与轻量接口口径一致，另有附件、邮件拦截计数 `autoSpamCount` 和文件夹明细 `byFolder`。省略 `mailboxId` 时按 `(folder, role)` 合并文件夹行，累加邮件数、未读数和字节数。 |

管理设置可同时启用 `blue` 和 `ultramarine`，显式设置的默认主题必须在启用列表中。已有主题列表保留其顺序和范围。旧版本存为 `blue` 的值升级后显示为海蓝，该值此前也用于保存群青，数据库中没有字段区分这两种历史选择。回滚至不支持 `ultramarine` 的版本时，该版本会读取列表内支持的主题，若无可用选项则使用自身默认值。

统计请求需要登录及 `mail.stats.view` 权限。指定 `mailboxId` 时仅返回指定自有邮箱的统计。个人概览只需请求轻量接口。需要附件、邮件拦截和文件夹明细的页面可单独请求完整接口，其中已包含相同范围的公共计数。

`autoSpamCount` 在 SQLite 上按内部邮件 ID 计数。同一封邮件命中多个拦截原因时只计一次。删除邮件后仍保留其历史拦截计数。MySQL 和 PostgreSQL 的标准 schema 不存储拦截历史，该字段返回 `0`。

## Webmail Snooze List / Webmail 稍后提醒列表

`GET /api/mail/snoozed` 返回 `{items,nextCursor}`，按唤醒时间和邮件 ID 升序分页。`limit` 默认 50，取值范围为 1 至 100；续页应保留原筛选参数，并原样传回 `nextCursor`。

`wakeOn` 的相对日历周期（如 `tomorrow`、`next-week`、`next-month`、`next-year`）以及 `on`、`newerThan` 等相对收件日期条件，均以首屏查询的时间为基准，按 UTC 计算；续页跨日、跨周、跨月或跨年时沿用该基准。移除 `cursor` 发起新查询会使用当前时间。旧版本生成的游标仍可使用，其缺失的时间基准从首次续页请求开始确定。游标是内部编码，客户端无需解析。

## Webmail Snooze Restore / Webmail 稍后提醒恢复

`POST /api/mail/messages/{id}/unsnooze` 是 SQLite 部署的 Webmail 内部接口，需要登录及 `mail.access`、`mail.messages.read`、`mail.messages.organize` 权限。请求可携带提醒的 `ifVersion`。恢复成功时返回 `{"ok":true,"restored":true}`。

恢复优先使用原文件夹，其次使用同一邮箱的本地 Inbox。当前文件夹、外部 IMAP 镜像、草稿箱、垃圾箱和垃圾邮件目录均不可作为目标。没有可用目标时，手动恢复返回 HTTP 409，保留提醒和已有重试时间。后台到期扫描会在一分钟后重试，原提醒时间不变。

## Webmail Message Threads / Webmail 邮件会话

Webmail 的邮件列表、星标及聚合列表、导入邮件列表和会话列表在相对日期搜索中，以首屏请求时间为计算基准；后续页原样回传游标并保持筛选条件，跨 UTC 午夜仍沿用同一时间基准。删除游标发起新查询时使用当前时间。旧游标及数字偏移量继续兼容，其缺失的基准时间在本次请求确定，并随下一页游标传递。客户端无需解析游标。

两个接口均使用登录会话及 `mail.read` 权限。共享邮件按可见范围过滤，外部账号导入邮件不进入这些会话视图。

- `GET /api/mail/threads` 接受 `mailboxId/limit/cursor`。每个会话取最新可见邮件，返回 `{items,nextCursor}`，`limit` 默认 200、上限 500。
- `GET /api/mail/messages/{id}/thread` 按收件时间和 ID 升序返回 `{items,unreadCount,firstUnreadMessageId}`。传入邮件筛选条件时可额外返回 `matchedMessageIds`，完整可见会话仍会保留。没有会话 ID 的旧邮件单独展示。越权或邮件不存在返回 404。

## Telegram Incoming Mail Notifications / Telegram 收件通知

Set `BLUE_MAIL_NOTIFICATION_SECRET_KEY` to enable per-user Telegram notification settings. The following authenticated endpoints require the `mail.rules.manage` permission:

- `GET /api/me/telegram`: read availability and the current non-secret settings.
- `POST /api/me/telegram`: save `{ "botToken": "...", "chatId": "...", "enabled": true }`. An empty `botToken` keeps the existing encrypted token.
- `DELETE /api/me/telegram`: delete the user's settings and pending notifications.
- `POST /api/me/telegram/test`: send one test message; requests are limited to one per user every 10 seconds.

`POST /api/mail/messages/{id}/telegram` 可手动将自有邮件加入通知队列，成功返回 `{ok:true}`。同一用户与邮件 10 秒内再次请求返回 429，并附 `Retry-After`。未实际入队返回 409。

配置 `BLUE_MAIL_NOTIFICATION_SECRET_KEY` 后，可启用用户级 Telegram 通知。以上接口均要求登录并具备 `mail.rules.manage` 权限；响应只返回 `tokenSet`，不会返回 Bot Token 明文。

Add `{ "type": "telegram" }` to a mail rule's `actions` array. Matching new Inbox messages are written to a persistent outbox and delivered asynchronously. The event key is unique per rule and message. Telegram rate-limit responses honor `retry_after`; other transient failures use exponential backoff, up to 10 attempts. Applying a rule to existing messages never sends Telegram notifications.

在收件规则的 `actions` 中加入 `{ "type": "telegram" }`。新进入 Inbox 且命中规则的邮件会先写入持久化 outbox，再异步发送；同一规则和邮件只会入队一次。Telegram 限流响应会遵循 `retry_after`，其他临时失败按退避策略最多重试 10 次。“应用于现有邮件”不会补发 Telegram 通知。

## Admin Delivery Queue / 管理员投递队列

Administrators with `admin.settings.view` can inspect the unified delivery queue via `GET /api/admin/delivery-queue`. Use `queueType=send|webhook|telegram`, `status=pending|failed|delivered|canceled`, `page` (1-based), and `limit` (1-100) filters. Responses contain only task metadata, attempt counters, timestamps, and a short redacted error; message MIME, webhook payloads, Telegram content, and credentials are never returned.

具有 `admin.settings.view` 权限的管理员可通过 `GET /api/admin/delivery-queue` 查看统一投递队列。支持 `queueType=send|webhook|telegram`、`status=pending|failed|delivered|canceled`、从 1 开始的 `page` 和 1-100 的 `limit` 参数。响应只包含任务元数据、尝试次数、时间戳和脱敏后的短错误信息，不会返回邮件 MIME、Webhook payload、Telegram 内容或任何凭据。

分页默认 `page=1`、`limit=50`，返回 `{items,page,limit,totalCount,hasMore,truncated}`。还可按 `queueId`、`source`（`webmail/submission/open_api/rule_forward/forward_verification`，仅发信项）、`retryState`（`all/scheduled/terminal`）、`deliveryState`（`all/ready/backoff/in_flight/recovery_pending`）、`hasSmtpRejections/inFlight`（`true/false`）筛选。`updatedFrom` 含起点，`updatedBefore` 不含终点，接受 RFC 3339 或 UTC 日期。`minAttempts/maxAttempts` 为含边界的非负整数，各自范围为 0–2147483647，且上限不得小于下限；越界返回 400。

Retry and cancellation require `admin.settings.update`: `POST /api/admin/delivery-queue/{queueType}/{id}/retry` retries an eligible failed task, while `DELETE /api/admin/delivery-queue/{queueType}/{id}` cancels/cleans an undelivered task. Both operations use state and lease conditions, so delivered or concurrently claimed tasks are rejected.

重试和取消需要 `admin.settings.update` 权限：`POST /api/admin/delivery-queue/{queueType}/{id}/retry` 重新投递符合条件的失败任务，`DELETE /api/admin/delivery-queue/{queueType}/{id}` 取消并清理未投递任务。操作均带状态和租约条件，已投递或已被其他 worker 占用的任务会被拒绝。

## 域名统一收件

新增 /domains/{id}/collection 读写、/domain-collection-targets 候选邮箱和 /local-delivery-jobs 本地投递诊断接口。仅超级管理员加域名权限及相应 domains:read / domains:write scope 可调用。目标允许站内跨域，固定保留原件；目标生命周期变更受 409 引用保护。请求、响应、生产投递语义和迁移步骤见 [统一收件说明](DOMAIN_COLLECTION.md)。

`GET /api/open/v1/local-delivery-jobs`、兼容路径 `/api/open/local-delivery-jobs` 和管理端 `/api/admin/local-delivery-jobs` 的 `minAttempts/maxAttempts` 同样采用含边界的 0–2147483647 范围；上限小于下限或任一值越界均返回 400。
