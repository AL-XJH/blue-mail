import { apiTokenScopesEqual } from "./api-token-snapshot"
import type { SenderRuleInput } from "./sender-rule-change"
import { ApiError } from "./ui-errors"
import {
  BULK_ACTION_TIMEOUT_MS,
  MAIL_DELIVERY_TIMEOUT_MS,
  MINI_APP_SESSION_PATH,
  request,
  requireSavedItem,
  sameIds,
  trimServerText,
} from "./api-request"
import type {
  User,
  UserPreferences,
  Mailbox,
  MailboxShare,
  MailboxSharePayload,
  MailboxShareUpdatePayload,
  MailboxShareAuditEvent,
  UserNotification,
  ShareUser,
  MailFolder,
  MailLabel,
  MailMessage,
  BulkMessageAction,
  MailTranslation,
  ListResponse,
  SendPayload,
  DraftPayload,
  ScheduleSendPayload,
  ScheduledSend,
  SendQueueItem,
  SendQueueAuditEvent,
  SendQueueStatus,
  Contact,
  MailSignature,
  SignaturePayload,
  MailRule,
  MailRuleCondition,
  MailRuleAction,
  ForwardAddress,
  TelegramSettings,
  BlockedSender,
  AllowedSender,
  MailStats,
  MailStatsSummary,
  ExternalImapAccount,
  ExternalImapAccountPayload,
  ExternalImapFolder,
  ExternalImapOAuthProvider,
  ExternalImapOAuthStartPayload,
  ExternalImapSyncRun,
  MailboxApplyOptions,
  LinuxDoIdentity,
  APIToken,
} from "./api-types"

export * from "./api-types"

function notificationId(id: string) {
  return typeof id === "string" && /^[a-zA-Z0-9_-]{1,64}$/.test(id)
}

async function listNotifications({
  unread,
  limit,
  cursor,
  signal,
}: {
  unread?: boolean
  limit?: number
  cursor?: string
  signal?: AbortSignal
} = {}) {
  const params = new URLSearchParams()
  if (unread) params.set("unread", "true")
  if (limit !== undefined) params.set("limit", String(limit))
  if (cursor) params.set("cursor", cursor)
  const page = await request<ListResponse<UserNotification> & { unreadCount?: number }>(
    `/api/me/notifications${params.size ? `?${params}` : ""}`,
    { signal }
  )
  // 老版本只返回 items，可能忽略 unread 和 limit。保留已读项供旧调用方使用。
  if (
    !Array.isArray(page?.items) ||
    page.items.length > 100 ||
    (page.nextCursor !== undefined &&
      (typeof page.nextCursor !== "string" || page.nextCursor.length > 512)) ||
    (page.nextCursor && (!page.items.length || page.nextCursor === cursor))
  )
    throw new ApiError(0, "响应内容格式错误")
  const seen = new Set<string>()
  let unreadOnPage = 0
  for (const item of page.items) {
    if (
      !notificationId(item?.id) ||
      seen.has(item.id) ||
      typeof item.title !== "string" ||
      typeof item.body !== "string" ||
      typeof item.createdAt !== "string" ||
      !Number.isFinite(Date.parse(item.createdAt)) ||
      (item.readAt != null &&
        (typeof item.readAt !== "string" || !Number.isFinite(Date.parse(item.readAt))))
    )
      throw new ApiError(0, "响应内容格式错误")
    seen.add(item.id)
    if (!item.readAt) unreadOnPage++
  }
  if (
    page.unreadCount !== undefined &&
    (!Number.isSafeInteger(page.unreadCount) ||
      page.unreadCount < unreadOnPage ||
      (limit !== undefined && page.items.length > limit))
  )
    throw new ApiError(0, "响应内容格式错误")
  return page
}

async function markNotificationsRead(ids: string[], batch: boolean) {
  const count = ids.length
  if (!count || count > 100 || new Set(ids).size !== count || !ids.every(notificationId))
    throw new ApiError(400, "请选择有效的通知。")
  const result = await request<{ ok: boolean; updated?: number; unreadCount?: number }>(
    batch ? "/api/me/notifications/read" : `/api/me/notifications/${ids[0]}/read`,
    { method: "POST", body: batch ? JSON.stringify({ ids }) : undefined }
  )
  // 单条旧回执只有 ok。重复确认同一通知时 updated 可以为零。
  if (
    result?.ok !== true ||
    ((batch || result.updated !== undefined || result.unreadCount !== undefined) &&
      (typeof result.updated !== "number" ||
        !Number.isSafeInteger(result.updated) ||
        result.updated < 0 ||
        result.updated > count ||
        typeof result.unreadCount !== "number" ||
        !Number.isSafeInteger(result.unreadCount) ||
        result.unreadCount < 0))
  )
    throw new ApiError(0, "响应内容格式错误")
  return result
}

async function saveMailboxShare(
  payload: MailboxSharePayload | MailboxShareUpdatePayload,
  previous?: MailboxShare
) {
  const path = "/api/me/mailbox-shares" + (previous ? "/" + encodeURIComponent(previous.id) : "")
  const item = requireSavedItem(
    await request<MailboxShare>(path, { method: "POST", body: JSON.stringify(payload) }),
    previous?.id
  )
  // 写入后服务端会回读共享，期间可能又被修改。核对实际授予的范围和版本。
  const target = "mailboxId" in payload ? payload : previous
  const custom = payload.scope === "custom"
  const expiry = payload.expiresAt ?? previous?.expiresAt
  const expires =
    payload.expiresInDays === undefined ? expiry !== undefined : payload.expiresInDays > 0
  if (
    !target ||
    item.mailboxId !== target.mailboxId ||
    item.sharedWithUserId !== target.sharedWithUserId ||
    !Number.isSafeInteger(item.version) ||
    item.version < 1 ||
    ("version" in payload && item.version !== payload.version + 1) ||
    (item.status !== "active" && item.status !== "expiring") ||
    item.revokedAt !== undefined ||
    item.leftAt !== undefined ||
    item.scope !== payload.scope ||
    item.includeStarred !== (custom && payload.includeStarred) ||
    !sameIds(item.folderIds, custom ? payload.folderIds : []) ||
    !sameIds(item.labelIds, custom ? payload.labelIds : []) ||
    item.allowAttachments !== payload.allowAttachments ||
    (expires
      ? typeof item.expiresAt !== "string" || !Number.isFinite(Date.parse(item.expiresAt))
      : item.expiresAt !== undefined) ||
    (payload.expiresInDays === undefined &&
      expiry !== undefined &&
      Date.parse(item.expiresAt ?? "") !== Date.parse(expiry))
  )
    throw new ApiError(0, "响应内容格式错误")
  return item
}

async function endMailboxShare(id: string, leave: boolean) {
  const path = "/api/me/mailbox-shares/" + encodeURIComponent(id) + (leave ? "/leave" : "")
  const result = await request<{ ok: boolean }>(path, { method: "DELETE" })
  if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
  return result
}

