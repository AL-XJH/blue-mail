import type { ExternalImapAccount, ListResponse, MailMessage } from "./api-types"
import { ApiError } from "./ui-errors"

// 本地 ID 与直连 IMAP 的远端 ID 都使用 URL 安全字符，路由参数只允许单段 ID。
export function isMailRouteId(value: string) {
  return /^[A-Za-z0-9_-]+$/.test(value)
}

export type MailIdentity = Pick<MailMessage, "id" | "mailboxId" | "externalAccountId">

// 深链可能指向另一个邮箱，直连账号间还可能复用同一 UID。
// 聚合视图没有指定邮箱，仍须确认返回了归属邮箱，才能显示、自动已读或引用。
export function matchesMailDetail(detail: MailIdentity | null | undefined, expected: MailIdentity) {
  return (
    typeof expected.id === "string" &&
    isMailRouteId(expected.id) &&
    detail?.id === expected.id &&
    typeof detail.mailboxId === "string" &&
    !!detail.mailboxId.trim() &&
    (!expected.mailboxId || detail.mailboxId === expected.mailboxId) &&
    (detail.externalAccountId || "") === (expected.externalAccountId || "")
  )
}

// 列表、会话和详情都能直接触发写操作。缺失的已读标志不能按未读处理，
// 地址和正文类型异常时也不能交给阅读器或用于回复。Go 的空地址列表可为 null。
export function optionalText(value: unknown) {
  return value == null || typeof value === "string"
}

export function validAddresses(value: unknown) {
  return value == null || (Array.isArray(value) && value.every((item) => typeof item === "string"))
}

// 未挂载的缓存还没经过 select。建立索引和跨查询写回时，只访问 ID、标签和
// 标志，跳过损坏的行，避免一份旧快照中断其它邮箱的写入或回滚。
export function patchableMailRow(row: MailMessage) {
  return (
    typeof row?.id === "string" &&
    isMailRouteId(row.id) &&
    (row.labels == null ||
      (Array.isArray(row.labels) &&
        row.labels.every(
          (label) =>
            typeof label?.name === "string" &&
            typeof label.id === "string" &&
            optionalText(label.color)
        )))
  )
}

export function validMailRow(row: MailMessage) {
  return (
    patchableMailRow(row) &&
    typeof row.folder === "string" &&
    typeof row.from === "string" &&
    optionalText(row.fromName) &&
    optionalText(row.replyTo) &&
    optionalText(row.mailboxAddress) &&
    optionalText(row.recipientAddress) &&
    validAddresses(row.to) &&
    validAddresses(row.cc) &&
    validAddresses(row.bcc) &&
    typeof row.subject === "string" &&
    typeof row.snippet === "string" &&
    optionalText(row.bodyText) &&
    optionalText(row.bodyHtml) &&
    optionalText(row.verificationCode) &&
    optionalText(row.sentAt) &&
    typeof row.receivedAt === "string" &&
    typeof row.isRead === "boolean" &&
    typeof row.isStarred === "boolean" &&
    (row.hasAttachments == null || typeof row.hasAttachments === "boolean") &&
    optionalText(row.threadId) &&
    (row.threadCount == null || (Number.isSafeInteger(row.threadCount) && row.threadCount >= 0)) &&
    (row.sendQueueId == null ||
      (typeof row.sendQueueId === "string" && (!row.sendQueueId || isMailRouteId(row.sendQueueId))))
  )
}

// 小程序和收件箱采用相同的响应校验，收件箱可复用行索引。
export function validateMailRows(
  page: ListResponse<MailMessage>,
  mailbox?: string | ReadonlySet<string>,
  externalAccountId?: string,
  FormatError = ApiError
) {
  const mailboxId = typeof mailbox === "string" ? mailbox : undefined
  const owned = typeof mailbox === "string" ? undefined : mailbox
  if (
    !Array.isArray(page?.items) ||
    (page.nextCursor !== undefined && typeof page.nextCursor !== "string") ||
    (page.totalCount !== undefined &&
      (!Number.isSafeInteger(page.totalCount) || page.totalCount < 0))
  )
    throw new FormatError(0, "响应内容格式错误")
  const positions = new Map<string, number>()
  for (const row of page.items) {
    if (
      !validMailRow(row) ||
      positions.has(row.id) ||
      (owned && !owned.has(row.mailboxId ?? "")) ||
      !matchesMailDetail(row, { id: row.id, mailboxId, externalAccountId })
    )
      throw new FormatError(0, "响应内容格式错误")
    positions.set(row.id, positions.size)
  }
  return positions
}

export function checkedMailPage<T extends ListResponse<MailMessage>>(
  page: T,
  cursor: string,
  mailboxId?: string,
  accountId?: string
): T {
  if (page?.nextCursor && page.nextCursor === cursor) throw new ApiError(0, "响应内容格式错误")
  validateMailRows(page, mailboxId, accountId)
  return page
}

// 与服务端 resetExternalIMAPAccount 的条件一致。连接变化后相同 UID 可能指向
// 另一封信，改显示名或后台同步则不应打断阅读。
export function externalMailScope(account?: ExternalImapAccount) {
  if (!account) return
  return JSON.stringify([
    account.id,
    account.mailboxId,
    account.storageMode,
    account.host,
    account.port,
    account.tlsMode,
    account.username,
  ])
}

// 目录、列表和详情共用账号 ID，存储模式还决定整理操作走本地还是远端。
// 从缓存恢复的数据也要核对，不能用重复 ID 中的第一项推断归属。
export function checkedExternalAccounts(page: ListResponse<ExternalImapAccount>) {
  if (!Array.isArray(page?.items)) throw new ApiError(0, "响应内容格式错误")
  const ids = new Set<string>()
  for (const account of page.items) {
    if (
      typeof account?.id !== "string" ||
      !isMailRouteId(account.id) ||
      ids.has(account.id) ||
      typeof account.mailboxId !== "string" ||
      !account.mailboxId.trim() ||
      account.enabled !== true ||
      (account.storageMode !== "local" && account.storageMode !== "remote") ||
      (account.syncReadState !== undefined && typeof account.syncReadState !== "boolean") ||
      [account.name, account.username, account.oauthEmail, account.host].some(
        (value) => value != null && typeof value !== "string"
      )
    )
      throw new ApiError(0, "响应内容格式错误")
    ids.add(account.id)
  }
  return page
}