function forwardRecipient(value: string) {
  // 后端只归一化域名，外部地址的本地部分保留大小写、撇号和加号。
  const address = trimServerText(value)
  const at = address.lastIndexOf("@") + 1
  return address.slice(0, at) + address.slice(at).toLowerCase().replace(/\.$/, "")
}

function sameRuleConditions(actual: MailRuleCondition[], expected: MailRuleCondition[]): boolean {
  if (!Array.isArray(actual) || !actual.length || actual.length !== expected.length) return false
  return actual.every((item, index) => {
    if (!item) return false
    const input = expected[index]
    if (input.conditions?.length) {
      return (
        item.matchMode === (input.matchMode || "all") &&
        sameRuleConditions(item.conditions ?? [], input.conditions)
      )
    }
    if (item.conditions !== undefined || item.field !== input.field) return false
    if (input.field === "all") return item.operator === "equals" && item.value === "true"
    return (
      item.operator === (input.operator || "contains") && item.value === trimServerText(input.value)
    )
  })
}

function sameRuleAction(item: MailRuleAction, input: MailRuleAction, global: boolean) {
  if (item?.type !== input.type) return false
  const labelId = trimServerText(input.labelId)
  // 全局规则的标签 ID 由后端解析为名称，具体邮箱的 ID 必须逐项匹配。
  const resolveName = global && input.type === "label" && labelId !== ""
  if ((item.labelId ?? "") !== (resolveName ? "" : labelId)) return false
  const value = trimServerText(input.value)
  if (resolveName && !value) return typeof item.value === "string" && !!item.value.trim()
  return (item.value ?? "") === (input.type === "forward" ? forwardRecipient(value) : value)
}

function readForwardAddress(item: ForwardAddress, expectedId?: string, expectedEmail?: string) {
  const { id, email, verified, createdAt, verifiedAt, expiresAt } = requireSavedItem(
    item,
    expectedId
  )
  const validTime = (value: unknown) =>
    typeof value === "string" && Number.isFinite(Date.parse(value))
  if (
    typeof email !== "string" ||
    !/^[^\s@]+@[^\s@]+$/.test(email) ||
    typeof verified !== "boolean" ||
    !validTime(createdAt) ||
    (verified ? !validTime(verifiedAt) || expiresAt !== undefined : verifiedAt !== undefined) ||
    (expiresAt !== undefined && !validTime(expiresAt)) ||
    (expectedId !== undefined && !verified)
  )
    throw new ApiError(0, "响应内容格式错误")
  if (expectedEmail !== undefined && email !== forwardRecipient(expectedEmail))
    throw new ApiError(0, "响应内容格式错误")
  return {
    id,
    email,
    verified,
    createdAt,
    ...(verifiedAt && { verifiedAt }),
    ...(expiresAt && { expiresAt }),
  }
}

type ContactInput = Pick<Contact, "email" | "name" | "note">

function readContact(item: Contact, expected?: ContactInput, expectedId?: string): Contact {
  const { id, email, name, note, createdAt } = requireSavedItem(item, expectedId)
  if (
    typeof email !== "string" ||
    !/^[^\s@,;<>]+@[^\s@,;<>]+$/.test(email) ||
    typeof name !== "string" ||
    typeof note !== "string" ||
    typeof createdAt !== "string" ||
    !Number.isFinite(Date.parse(createdAt))
  )
    throw new ApiError(0, "响应内容格式错误")
  // 服务端按邮箱 upsert，姓名留空时使用规范化后的邮箱。
  if (
    expected &&
    (email !== trimServerText(expected.email).toLowerCase() ||
      name !== (trimServerText(expected.name) || email) ||
      note !== trimServerText(expected.note))
  )
    throw new ApiError(0, "响应内容格式错误")
  // 只保留通讯录字段，避免额外属性与缓存的删除标记冲突。
  return { id, email, name, note, createdAt }
}

function readSignature(item: MailSignature, id?: string, expected?: Partial<SignaturePayload>) {
  requireSavedItem(item, id)
  if (
    typeof item.mailboxId !== "string" ||
    typeof item.name !== "string" ||
    !item.name.trim() ||
    typeof item.content !== "string" ||
    !item.content.trim() ||
    typeof item.isDefault !== "boolean" ||
    (expected?.isDefault !== undefined && expected.isDefault !== item.isDefault)
  )
    throw new ApiError(0, "响应内容格式错误")
  // 更新只核对实际提交的字段。服务端对三项文本都使用 strings.TrimSpace。
  if (expected) {
    for (const key of ["mailboxId", "name", "content"] as const) {
      const value = expected[key]
      if (value !== undefined && trimServerText(value) !== item[key])
        throw new ApiError(0, "响应内容格式错误")
    }
  }
  return item
}

type SenderList = "blocked-senders" | "allowed-senders"

type SenderRow = BlockedSender | AllowedSender

function readSender(row: SenderRow): SenderRow {
  const { id, mailboxId, email, reason, createdAt } = requireSavedItem(row)
  // 旧版可能存下格式不合法的地址，仍要允许用户看到并删除这些记录。
  if (
    typeof mailboxId !== "string" ||
    typeof email !== "string" ||
    !email.trim() ||
    typeof reason !== "string" ||
    typeof createdAt !== "string" ||
    !Number.isFinite(Date.parse(createdAt))
  )
    throw new ApiError(0, "响应内容格式错误")
  return { id, mailboxId, email, reason, createdAt }
}

async function senderDirectory(list: SenderList): Promise<ListResponse<SenderRow>> {
  const data = await request<ListResponse<SenderRow>>(`/api/me/${list}`)
  if (
    !Array.isArray(data?.items) ||
    data.nextCursor ||
    (data.totalCount !== undefined && data.totalCount !== data.items.length)
  )
    throw new ApiError(0, "响应内容格式错误")
  // 确认弹窗按作用域和地址查找冲突。重复行会让索引静默覆盖待删除的规则。
  const ids = new Set<string>()
  const addresses = new Set<string>()
  const items = data.items.map((row) => {
    const item = readSender(row)
    const key = JSON.stringify([item.mailboxId, item.email.toLowerCase()])
    if (ids.has(item.id) || addresses.has(key)) throw new ApiError(0, "响应内容格式错误")
    ids.add(item.id)
    addresses.add(key)
    return item
  })
  return { items }
}

async function saveSender(list: SenderList, payload: SenderRuleInput): Promise<SenderRow> {
  const mailboxId = trimServerText(payload.mailboxId)
  const email = trimServerText(payload.email).toLowerCase()
  const reason = trimServerText(payload.reason)
  const response = await request<SenderRow>(`/api/me/${list}`, {
    method: "POST",
    body: JSON.stringify(payload),
  })
  const item = readSender(response)
  const { removedOpposite } = response
  if (
    item.mailboxId !== (mailboxId === "all" ? "" : mailboxId) ||
    item.email !== email ||
    item.reason !== reason ||
    (removedOpposite !== undefined && typeof removedOpposite !== "boolean")
  )
    throw new ApiError(0, "响应内容格式错误")
  return removedOpposite === undefined ? item : { ...item, removedOpposite }
}

async function deleteSender(list: SenderList, id: string) {
  const result = await request<{ ok: boolean }>(`/api/me/${list}/${encodeURIComponent(id)}`, {
    method: "DELETE",
  })
  if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
  return result
}

// 查询缓存会持久化到 sessionStorage。仅复制元数据，防止额外返回的明文凭据进入快照。
function tokenMetadata(item: APIToken, expectedId?: string): APIToken {
  const {
    id,
    name,
    disabled,
    revoked = false,
    scopes,
    createdAt,
    updatedAt,
    lastUsedAt,
    expiresAt,
  } = requireSavedItem(item, expectedId)
  const validTime = (value: unknown) =>
    typeof value === "string" && Number.isFinite(Date.parse(value))
  if (
    typeof name !== "string" ||
    !name.trim() ||
    typeof disabled !== "boolean" ||
    typeof revoked !== "boolean" ||
    (revoked && !disabled) ||
    (scopes !== null &&
      (!Array.isArray(scopes) ||
        scopes.some((scope) => typeof scope !== "string" || !scope.trim()))) ||
    !validTime(createdAt) ||
    !validTime(updatedAt) ||
    (lastUsedAt !== undefined && !validTime(lastUsedAt)) ||
    (expiresAt !== undefined && !validTime(expiresAt))
  )
    throw new ApiError(0, "响应内容格式错误")
  // 旧记录的空 scopes 可能序列化为 null。
  return {
    id,
    name,
    disabled,
    revoked,
    scopes: scopes ?? [],
    createdAt,
    updatedAt,
    lastUsedAt,
    expiresAt,
  }
}

// 写入后服务端重新读取 Token。并发改动可能先于回读生效，不能把冲突当成成功。
function confirmTokenWrite(
  raw: APIToken,
  expected: Partial<Pick<APIToken, "name" | "scopes" | "disabled" | "expiresAt">>,
  id?: string
) {
  const item = tokenMetadata(raw, id)
  if (
    item.revoked ||
    (expected.name !== undefined && item.name !== expected.name.trim()) ||
    (expected.disabled !== undefined && item.disabled !== expected.disabled) ||
    (expected.scopes !== undefined && !apiTokenScopesEqual(expected.scopes, item.scopes)) ||
    (expected.expiresAt !== undefined &&
      Date.parse(expected.expiresAt) !== Date.parse(item.expiresAt ?? "")) ||
    (id === undefined && (!item.expiresAt || item.disabled))
  )
    throw new ApiError(0, "响应内容格式错误")
  return item
}

// 设置会写入查询快照，只保留公开状态，不能把额外返回的机器人令牌带进缓存。
function telegramMetadata(data: TelegramSettings): TelegramSettings {
  if (
    typeof data?.available !== "boolean" ||
    typeof data.configured !== "boolean" ||
    typeof data.tokenSet !== "boolean" ||
    typeof data.enabled !== "boolean" ||
    typeof data.botUsername !== "string" ||
    typeof data.chatId !== "string" ||
    data.configured !== (data.tokenSet && !!data.chatId.trim()) ||
    (data.lastDeliveredAt !== undefined && typeof data.lastDeliveredAt !== "string") ||
    (data.lastError !== undefined && typeof data.lastError !== "string")
  )
    throw new ApiError(0, "响应内容格式错误")
  return {
    available: data.available,
    configured: data.configured,
    tokenSet: data.tokenSet,
    enabled: data.enabled,
    botUsername: data.botUsername,
    chatId: data.chatId,
    lastDeliveredAt: data.lastDeliveredAt,
    lastError: data.lastError,
  }
}

const externalAccountsPath = "/api/me/external-imap-accounts"

function externalAccountPath(id: string) {
  if (typeof id !== "string" || !id.trim() || id === "." || id === "..")
    throw new ApiError(400, "邮箱配置已变化，请关闭窗口重新打开后重试")
  return externalAccountsPath + "/" + encodeURIComponent(id)
}

async function saveExternalAccount(payload: ExternalImapAccountPayload, update?: { id: string }) {
  const path = update ? externalAccountPath(update.id) : externalAccountsPath
  const account = requireSavedItem(
    await request<ExternalImapAccount>(path, {
      method: "POST",
      body: JSON.stringify(payload),
      // 创建时服务端本身就有 15 秒探活窗口，更新连接还可能清理本地镜像。
      timeoutMs: update ? BULK_ACTION_TIMEOUT_MS : MAIL_DELIVERY_TIMEOUT_MS,
    }),
    update?.id
  )
  // 与 normalizeExternalIMAPPayload 一致，空名称在清理用户名空白之前回退。
  const trim = (value: string) => value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")
  const name = trim(payload.name).replace(/\p{White_Space}+/gu, " ") || payload.username
  if (
    account.mailboxId !== trim(payload.mailboxId) ||
    account.name !== name ||
    account.host !== trim(payload.host).toLowerCase() ||
    account.port !== (payload.port > 0 ? payload.port : payload.tlsMode === "tls" ? 993 : 143) ||
    account.tlsMode !== payload.tlsMode ||
    account.username !== trim(payload.username) ||
    (account.authMode !== "password" && (!update || account.authMode !== "oauth2")) ||
    account.storageMode !== payload.storageMode ||
    account.syncReadState !== payload.syncReadState ||
    account.enabled !== payload.enabled
  )
    throw new ApiError(0, "响应内容格式错误")
  return account
}

// 旧邮件的空地址切片会编码为 null。回复已发送邮件时允许手动补收件人，
// 其它格式错误则在进入列表和详情状态前拒绝，避免误用另一封信的回复地址。
function readLocalMessage(item: MailMessage, expectedId?: string, mailboxId?: string) {
  requireSavedItem(item, expectedId)
  if (
    (mailboxId && item.mailboxId !== mailboxId) ||
    typeof item.from !== "string" ||
    (item.fromName !== undefined && typeof item.fromName !== "string") ||
    (item.replyTo !== undefined && typeof item.replyTo !== "string") ||
    typeof item.subject !== "string" ||
    typeof item.isRead !== "boolean" ||
    typeof item.isStarred !== "boolean"
  )
    throw new ApiError(0, "响应内容格式错误")
  for (const key of ["to", "cc"] as const) {
    if (item[key] === null) item[key] = []
    if (!Array.isArray(item[key]) || item[key].some((address) => typeof address !== "string"))
      throw new ApiError(0, "响应内容格式错误")
  }
  return item
}

// 本地邮箱与外部 IMAP 都会回传实际星标值，不能让空回执确认乐观更新。
async function saveStar(path: string, starred: boolean) {
  const result = await request<{ ok: boolean; starred: boolean }>(path, {
    method: "POST",
    body: JSON.stringify({ starred }),
  })
  if (result?.ok !== true || result.starred !== starred) throw new ApiError(0, "响应内容格式错误")
  return result
}

export const api = {
  miniAppSession: (initData: string) =>
    request<{ ok: boolean; user: User }>(MINI_APP_SESSION_PATH, {
      method: "POST",
      body: JSON.stringify({ initData }),
    }),
  linuxDoIdentity: async () => {
    const result = await request<LinuxDoIdentity>("/api/me/auth/linuxdo")
    if (
      typeof result?.linked !== "boolean" ||
      (result.username !== undefined && typeof result.username !== "string")
    )
      throw new ApiError(0, "响应内容格式错误")
    return result
  },
  startLinuxDoLink: (payload: { currentPassword: string; twoFactorCode?: string }) =>
    request<{ url: string }>("/api/me/auth/linuxdo/link", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  unlinkLinuxDo: async (payload: { currentPassword: string; twoFactorCode?: string }) => {
    const result = await request<{ ok: boolean; unlinked: boolean }>("/api/me/auth/linuxdo", {
      method: "DELETE",
      body: JSON.stringify(payload),
    })
    // unlinked 为 false 表示本次没有需要删除的记录，最终状态同样是未绑定。
    if (result?.ok !== true || typeof result.unlinked !== "boolean")
      throw new ApiError(0, "响应内容格式错误")
    return result
  },
  updateProfile: async (userId: string, payload: { displayName: string }) => {
    const result = await request<{ user: User }>("/api/me/profile", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    const { id, displayName } = requireSavedItem(result?.user, userId)
    if (!userId || !displayName || displayName !== payload.displayName.trim())
      throw new ApiError(0, "响应内容格式错误")
    return { user: { id, displayName } }
  },
  updatePreferences: async (payload: UserPreferences) => {
    const result = await request<{ preferences: UserPreferences }>("/api/me/preferences", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    // 此偏好决定邮件打开时是否自动请求外部资源，只接受本次明确选择的值。
    const showRemoteImages = result?.preferences?.showRemoteImages
    if (typeof showRemoteImages !== "boolean" || showRemoteImages !== payload.showRemoteImages)
      throw new ApiError(0, "响应内容格式错误")
    return { preferences: { showRemoteImages } }
  },
  updateAvatar: async (file: File) => {
    const form = new FormData()
    form.append("file", file)
    const result = await request<{ ok: boolean; avatarUrl: string }>("/api/me/avatar", {
      method: "POST",
      body: form,
    })
    if (
      result?.ok !== true ||
      typeof result.avatarUrl !== "string" ||
      !result.avatarUrl.startsWith("/api/me/avatar?v=")
    )
      throw new ApiError(0, "响应内容格式错误")
    return result
  },
  deleteAvatar: async () => {
    const result = await request<{ ok: boolean }>("/api/me/avatar", { method: "DELETE" })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  changePassword: async (payload: { currentPassword: string; newPassword: string }) => {
    const result = await request<{ ok: boolean }>("/api/me/password", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  apiTokens: async () => {
    const result = await request<ListResponse<APIToken>>("/api/me/api-tokens")
    if (!Array.isArray(result?.items)) throw new ApiError(0, "响应内容格式错误")
    return { items: result.items.map((item) => tokenMetadata(item)) }
  },
  createApiToken: async (payload: {
    name: string
    expiresAt?: string
    scopes: string[]
    currentPassword: string
    twoFactorCode?: string
  }) => {
    const result = await request<{ token: string; item: APIToken }>("/api/me/api-tokens", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    if (typeof result?.token !== "string" || !result.token.trim())
      throw new ApiError(0, "响应内容格式错误")
    return { token: result.token, item: confirmTokenWrite(result.item, payload) }
  },
  updateApiToken: async (
    id: string,
    payload: {
      name?: string
      expiresAt?: string
      disabled?: boolean
      scopes?: string[]
      currentPassword?: string
      twoFactorCode?: string
    }
  ) => {
    const item = await request<APIToken>(`/api/me/api-tokens/${id}`, {
      method: "POST",
      body: JSON.stringify(payload),
    })
    return confirmTokenWrite(item, payload, id)
  },
  deleteApiToken: async (id: string) => {
    const result = await request<{ ok: boolean }>(`/api/me/api-tokens/${id}`, {
      method: "DELETE",
    })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  setupTwoFactor: async (currentPassword: string) => {
    const data = await request<{ secret: string; otpauthUrl: string }>("/api/me/2fa/setup", {
      method: "POST",
      body: JSON.stringify({ currentPassword }),
    })
    // 手动绑定与扫码必须使用同一个密钥。错误回执不能生成看似有效的二维码。
    if (
      typeof data?.secret !== "string" ||
      !/^[A-Z2-7]{32}$/.test(data.secret) ||
      typeof data.otpauthUrl !== "string" ||
      !data.otpauthUrl.startsWith("otpauth://totp/")
    )
      throw new ApiError(0, "响应内容格式错误")
    let secrets: string[]
    try {
      secrets = new URL(data.otpauthUrl).searchParams.getAll("secret")
    } catch {
      throw new ApiError(0, "响应内容格式错误")
    }
    if (secrets.length !== 1 || secrets[0] !== data.secret)
      throw new ApiError(0, "响应内容格式错误")
    return { secret: data.secret, otpauthUrl: data.otpauthUrl }
  },
  setTwoFactor: async (userId: string, enabled: boolean, code: string, currentPassword: string) => {
    const data = await request<{ user: User }>(
      enabled ? "/api/me/2fa/enable" : "/api/me/2fa/disable",
      { method: "POST", body: JSON.stringify({ code, currentPassword }) }
    )
    if (data?.user?.id !== userId || data.user.twoFactorEnabled !== enabled)
      throw new ApiError(0, "响应内容格式错误")
    return enabled
  },
  contacts: async (): Promise<ListResponse<Contact>> => {
    const list = await request<ListResponse<Contact>>("/api/me/contacts")
    if (
      !Array.isArray(list?.items) ||
      list.nextCursor ||
      (list.totalCount !== undefined && list.totalCount !== list.items.length)
    )
      throw new ApiError(0, "响应内容格式错误")
    const ids = new Set<string>()
    const addresses = new Set<string>()
    const items = list.items.map((row) => {
      const item = readContact(row)
      const address = item.email.toLowerCase()
      if (ids.has(item.id) || addresses.has(address)) throw new ApiError(0, "响应内容格式错误")
      ids.add(item.id)
      addresses.add(address)
      return item
    })
    return { ...list, items }
  },
  createContact: async (payload: ContactInput, expectedId?: string) => {
    const item = await request<Contact>("/api/me/contacts", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    return readContact(item, payload, expectedId)
  },
  deleteContact: async (id: string) => {
    const result = await request<{ ok: boolean }>(`/api/me/contacts/${encodeURIComponent(id)}`, {
      method: "DELETE",
    })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  signatures: async () => {
    const list = await request<ListResponse<MailSignature>>("/api/me/signatures")
    if (!Array.isArray(list?.items)) throw new ApiError(0, "响应内容格式错误")
    const seen = new Set<string>()
    for (const item of list.items) {
      const { id } = readSignature(item)
      if (seen.has(id)) throw new ApiError(0, "响应内容格式错误")
      seen.add(id)
    }
    return list
  },
  createSignature: async (payload: SignaturePayload) => {
    const item = await request<MailSignature>("/api/me/signatures", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    return readSignature(item, undefined, payload)
  },
  updateSignature: async (id: string, payload: Partial<SignaturePayload>) => {
    if (!id.trim()) throw new ApiError(0, "签名 ID 无效")
    const item = await request<MailSignature>(`/api/me/signatures/${encodeURIComponent(id)}`, {
      method: "POST",
      body: JSON.stringify(payload),
    })
    return readSignature(item, id, payload)
  },
  setDefaultSignature: async (id: string) => {
    if (!id.trim()) throw new ApiError(0, "签名 ID 无效")
    const item = await request<MailSignature>(
      `/api/me/signatures/${encodeURIComponent(id)}/default`,
      { method: "POST" }
    )
    return readSignature(item, id, { isDefault: true })
  },
  deleteSignature: async (id: string) => {
    if (!id.trim()) throw new ApiError(0, "签名 ID 无效")
    const result = await request<{ ok: boolean }>(`/api/me/signatures/${encodeURIComponent(id)}`, {
      method: "DELETE",
    })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  defaultSignature: async (mailboxId?: string) => {
    const result = await request<{ signature: MailSignature | null }>(
      `/api/me/signatures/default${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    )
    if (result?.signature === null) return result
    const item = readSignature(result?.signature, undefined, { isDefault: true })
    if (item.mailboxId && item.mailboxId !== mailboxId) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  rules: () => request<ListResponse<MailRule>>("/api/me/rules"),
  createRule: async (payload: {
    mailboxId: string
    name: string
    matchMode: "all" | "any"
    conditions: MailRuleCondition[]
    actions: MailRuleAction[]
    applyToExisting: boolean
    stopProcessing: boolean
    enabled: boolean
  }) => {
    const item = requireSavedItem(
      await request<MailRule>("/api/me/rules", { method: "POST", body: JSON.stringify(payload) })
    )
    const mailboxId = trimServerText(payload.mailboxId)
    const validCount = (value?: number) =>
      value === undefined || (Number.isSafeInteger(value) && value >= 0)
    // 服务端会规范化条件、标签名和转发地址。核对适用范围、执行开关和动作顺序。
    if (
      item.mailboxId !== (mailboxId === "all" ? "" : mailboxId) ||
      item.name !== (trimServerText(payload.name) || "收件规则") ||
      item.matchMode !== payload.matchMode ||
      item.enabled !== payload.enabled ||
      item.applyToExisting !== payload.applyToExisting ||
      item.stopProcessing !== payload.stopProcessing ||
      !sameRuleConditions(item.conditions, payload.conditions) ||
      !Array.isArray(item.actions) ||
      item.actions.length !== payload.actions.length ||
      !item.actions.length ||
      item.actions.some(
        (action, index) => !sameRuleAction(action, payload.actions[index], !item.mailboxId)
      ) ||
      !validCount(item.appliedExistingCount) ||
      !validCount(item.appliedExistingFailed)
    )
      throw new ApiError(0, "响应内容格式错误")
    return item
  },
  deleteRule: async (id: string) => {
    const result = await request<{ ok: boolean }>("/api/me/rules/" + encodeURIComponent(id), {
      method: "DELETE",
    })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  telegramSettings: async () =>
    telegramMetadata(await request<TelegramSettings>("/api/me/telegram")),
  saveTelegramSettings: async (payload: {
    botToken?: string
    chatId: string
    enabled: boolean
    currentPassword?: string
    twoFactorCode?: string
  }) => {
    const item = telegramMetadata(
      await request<TelegramSettings>("/api/me/telegram", {
        method: "POST",
        body: JSON.stringify(payload),
      })
    )
    if (
      !item.configured ||
      item.chatId !== payload.chatId.trim() ||
      item.enabled !== payload.enabled
    )
      throw new ApiError(0, "响应内容格式错误")
    return item
  },
  deleteTelegramSettings: async () => {
    const result = await request<{ ok: boolean }>("/api/me/telegram", { method: "DELETE" })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  testTelegramSettings: async () => {
    const result = await request<{ ok: boolean }>("/api/me/telegram/test", { method: "POST" })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  forwardAddresses: async (): Promise<ListResponse<ForwardAddress>> => {
    const list = await request<ListResponse<ForwardAddress>>("/api/me/forward-addresses")
    if (!Array.isArray(list?.items)) throw new ApiError(0, "响应内容格式错误")
    const ids = new Set<string>()
    const emails = new Set<string>()
    const items = list.items.map((row) => {
      const item = readForwardAddress(row)
      if (ids.has(item.id) || emails.has(item.email)) throw new ApiError(0, "响应内容格式错误")
      ids.add(item.id)
      emails.add(item.email)
      return item
    })
    return { items }
  },
  requestForwardAddressVerification: async (email: string) => {
    const item = await request<ForwardAddress>("/api/me/forward-addresses/request", {
      method: "POST",
      body: JSON.stringify({ email }),
    })
    return readForwardAddress(item, undefined, email)
  },
  verifyForwardAddress: async (id: string, code: string, email?: string) => {
    const item = await request<ForwardAddress>(
      `/api/me/forward-addresses/${encodeURIComponent(id)}/verify`,
      { method: "POST", body: JSON.stringify({ code }) }
    )
    return readForwardAddress(item, id, email)
  },
  deleteForwardAddress: async (id: string) => {
    const result = await request<{ ok: boolean }>(
      `/api/me/forward-addresses/${encodeURIComponent(id)}`,
      {
        method: "DELETE",
      }
    )
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  blockedSenders: () => senderDirectory("blocked-senders"),
  createBlockedSender: (payload: SenderRuleInput) => saveSender("blocked-senders", payload),
  deleteBlockedSender: (id: string) => deleteSender("blocked-senders", id),
  allowedSenders: () => senderDirectory("allowed-senders"),
  createAllowedSender: (payload: SenderRuleInput) => saveSender("allowed-senders", payload),
  deleteAllowedSender: (id: string) => deleteSender("allowed-senders", id),
  mailStats: (mailboxId?: string, signal?: AbortSignal) =>
    request<MailStats>(
      `/api/me/stats${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`,
      { signal }
    ),
  // 列表页只要星标/未读这些计数：不拉按文件夹聚合，省掉一半以上的统计查询时间。
  mailStatsSummary: (mailboxId?: string, signal?: AbortSignal) =>
    request<MailStatsSummary>(
      `/api/me/stats/summary${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`,
      { signal }
    ),
  cleanupMail: async (payload: {
    mailboxId: string
    target: "empty-trash" | "empty-spam" | "archive-read-inbox"
  }) => {
    // 服务端缺省 ID 会选择默认邮箱。批量删除只能作用于用户明确确认的邮箱。
    if (
      typeof payload.mailboxId !== "string" ||
      !payload.mailboxId ||
      /[\s\p{White_Space}]/u.test(payload.mailboxId)
    )
      throw new ApiError(400, "请先选择一个本地邮箱")
    const result = await request<{ ok: boolean; affected: number }>("/api/me/cleanup", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: BULK_ACTION_TIMEOUT_MS,
    })
    if (result?.ok !== true || !Number.isSafeInteger(result.affected) || result.affected < 0)
      throw new ApiError(0, "响应内容格式错误")
    return result
  },
  mailboxApplyOptions: async () => {
    const options = await request<MailboxApplyOptions>("/api/me/mailbox-apply-options")
    if (typeof options?.enabled !== "boolean" || !Array.isArray(options.domains))
      throw new ApiError(0, "响应内容格式错误")
    const ids = new Set<string>()
    for (const domain of options.domains) {
      const { id, name } = requireSavedItem(domain)
      if (ids.has(id) || id !== trimServerText(id) || typeof name !== "string" || !name.trim())
        throw new ApiError(0, "响应内容格式错误")
      ids.add(id)
    }
    return options
  },
  applyMailbox: async (
    payload: { domainId: string; localPart: string; displayName: string },
    userId: string,
    domainName: string
  ) => {
    const mailbox = requireSavedItem(
      await request<Mailbox>("/api/me/mailboxes/apply", {
        method: "POST",
        body: JSON.stringify(payload),
      })
    )
    // 服务端提交后才回读邮箱。只有仍归申请人所有的原地址能加入自有邮箱列表。
    const prefix = trimServerText(payload.localPart).toLowerCase()
    if (
      mailbox.userId !== userId ||
      mailbox.domainId !== payload.domainId ||
      mailbox.localPart !== prefix ||
      mailbox.address !== prefix + "@" + domainName ||
      mailbox.displayName !== (trimServerText(payload.displayName) || mailbox.address) ||
      mailbox.status !== "active" ||
      (mailbox.access !== undefined && mailbox.access !== "owner") ||
      !Number.isSafeInteger(mailbox.quotaMb) ||
      mailbox.quotaMb < 0
    )
      throw new ApiError(0, "响应内容格式错误")
    return mailbox
  },
  shareUsers: (q: string, signal?: AbortSignal) =>
    request<ListResponse<ShareUser>>(`/api/me/share-users?q=${encodeURIComponent(q)}`, { signal }),
  mailboxShares: (mailboxId?: string, signal?: AbortSignal) =>
    request<ListResponse<MailboxShare>>(
      `/api/me/mailbox-shares${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`,
      { signal }
    ),
  receivedMailboxShares: (signal?: AbortSignal) =>
    request<ListResponse<MailboxShare>>("/api/me/mailbox-shares/received", { signal }),
  createMailboxShare: (payload: MailboxSharePayload) => saveMailboxShare(payload),
  updateMailboxShare: (share: MailboxShare, payload: MailboxShareUpdatePayload) =>
    saveMailboxShare(payload, share),
  deleteMailboxShare: (id: string) => endMailboxShare(id, false),
  leaveMailboxShare: (id: string) => endMailboxShare(id, true),
  mailboxShareAudit: (id: string, signal?: AbortSignal) =>
    request<ListResponse<MailboxShareAuditEvent>>(`/api/me/mailbox-shares/${id}/audit`, { signal }),
  notifications: listNotifications,
  readNotification: (id: string) => markNotificationsRead([id], false),
  readNotifications: (ids: string[]) => markNotificationsRead(ids, true),
  externalImapAccounts: (mailboxId?: string, signal?: AbortSignal) =>
    request<ListResponse<ExternalImapAccount>>(
      `/api/me/external-imap-accounts${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`,
      { signal }
    ),
  createExternalImapAccount: (payload: ExternalImapAccountPayload) => saveExternalAccount(payload),
  updateExternalImapAccount: (id: string, payload: ExternalImapAccountPayload) =>
    saveExternalAccount(payload, { id }),
  deleteExternalImapAccount: async (id: string) => {
    const result = await request<{ ok: boolean }>(externalAccountPath(id), {
      method: "DELETE",
      timeoutMs: BULK_ACTION_TIMEOUT_MS,
    })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  startExternalImapOAuth: (
    provider: ExternalImapOAuthProvider,
    payload: ExternalImapOAuthStartPayload,
    signal?: AbortSignal
  ) =>
    request<{ url: string }>(`/api/me/external-imap-oauth/${provider}/start`, {
      signal,
      method: "POST",
      body: JSON.stringify(payload),
    }),
  testExternalImapAccount: async (id: string) => {
    const result = await request<{ ok: boolean; folders: number }>(
      externalAccountPath(id) + "/test",
      {
        method: "POST",
        timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
      }
    )
    if (result?.ok !== true || !Number.isSafeInteger(result.folders) || result.folders < 0)
      throw new ApiError(0, "响应内容格式错误")
    return result
  },
  syncExternalImapAccount: async (id: string) => {
    const run = requireSavedItem(
      await request<ExternalImapSyncRun>(externalAccountPath(id) + "/sync", {
        method: "POST",
        timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
      })
    )
    if (
      run.accountId !== id ||
      run.status !== "ok" ||
      run.failed !== 0 ||
      ![run.imported, run.skipped].every((count) => Number.isSafeInteger(count) && count >= 0)
    )
      throw new ApiError(0, "响应内容格式错误")
    return run
  },
  myMailboxes: async () => {
    const list = await request<ListResponse<Mailbox>>("/api/mail/mailboxes")
    // Mini App 在没有 initData 时要凭此响应切换会话。先验证目录，再让页面使用它。
    if (
      !Array.isArray(list?.items) ||
      list.items.some(
        (item) =>
          typeof item?.id !== "string" ||
          !item.id.trim() ||
          typeof item.address !== "string" ||
          !item.address.trim() ||
          (item.access !== undefined && item.access !== "owner" && item.access !== "read")
      )
    )
      throw new ApiError(0, "响应内容格式错误")
    return list
  },
  myOwnedMailboxes: () => request<ListResponse<Mailbox>>("/api/mail/mailboxes?owned=1"),
  externalMailAccounts: () =>
    request<ListResponse<ExternalImapAccount>>("/api/mail/external-accounts"),
  setExternalAccountOrder: (accountIds: string[]) =>
    request<{ ok: boolean; accountIds: string[] }>("/api/me/external-imap-account-order", {
      method: "POST",
      body: JSON.stringify({ accountIds }),
    }),
  externalFolders: (id: string, all = false) =>
    request<ListResponse<ExternalImapFolder>>(
      `/api/mail/external-accounts/${id}/folders${all ? "?all=1" : ""}`
    ),
  setExternalHiddenFolders: (id: string, folders: string[]) =>
    request<{ ok: boolean; hiddenFolders: string[] }>(
      `/api/me/external-imap-accounts/${id}/hidden-folders`,
      { method: "POST", body: JSON.stringify({ folders }) }
    ),
  setExternalFolderOrder: (id: string, folders: string[]) =>
    request<{ ok: boolean; folders: string[] }>(
      `/api/me/external-imap-accounts/${id}/folder-order`,
      { method: "POST", body: JSON.stringify({ folders }) }
    ),
  externalMessages: (
    id: string,
    folder: string,
    cursor = "",
    q = "",
    limit = 30,
    filter = "",
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams({ folder, cursor, q })
    params.set("limit", String(limit))
    if (filter) params.set("filter", filter)
    return request<ListResponse<MailMessage>>(
      `/api/mail/external-accounts/${id}/messages?${params.toString()}`,
      { signal }
    )
  },
  externalMessage: (id: string, remoteId: string, signal?: AbortSignal) =>
    request<MailMessage>(
      `/api/mail/external-accounts/${id}/messages/${encodeURIComponent(remoteId)}`,
      { signal }
    ),
  markExternalRead: (id: string, remoteId: string, read: boolean) =>
    request<{ ok: boolean; read: boolean }>(
      `/api/mail/external-accounts/${id}/messages/${encodeURIComponent(remoteId)}/mark-read`,
      { method: "POST", body: JSON.stringify({ read }) }
    ),
  externalStar: (id: string, remoteId: string, starred: boolean) =>
    saveStar(
      `/api/mail/external-accounts/${id}/messages/${encodeURIComponent(remoteId)}/star`,
      starred
    ),
  folders: (mailboxId?: string) =>
    request<ListResponse<MailFolder>>(
      `/api/mail/folders${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  createFolder: (payload: { mailboxId?: string; name: string }) => {
    const query = payload.mailboxId ? `?mailboxId=${encodeURIComponent(payload.mailboxId)}` : ""
    return request<MailFolder>(`/api/mail/folders${query}`, {
      method: "POST",
      body: JSON.stringify({ name: payload.name }),
    })
  },
  renameFolder: (id: string, name: string, mailboxId?: string) => {
    const query = mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""
    return request<MailFolder>(`/api/mail/folders/${id}${query}`, {
      method: "POST",
      body: JSON.stringify({ name }),
    })
  },
  reorderFolders: (payload: {
    mailboxId?: string
    folderIds: string[]
    folders?: { id: string; sortOrder: number }[]
  }) => {
    const query = payload.mailboxId ? `?mailboxId=${encodeURIComponent(payload.mailboxId)}` : ""
    return request<{ ok: boolean }>(`/api/mail/folders/reorder${query}`, {
      method: "POST",
      body: JSON.stringify(
        payload.folders ? { folders: payload.folders } : { folderIds: payload.folderIds }
      ),
    })
  },
  deleteFolder: (id: string, mailboxId?: string) =>
    request<{ ok: boolean; moved: number; rules?: string[] }>(
      `/api/mail/folders/${id}${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`,
      { method: "DELETE" }
    ),
  labels: (mailboxId?: string) =>
    request<ListResponse<MailLabel>>(
      `/api/mail/labels${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  createLabel: (payload: { mailboxId?: string; name: string; color?: string }) => {
    const query = payload.mailboxId ? `?mailboxId=${encodeURIComponent(payload.mailboxId)}` : ""
    return request<MailLabel>(`/api/mail/labels${query}`, {
      method: "POST",
      body: JSON.stringify({ name: payload.name, color: payload.color || "" }),
    })
  },
  reorderLabels: (payload: { mailboxId?: string; labelIds: string[] }) => {
    const query = payload.mailboxId ? `?mailboxId=${encodeURIComponent(payload.mailboxId)}` : ""
    return request<{ ok: boolean }>(`/api/mail/labels/reorder${query}`, {
      method: "POST",
      body: JSON.stringify({ labelIds: payload.labelIds }),
    })
  },
  deleteLabel: (id: string, mailboxId?: string) =>
    request<{ labels: MailLabel[] }>(
      `/api/mail/labels/${id}${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`,
      { method: "DELETE" }
    ),
  updateLabel: (id: string, payload: { mailboxId?: string; name: string }) => {
    const query = payload.mailboxId ? `?mailboxId=${encodeURIComponent(payload.mailboxId)}` : ""
    return request<MailLabel>(`/api/mail/labels/${id}${query}`, {
      method: "POST",
      body: JSON.stringify({ name: payload.name }),
    })
  },
  messages: async (
    folder: string,
    q = "",
    cursor = "",
    mailboxId?: string,
    limit = 30,
    filter = "all",
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams({ folder, q, cursor })
    params.set("limit", String(limit))
    if (mailboxId) params.set("mailboxId", mailboxId)
    if (filter && filter !== "all") params.set("filter", filter)
    const list = await request<ListResponse<MailMessage>>(
      `/api/mail/messages?${params.toString()}`,
      {
        signal,
      }
    )
    if (
      !Array.isArray(list?.items) ||
      (list.nextCursor !== undefined && typeof list.nextCursor !== "string")
    )
      throw new ApiError(0, "响应内容格式错误")
    for (const item of list.items) readLocalMessage(item, undefined, mailboxId)
    return list
  },
  allMessages: (
    folder: string,
    q = "",
    cursor = "",
    limit = 30,
    filter = "all",
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams({ folder, q, cursor })
    params.set("limit", String(limit))
    if (filter && filter !== "all") params.set("filter", filter)
    return request<ListResponse<MailMessage>>(`/api/mail/messages-all?${params.toString()}`, {
      signal,
    })
  },
  allLabelMessages: (
    label: string,
    q = "",
    cursor = "",
    limit = 30,
    filter = "all",
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams({ label, q, cursor })
    params.set("limit", String(limit))
    if (filter && filter !== "all") params.set("filter", filter)
    return request<ListResponse<MailMessage>>(`/api/mail/messages-all?${params.toString()}`, {
      signal,
    })
  },
  allLabels: () => request<ListResponse<MailLabel>>("/api/mail/labels-all"),
  allFolders: () => request<ListResponse<MailFolder>>("/api/mail/folders-all"),
  allStarredMessages: (q = "", cursor = "", limit = 30, filter = "all", signal?: AbortSignal) => {
    const params = new URLSearchParams({ q, cursor })
    params.set("limit", String(limit))
    if (filter && filter !== "all") params.set("filter", filter)
    return request<ListResponse<MailMessage>>(`/api/mail/starred-all?${params.toString()}`, {
      signal,
    })
  },
  threads: (mailboxId?: string) =>
    request<ListResponse<MailMessage>>(
      `/api/mail/threads${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  messageThread: (id: string) =>
    request<ListResponse<MailMessage>>(`/api/mail/messages/${id}/thread`),
  labelMessages: (
    labelId: string,
    q = "",
    cursor = "",
    mailboxId?: string,
    limit = 30,
    filter = "all",
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams({ labelId, q, cursor })
    params.set("limit", String(limit))
    if (mailboxId) params.set("mailboxId", mailboxId)
    if (filter && filter !== "all") params.set("filter", filter)
    return request<ListResponse<MailMessage>>(`/api/mail/messages?${params.toString()}`, {
      signal,
    })
  },
  starredMessages: (
    q = "",
    cursor = "",
    mailboxId?: string,
    limit = 30,
    filter = "all",
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams({ q, cursor })
    params.set("limit", String(limit))
    if (mailboxId) params.set("mailboxId", mailboxId)
    if (filter && filter !== "all") params.set("filter", filter)
    return request<ListResponse<MailMessage>>(`/api/mail/starred?${params.toString()}`, {
      signal,
    })
  },
  message: async (id: string, options: { markRead?: boolean; signal?: AbortSignal } = {}) => {
    const item = await request<MailMessage>(
      `/api/mail/messages/${id}${options.markRead === false ? "?markRead=0" : ""}`,
      { signal: options.signal }
    )
    return readLocalMessage(item, id)
  },
  translateMessage: (id: string, targetLanguage: string) =>
    request<MailTranslation>(`/api/mail/messages/${id}/translate`, {
      method: "POST",
      body: JSON.stringify({ targetLanguage }),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  translateExternalMessage: (id: string, remoteId: string, targetLanguage: string) =>
    request<MailTranslation>(
      `/api/mail/external-accounts/${id}/messages/${encodeURIComponent(remoteId)}/translate`,
      {
        method: "POST",
        body: JSON.stringify({ targetLanguage }),
        timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
      }
    ),
  send: async (payload: SendPayload) => {
    const item = await request<MailMessage>("/api/mail/send", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    })
    return requireSavedItem(item)
  },
  scheduledSends: (mailboxId?: string) =>
    request<ListResponse<ScheduledSend>>(
      `/api/mail/scheduled-sends${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  scheduleSend: async (payload: ScheduleSendPayload) => {
    const item = await request<ScheduledSend>("/api/mail/schedule-send", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    })
    if (typeof item?.sendAt !== "string" || !Number.isFinite(Date.parse(item.sendAt)))
      throw new ApiError(0, "响应内容格式错误")
    return requireSavedItem(item)
  },
  cancelScheduledSend: (id: string) =>
    request<{ ok: boolean }>(`/api/mail/schedule-send/${id}`, { method: "DELETE" }),
  sendQueue: (
    params: {
      mailboxId?: string
      status?: SendQueueStatus | "all"
      cursor?: string
      messageId?: string
      recipient?: string
      from?: string
      to?: string
      q?: string
      limit?: number
    } = {},
    options: { signal?: AbortSignal } = {}
  ) => {
    const query = new URLSearchParams()
    if (params.mailboxId) query.set("mailboxId", params.mailboxId)
    if (params.status && params.status !== "all") query.set("status", params.status)
    if (params.cursor) query.set("cursor", params.cursor)
    if (params.messageId) query.set("messageId", params.messageId)
    if (params.recipient) query.set("recipient", params.recipient)
    if (params.from) query.set("from", params.from)
    if (params.to) query.set("to", params.to)
    if (params.q) query.set("q", params.q)
    if (params.limit) query.set("limit", String(params.limit))
    const suffix = query.toString()
    return request<ListResponse<SendQueueItem> & { activeCount?: number; total?: number }>(
      `/api/mail/send-queue${suffix ? `?${suffix}` : ""}`,
      { signal: options.signal }
    )
  },
  sendQueueAudit: (id: string) =>
    request<ListResponse<SendQueueAuditEvent>>(`/api/mail/send-queue/${id}/audit`),
  retrySendQueue: (id: string) =>
    request<SendQueueItem>(`/api/mail/send-queue/${id}/retry`, {
      method: "POST",
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  cancelSendQueue: (id: string) =>
    request<SendQueueItem>(`/api/mail/send-queue/${id}`, { method: "DELETE" }),
  clearSendQueue: () =>
    request<{ ok: boolean; canceled: number; cleared: number; sending: number }>(
      "/api/mail/send-queue/clear",
      { method: "POST" }
    ),
  saveDraft: async (payload: DraftPayload, id?: string) => {
    const item = await request<MailMessage>(id ? `/api/mail/drafts/${id}` : "/api/mail/drafts", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    })
    return requireSavedItem(item, id)
  },
  deleteDraft: (id: string) =>
    request<{ ok: boolean }>(`/api/mail/drafts/${id}`, { method: "DELETE" }),
  markRead: (id: string, read: boolean) =>
    request<{ ok: boolean }>(`/api/mail/messages/${id}/mark-read`, {
      method: "POST",
      body: JSON.stringify({ read }),
    }),
  bulkMessageAction: (ids: string[], action: BulkMessageAction, externalAccountId?: string) =>
    request<{ ok: boolean; updated: number; missing: string[]; failed: string[]; error?: string }>(
      "/api/mail/messages/bulk",
      {
        method: "POST",
        timeoutMs: BULK_ACTION_TIMEOUT_MS,
        body: JSON.stringify(
          externalAccountId ? { ids, action, externalAccountId } : { ids, action }
        ),
      }
    ),
  // 整个文件夹标为已读。服务端每次最多处理 500 封，返回 remaining，
  // 前端按 remaining 继续调用，避免一次请求里逐封重命名几千个 maildir 文件。
  readAllFolder: (mailboxId: string, folder: string) =>
    request<{ updated: number; remaining: number }>("/api/mail/read-all", {
      method: "POST",
      body: JSON.stringify({ mailboxId, folder }),
    }),
  clearFolder: (payload: {
    folderId?: string
    mailboxId: string
    externalAccountId?: string
    remoteFolder?: string
  }) =>
    request<{ ok: boolean; cleared: number; remaining: number }>("/api/mail/clear-folder", {
      method: "POST",
      timeoutMs: BULK_ACTION_TIMEOUT_MS,
      body: JSON.stringify(payload),
    }),
  star: (id: string, starred: boolean) => saveStar(`/api/mail/messages/${id}/star`, starred),
  addLabel: (id: string, payload: { name: string; color?: string }) =>
    request<{ labels: MailLabel[] }>(`/api/mail/messages/${id}/labels`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  removeLabel: (id: string, labelID: string, labelName?: string) =>
    request<{ labels: MailLabel[] }>(
      `/api/mail/messages/${id}/labels/${encodeURIComponent(labelName ? `all:${labelName}` : labelID)}`,
      {
        method: "DELETE",
      }
    ),
  move: (id: string, folder: string, externalAccountId?: string) =>
    request<{ ok: boolean }>(`/api/mail/messages/${id}/move`, {
      method: "POST",
      body: JSON.stringify(externalAccountId ? { folder, externalAccountId } : { folder }),
    }),
  delete: (id: string) =>
    request<{ ok: boolean }>(`/api/mail/messages/${id}`, { method: "DELETE" }),
}
