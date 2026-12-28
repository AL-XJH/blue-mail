import { apiTokenScopesEqual } from "./api-token-snapshot"
import type { SenderRuleInput } from "./sender-rule-change"
import { ApiError, TimeoutError, errorMessage } from "./ui-errors"
import { authSessionGeneration, expireAuthSession, handleUnauthorized } from "./auth-session"
import type {
  User,
  UserPreferences,
  AdminUser,
  AdminOverview,
  Domain,
  Mailbox,
  MailboxShare,
  MailboxSharePayload,
  MailboxShareUpdatePayload,
  MailboxShareAuditEvent,
  UserNotification,
  ShareUser,
  Alias,
  MailFolder,
  MailLabel,
  MailMessage,
  BulkMessageAction,
  MailTranslation,
  DNSRecord,
  DNSCheckResult,
  ListResponse,
  SendPayload,
  DraftPayload,
  ScheduleSendPayload,
  ScheduledSend,
  SendQueueItem,
  SendQueueAuditEvent,
  SendQueueStatus,
  AdminDeliveryQueueItem,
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
  MailTemplate,
  MaildirSyncHealth,
  SmtpTestOverrides,
  TranslateTestOverrides,
  SystemSettings,
  SystemSettingsPayload,
  SenderLogoPack,
  PublicSettings,
  LoginPayload,
  LoginResponse,
  RegisterPayload,
  LinuxDoIdentity,
  LinuxDoPendingRegistration,
  LinuxDoRegistrationPayload,
  RegistrationInvite,
  PermissionGroup,
  PermissionInfo,
  PermissionKey,
  PermissionLimits,
  APIToken,
  BackupDestinationList,
  BackupDestinationPayload,
  BackupScheduleList,
  BackupSchedulePayload,
  BackupArtifact,
  BackupUploadJob,
  BackupDiscoveryPage,
  BackupMaintenancePlans,
  BackupMaintenanceStatus,
  BackupDriveClientConfiguration,
  BackupDriveClientPayload,
  BackupEncryptionConfiguration,
  DomainCertificatePayload,
  DomainCertificateStatus,
} from "./api-types"

export * from "./api-types"

export const REQUEST_TIMEOUT_MS = 15_000
const MINI_APP_SESSION_PATH = "/api/telegram/miniapp/session"
const PUBLIC_SETTINGS_PATH = "/api/public/settings"
const MAIL_DELIVERY_TIMEOUT_MS = 60_000
const BULK_ACTION_TIMEOUT_MS = 120_000

async function request<T>(
  path: string,
  init: RequestInit & { timeoutMs?: number } = {}
): Promise<T> {
  const { timeoutMs, ...requestInit } = init
  const generation = authSessionGeneration()
  function checkSession() {
    // 站点配置不含账号数据，登录页的 /me 401 不应丢掉它的在途响应。
    if (
      generation !== authSessionGeneration() &&
      !path.startsWith("/api/auth/") &&
      path !== PUBLIC_SETTINGS_PATH
    ) {
      throw new ApiError(401, "unauthorized")
    }
  }
  const controller = new AbortController()
  const timeout = window.setTimeout(
    () => controller.abort(new TimeoutError()),
    timeoutMs || REQUEST_TIMEOUT_MS
  )
  const externalSignal = requestInit.signal
  const abortFromExternalSignal = () => controller.abort()
  if (externalSignal) {
    if (externalSignal.aborted) controller.abort()
    else externalSignal.addEventListener("abort", abortFromExternalSignal, { once: true })
  }
  try {
    controller.signal.throwIfAborted()
    const res = await fetch(path, {
      credentials: "include",
      ...requestInit,
      headers: {
        ...(requestInit.body instanceof FormData ? {} : { "Content-Type": "application/json" }),
        ...(requestInit.headers || {}),
      },
      signal: controller.signal,
    })
    controller.signal.throwIfAborted()
    if (!res.ok) {
      // 会话没了：把本地缓存快照也清掉，别让下次打开先画出上一个会话的邮件。
      if (
        res.status === 401 &&
        // 兑换失败只说明 initData 无效，与已有 Cookie 无关。
        path !== MINI_APP_SESSION_PATH &&
        !path.startsWith("/api/auth/") &&
        res.headers.get("X-BlueMail-Session") !== "valid"
      ) {
        expireAuthSession(generation, handleUnauthorized)
      }
      let message = `${res.status} ${res.statusText}`
      try {
        const body = await res.json()
        message = body.error || message
      } catch {
        // Keep the HTTP status when the error response is not JSON.
      }
      controller.signal.throwIfAborted()
      // 404/409 会触发本地删除或冲突回查，旧账号的失败也不能操作新账号缓存。
      // 401 可能已经在上面使当前会话失效，保留原错误。
      if (res.status !== 401) checkSession()
      // 登录限流返回整秒。代理返回的无效值或过大数值不能锁死表单。
      const retryAfter = res.status === 429 ? res.headers.get("Retry-After") : null
      const seconds = retryAfter && /^\d+$/.test(retryAfter) ? Number(retryAfter) : 0
      throw new ApiError(res.status, message, seconds > 0 && seconds <= 86400 ? seconds : undefined)
    }
    // 204 No Content / 空 body 是合法响应（大量 DELETE 接口），不能当 JSON 解析失败。
    const text = await res.text()
    controller.signal.throwIfAborted()
    let data: T
    if (text.trim() === "") {
      data = undefined as T
    } else {
      try {
        data = JSON.parse(text) as T
      } catch {
        // 2xx 却不是 JSON（如反代 SPA fallback 命中 /api/*）：不能沿用成功状态码，
        // 用 0 表示「响应格式错误」，重试逻辑据此不重试。
        throw new ApiError(0, "响应内容格式错误")
      }
    }
    checkSession()
    return data
  } catch (error) {
    // 读取响应体期间也可能被取消。第一次中止的原因决定是主动取消还是超时。
    controller.signal.throwIfAborted()
    throw error instanceof ApiError
      ? error
      : new Error(error instanceof TypeError ? "网络请求失败" : errorMessage(error), {
          cause: error,
        })
  } finally {
    window.clearTimeout(timeout)
    externalSignal?.removeEventListener("abort", abortFromExternalSignal)
  }
}

// 写信页会在成功后清草稿，分别发送还会跳过已完成的收件人。只有拿到记录才算确认。
function requireSavedItem<T extends { id: string }>(item: T, expectedId?: string): T {
  if (typeof item?.id !== "string" || !item.id.trim() || (expectedId && item.id !== expectedId))
    throw new ApiError(0, "响应内容格式错误")
  return item
}

// 数据库会重新排序共享范围，回执中的 ID 必须逐项匹配且不能重复。
function sameShareIds(actual: string[], expected: string[]) {
  if (!Array.isArray(actual) || actual.length !== expected.length) return false
  const remaining = new Set(expected)
  return actual.every((id) => remaining.delete(id))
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
    !sameShareIds(item.folderIds, custom ? payload.folderIds : []) ||
    !sameShareIds(item.labelIds, custom ? payload.labelIds : []) ||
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

// 与 Go 的 strings.TrimSpace 对齐。
const trimServerText = (value: string) => value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")

async function writeSignature(
  payload: Partial<SignaturePayload>,
  id?: string,
  makeDefault = false
) {
  if (id !== undefined && !id.trim()) throw new ApiError(0, "签名 ID 无效")
  const path =
    "/api/me/signatures" +
    (id ? "/" + encodeURIComponent(id) : "") +
    (makeDefault ? "/default" : "")
  const item = requireSavedItem(
    await request<MailSignature>(path, {
      method: "POST",
      body: makeDefault ? undefined : JSON.stringify(payload),
    }),
    id
  )
  // 只核对提交过的字段，局部更新不能要求未编辑的内容仍与旧快照一致。
  for (const field of ["mailboxId", "name", "content"] as const) {
    const value = payload[field]
    if (
      typeof item[field] !== "string" ||
      (field !== "mailboxId" && !item[field].trim()) ||
      (value !== undefined && item[field] !== trimServerText(value))
    )
      throw new ApiError(0, "响应内容格式错误")
  }
  if (
    typeof item.isDefault !== "boolean" ||
    (payload.isDefault !== undefined && item.isDefault !== payload.isDefault)
  )
    throw new ApiError(0, "响应内容格式错误")
  return item
}

type SenderList = "blocked-senders" | "allowed-senders"

async function saveSender<T extends BlockedSender | AllowedSender>(
  list: SenderList,
  payload: SenderRuleInput
) {
  const mailboxId = trimServerText(payload.mailboxId)
  const email = trimServerText(payload.email).toLowerCase()
  const reason = trimServerText(payload.reason)
  const item = requireSavedItem(
    await request<T>(`/api/me/${list}`, {
      method: "POST",
      body: JSON.stringify(payload),
    })
  )
  if (
    item.mailboxId !== (mailboxId === "all" ? "" : mailboxId) ||
    item.email !== email ||
    item.reason !== reason ||
    (item.removedOpposite !== undefined && typeof item.removedOpposite !== "boolean")
  )
    throw new ApiError(0, "响应内容格式错误")
  return item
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

function validateInvite(item: RegistrationInvite) {
  requireSavedItem(item)
  if (
    typeof item.code !== "string" ||
    !/^[A-Z0-9_-]{4,64}$/.test(item.code) ||
    !Number.isSafeInteger(item.maxUses) ||
    item.maxUses < 1 ||
    !Number.isSafeInteger(item.usedCount) ||
    item.usedCount < 0 ||
    item.remainingUses !== item.maxUses - item.usedCount ||
    !Array.isArray(item.permissionGroupIds) ||
    !Array.isArray(item.permissionGroups) ||
    item.permissionGroups.length !== item.permissionGroupIds.length ||
    new Set(item.permissionGroupIds).size !== item.permissionGroupIds.length ||
    item.permissionGroups.some(
      (group, index) =>
        typeof group?.id !== "string" ||
        !group.id ||
        group.id !== item.permissionGroupIds[index] ||
        typeof group.name !== "string"
    )
  )
    throw new ApiError(0, "响应内容格式错误")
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
  publicSettings: () => request<PublicSettings>(PUBLIC_SETTINGS_PATH),
  miniAppSession: (initData: string) =>
    request<{ ok: boolean; user: User }>(MINI_APP_SESSION_PATH, {
      method: "POST",
      body: JSON.stringify({ initData }),
    }),
  register: (payload: RegisterPayload) =>
    request<{ user: User }>("/api/auth/register", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  login: (payload: LoginPayload) =>
    request<LoginResponse>("/api/auth/login", { method: "POST", body: JSON.stringify(payload) }),
  linuxDoPendingRegistration: () =>
    request<LinuxDoPendingRegistration>("/api/auth/linuxdo/pending-registration"),
  linuxDoRegister: (payload: LinuxDoRegistrationPayload) =>
    request<{ user: User }>("/api/auth/linuxdo/register", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  linuxDoTwoFactor: (code: string) =>
    request<{ user: User }>("/api/auth/linuxdo/2fa", {
      method: "POST",
      body: JSON.stringify({ code }),
    }),
  logout: async () => {
    const result = await request<{ ok: boolean }>("/api/auth/logout", { method: "POST" })
    // 清除本地身份前必须确认服务端已处理退出，空响应不能证明 Cookie 已失效。
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  me: (signal?: AbortSignal) =>
    request<{ user: User; preferences?: UserPreferences }>("/api/me", { signal }),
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
  updateProfile: (payload: { displayName: string }) =>
    request<{ user: User; preferences?: UserPreferences }>("/api/me/profile", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updatePreferences: (payload: { showRemoteImages: boolean }) =>
    request<{ preferences: UserPreferences }>("/api/me/preferences", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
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
  contacts: () => request<ListResponse<Contact>>("/api/me/contacts"),
  createContact: async (payload: { name: string; email: string; note: string }) => {
    const item = requireSavedItem(
      await request<Contact>("/api/me/contacts", { method: "POST", body: JSON.stringify(payload) })
    )
    if (
      typeof item.name !== "string" ||
      typeof item.email !== "string" ||
      !item.email ||
      typeof item.note !== "string"
    )
      throw new ApiError(0, "响应内容格式错误")
    return item
  },
  deleteContact: (id: string) =>
    request<{ ok: boolean }>(`/api/me/contacts/${id}`, { method: "DELETE" }),
  signatures: () => request<ListResponse<MailSignature>>("/api/me/signatures"),
  createSignature: (payload: SignaturePayload) => writeSignature(payload),
  updateSignature: (id: string, payload: Partial<SignaturePayload>) => writeSignature(payload, id),
  setDefaultSignature: (id: string) => writeSignature({ isDefault: true }, id, true),
  deleteSignature: async (id: string) => {
    const result = await request<{ ok: boolean }>(`/api/me/signatures/${encodeURIComponent(id)}`, {
      method: "DELETE",
    })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  defaultSignature: (mailboxId?: string) =>
    request<{ signature: MailSignature | null }>(
      `/api/me/signatures/default${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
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
    const mailboxId = payload.mailboxId.trim()
    const validCount = (value?: number) =>
      value === undefined || (Number.isSafeInteger(value) && value >= 0)
    // 服务端会规范化条件、标签名和转发地址。核对适用范围、执行开关和动作顺序。
    if (
      item.mailboxId !== (mailboxId === "all" ? "" : mailboxId) ||
      item.name !== (payload.name.trim() || "收件规则") ||
      item.matchMode !== payload.matchMode ||
      item.enabled !== payload.enabled ||
      item.applyToExisting !== payload.applyToExisting ||
      item.stopProcessing !== payload.stopProcessing ||
      !Array.isArray(item.conditions) ||
      item.conditions.length !== payload.conditions.length ||
      !Array.isArray(item.actions) ||
      item.actions.length !== payload.actions.length ||
      item.actions.some((action, index) => action?.type !== payload.actions[index].type) ||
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
  forwardAddresses: () => request<ListResponse<ForwardAddress>>("/api/me/forward-addresses"),
  requestForwardAddressVerification: (email: string) =>
    request<ForwardAddress>("/api/me/forward-addresses/request", {
      method: "POST",
      body: JSON.stringify({ email }),
    }),
  verifyForwardAddress: (id: string, code: string) =>
    request<ForwardAddress>(`/api/me/forward-addresses/${id}/verify`, {
      method: "POST",
      body: JSON.stringify({ code }),
    }),
  deleteForwardAddress: (id: string) =>
    request<{ ok: boolean }>(`/api/me/forward-addresses/${id}`, { method: "DELETE" }),
  blockedSenders: () => request<ListResponse<BlockedSender>>("/api/me/blocked-senders"),
  createBlockedSender: (payload: SenderRuleInput) =>
    saveSender<BlockedSender>("blocked-senders", payload),
  deleteBlockedSender: (id: string) => deleteSender("blocked-senders", id),
  allowedSenders: () => request<ListResponse<AllowedSender>>("/api/me/allowed-senders"),
  createAllowedSender: (payload: SenderRuleInput) =>
    saveSender<AllowedSender>("allowed-senders", payload),
  deleteAllowedSender: (id: string) => deleteSender("allowed-senders", id),
  mailStats: (mailboxId?: string) =>
    request<MailStats>(
      `/api/me/stats${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  // 列表页只要星标/未读这些计数：不拉按文件夹聚合，省掉一半以上的统计查询时间。
  mailStatsSummary: (mailboxId?: string) =>
    request<MailStatsSummary>(
      `/api/me/stats/summary${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  cleanupMail: (payload: {
    mailboxId: string
    target: "empty-trash" | "empty-spam" | "archive-read-inbox"
  }) =>
    request<{ ok: boolean; affected: number }>("/api/me/cleanup", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  mailboxApplyOptions: () => request<MailboxApplyOptions>("/api/me/mailbox-apply-options"),
  applyMailbox: (payload: { domainId: string; localPart: string; displayName: string }) =>
    request<Mailbox>("/api/me/mailboxes/apply", { method: "POST", body: JSON.stringify(payload) }),
  shareUsers: (q: string, signal?: AbortSignal) =>
    request<ListResponse<ShareUser>>(`/api/me/share-users?q=${encodeURIComponent(q)}`, { signal }),
  mailboxShares: (mailboxId?: string) =>
    request<ListResponse<MailboxShare>>(
      `/api/me/mailbox-shares${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  receivedMailboxShares: () =>
    request<ListResponse<MailboxShare>>("/api/me/mailbox-shares/received"),
  createMailboxShare: (payload: MailboxSharePayload) => saveMailboxShare(payload),
  updateMailboxShare: (share: MailboxShare, payload: MailboxShareUpdatePayload) =>
    saveMailboxShare(payload, share),
  deleteMailboxShare: (id: string) => endMailboxShare(id, false),
  leaveMailboxShare: (id: string) => endMailboxShare(id, true),
  mailboxShareAudit: (id: string) =>
    request<ListResponse<MailboxShareAuditEvent>>(`/api/me/mailbox-shares/${id}/audit`),
  notifications: () => request<ListResponse<UserNotification>>("/api/me/notifications"),
  readNotification: (id: string) =>
    request<{ ok: boolean }>(`/api/me/notifications/${id}/read`, { method: "POST" }),
  externalImapAccounts: (mailboxId?: string) =>
    request<ListResponse<ExternalImapAccount>>(
      `/api/me/external-imap-accounts${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  createExternalImapAccount: (payload: ExternalImapAccountPayload) =>
    request<ExternalImapAccount>("/api/me/external-imap-accounts", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateExternalImapAccount: (id: string, payload: ExternalImapAccountPayload) =>
    request<ExternalImapAccount>(`/api/me/external-imap-accounts/${id}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteExternalImapAccount: (id: string) =>
    request<{ ok: boolean }>(`/api/me/external-imap-accounts/${id}`, { method: "DELETE" }),
  startExternalImapOAuth: (
    provider: ExternalImapOAuthProvider,
    payload: ExternalImapOAuthStartPayload
  ) =>
    request<{ url: string }>(`/api/me/external-imap-oauth/${provider}/start`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  testExternalImapAccount: (id: string) =>
    request<{ ok: boolean; folders: number }>(`/api/me/external-imap-accounts/${id}/test`, {
      method: "POST",
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  syncExternalImapAccount: (id: string) =>
    request<ExternalImapSyncRun>(`/api/me/external-imap-accounts/${id}/sync`, {
      method: "POST",
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  adminOverview: () => request<AdminOverview>("/api/admin/overview"),
  users: () => request<ListResponse<AdminUser>>("/api/admin/users"),
  permissionGroups: () =>
    request<ListResponse<PermissionGroup> & { catalog: PermissionInfo[] }>(
      "/api/admin/permission-groups"
    ),
  createPermissionGroup: (payload: {
    name: string
    description: string
    permissions: PermissionKey[]
    limits: PermissionLimits
  }) =>
    request<PermissionGroup>("/api/admin/permission-groups", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updatePermissionGroup: (
    id: string,
    payload: {
      name: string
      description: string
      permissions: PermissionKey[]
      limits: PermissionLimits
    }
  ) =>
    request<PermissionGroup>(`/api/admin/permission-groups/${id}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  defaultPermissionLimits: () => request<PermissionLimits>("/api/admin/permission-limits/defaults"),
  deletePermissionGroup: (id: string) =>
    request<{ ok: boolean }>(`/api/admin/permission-groups/${id}`, { method: "DELETE" }),
  createUser: (payload: {
    email: string
    displayName: string
    role: "admin" | "user"
    password: string
    currentPassword: string
    disabled: boolean
    permissionGroupIds?: string[]
  }) => request<AdminUser>("/api/admin/users", { method: "POST", body: JSON.stringify(payload) }),
  updateUser: (
    id: string,
    payload: {
      // 服务端保留省略的字段，显式 false 和空数组分别表示启用和移除权限组。
      displayName?: string
      role?: "admin" | "user"
      disabled?: boolean
      permissionGroupIds?: string[]
      currentPassword?: string
    }
  ) =>
    request<AdminUser>(`/api/admin/users/${id}`, { method: "POST", body: JSON.stringify(payload) }),
  resetUserPassword: (id: string, password: string, currentPassword: string) =>
    request<{ ok: boolean }>(`/api/admin/users/${id}/password`, {
      method: "POST",
      body: JSON.stringify({ password, currentPassword }),
    }),
  resetUserTwoFactor: (id: string, currentPassword: string) =>
    request<{ ok: boolean }>(`/api/admin/users/${id}/two-factor/reset`, {
      method: "POST",
      body: JSON.stringify({ currentPassword }),
    }),
  // 删除用户/邮箱是不可逆操作，后端要求当前密码二次认证（空体 => 401）。
  deleteUser: (id: string, password?: string) =>
    request<{ ok: boolean }>(`/api/admin/users/${id}`, {
      method: "DELETE",
      body: JSON.stringify({ currentPassword: password || "" }),
    }),
  domainCollection: (id: string) =>
    request<{ enabled: boolean; targetMailboxId: string }>(`/api/admin/domains/${id}/collection`),
  domainCollectionTargets: () =>
    request<{ items: { id: string; address: string }[] }>("/api/admin/domain-collection-targets"),
  setDomainCollection: (id: string, payload: { enabled: boolean; targetMailboxId: string }) =>
    request<{ enabled: boolean; targetMailboxId: string }>(`/api/admin/domains/${id}/collection`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  localDeliveryJobs: () =>
    request<{
      items: {
        id: string
        targetMailboxId: string
        status: string
        attempts: number
        lastError: string
      }[]
    }>("/api/admin/local-delivery-jobs"),
  domains: () => request<ListResponse<Domain>>("/api/admin/domains"),
  createDomain: (name: string) =>
    request<Domain>("/api/admin/domains", { method: "POST", body: JSON.stringify({ name }) }),
  updateDomain: (id: string, payload: { status: string }) =>
    request<Domain>(`/api/admin/domains/${id}`, { method: "POST", body: JSON.stringify(payload) }),
  deleteDomain: (id: string) =>
    request<{ ok: boolean }>(`/api/admin/domains/${id}`, { method: "DELETE" }),
  mailboxes: () => request<ListResponse<Mailbox>>("/api/admin/mailboxes"),
  createMailbox: (payload: {
    domainId: string
    localPart: string
    displayName: string
    quotaMb: number
    userId: string
  }) => request<Mailbox>("/api/admin/mailboxes", { method: "POST", body: JSON.stringify(payload) }),
  updateMailbox: (
    id: string,
    payload: Partial<Pick<Mailbox, "userId" | "displayName" | "quotaMb" | "status">>
  ) =>
    request<Mailbox>(`/api/admin/mailboxes/${id}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  // 改归属前先问清楚会丢什么：外部导入的本地邮件、待发邮件、共享、外部账号配置。
  mailboxTransferImpact: (id: string) =>
    request<{
      importedMessages: number
      externalAccounts: number
      scheduledSends: number
      activeShares: number
    }>(`/api/admin/mailboxes/${id}/transfer-impact`),
  deleteMailbox: (id: string, password?: string) =>
    request<{ ok: boolean }>(`/api/admin/mailboxes/${id}`, {
      method: "DELETE",
      body: JSON.stringify({ currentPassword: password || "" }),
    }),
  aliases: () => request<ListResponse<Alias>>("/api/admin/aliases"),
  createAlias: (payload: {
    domainId: string
    source: string
    destination: string
    enabled: boolean
  }) => request<Alias>("/api/admin/aliases", { method: "POST", body: JSON.stringify(payload) }),
  updateAlias: (id: string, payload: { source?: string; destination?: string; enabled: boolean }) =>
    request<Alias>(`/api/admin/aliases/${id}`, { method: "POST", body: JSON.stringify(payload) }),
  deleteAlias: (id: string) =>
    request<{ ok: boolean }>(`/api/admin/aliases/${id}`, { method: "DELETE" }),
  adminMessages: (
    params: { mailboxId?: string; folder?: string; q?: string; cursor?: string } = {},
    signal?: AbortSignal
  ) => {
    const query = new URLSearchParams()
    if (params.mailboxId) query.set("mailboxId", params.mailboxId)
    if (params.folder) query.set("folder", params.folder)
    if (params.q) query.set("q", params.q)
    if (params.cursor) query.set("cursor", params.cursor)
    const suffix = query.toString()
    return request<ListResponse<MailMessage>>(`/api/admin/messages${suffix ? `?${suffix}` : ""}`, {
      signal,
    })
  },
  adminMessage: (id: string, signal?: AbortSignal) =>
    request<MailMessage>(`/api/admin/messages/${id}`, { signal }),
  adminSendAudit: (
    params: {
      mailboxId?: string
      messageId?: string
      event?: string
      from?: string
      to?: string
      cursor?: string
    } = {},
    signal?: AbortSignal
  ) => {
    const query = new URLSearchParams()
    if (params.mailboxId) query.set("mailboxId", params.mailboxId)
    if (params.messageId) query.set("messageId", params.messageId)
    if (params.event) query.set("event", params.event)
    if (params.from) query.set("from", params.from)
    if (params.to) query.set("to", params.to)
    if (params.cursor) query.set("cursor", params.cursor)
    const suffix = query.toString()
    return request<ListResponse<SendQueueAuditEvent>>(
      `/api/admin/send-audit${suffix ? `?${suffix}` : ""}`,
      { signal }
    )
  },
  adminDeliveryQueue: (
    params: {
      queueType?: string
      status?: string
      queueId?: string
      retryState?: AdminDeliveryQueueItem["retryState"]
      deliveryState?: AdminDeliveryQueueItem["deliveryState"]
      hasSmtpRejections?: boolean
      page?: number
      limit?: number
    } = {},
    signal?: AbortSignal
  ) => {
    const query = new URLSearchParams()
    if (params.queueType && params.queueType !== "all") query.set("queueType", params.queueType)
    if (params.status && params.status !== "all") query.set("status", params.status)
    if (params.queueId?.trim()) query.set("queueId", params.queueId.trim())
    if (params.retryState) query.set("retryState", params.retryState)
    if (params.deliveryState) query.set("deliveryState", params.deliveryState)
    if (params.hasSmtpRejections !== undefined)
      query.set("hasSmtpRejections", String(params.hasSmtpRejections))
    if (params.page) query.set("page", String(params.page))
    if (params.limit) query.set("limit", String(params.limit))
    const suffix = query.toString()
    return request<
      ListResponse<AdminDeliveryQueueItem> & {
        page: number
        limit: number
        truncated?: boolean
        hasMore?: boolean
      }
    >(`/api/admin/delivery-queue${suffix ? `?${suffix}` : ""}`, { signal })
  },
  retryAdminDeliveryQueue: (queueType: AdminDeliveryQueueItem["queueType"], id: string) =>
    request<{ ok: boolean }>(
      `/api/admin/delivery-queue/${queueType}/${encodeURIComponent(id)}/retry`,
      { method: "POST" }
    ),
  cancelAdminDeliveryQueue: (queueType: AdminDeliveryQueueItem["queueType"], id: string) =>
    request<{ ok: boolean }>(`/api/admin/delivery-queue/${queueType}/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }),
  systemSettings: () => request<SystemSettings>("/api/admin/settings"),
  backupDestinations: () => request<BackupDestinationList>("/api/admin/backups/destinations"),
  updateBackupRetention: (
    id: string,
    payload: { revision: string; keepLast: number; confirm: boolean }
  ) =>
    request<{ ok: boolean }>(
      `/api/admin/backups/destinations/${encodeURIComponent(id)}/retention`,
      {
        method: "POST",
        body: JSON.stringify(payload),
      }
    ),
  authorizeBackupDrive: (id: string, revision: string) =>
    request<{ authorizationUrl: string }>(
      `/api/admin/backups/destinations/${encodeURIComponent(id)}/drive/authorize`,
      { method: "POST", body: JSON.stringify({ revision }) }
    ),
  backupDriveClientConfiguration: () =>
    request<BackupDriveClientConfiguration>("/api/admin/backups/drive/client"),
  saveBackupDriveClientConfiguration: (payload: BackupDriveClientPayload) =>
    request<{ ok: boolean }>("/api/admin/backups/drive/client", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  backupSchedules: () => request<BackupScheduleList>("/api/admin/backups/schedules"),
  backupEncryptionConfiguration: () =>
    request<BackupEncryptionConfiguration>("/api/admin/backups/encryption"),
  saveBackupEncryptionConfiguration: (payload: {
    revision: string
    mode: "password"
    password?: string
    confirmPassword?: string
    currentPassword?: string
  }) =>
    request<{ ok: boolean }>("/api/admin/backups/encryption", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateBackupSchedule: (id: string, payload: BackupSchedulePayload) =>
    request<{ ok: boolean }>(`/api/admin/backups/destinations/${encodeURIComponent(id)}/schedule`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  backupCapabilities: () =>
    request<{
      onlineBackupAvailable: boolean
      restoreAvailable: boolean
      restoreMaxBytes: number
      discoveryAvailable: boolean
      driveOAuthAvailable: boolean
      recipient?: string
      reason?: string
    }>("/api/admin/backups/capabilities"),
  createBackupRestore: (payload: {
    sourceJobId: string
    discoveryEntryId?: string
    destinationId: string
    expectedSHA256: string
    destinationsRevision: string
    requestId: string
    identity?: string
    encryptionMode?: "password" | "key"
    backupPassword?: string
    password: string
    twoFactorCode: string
    confirm: boolean
  }) =>
    request<BackupUploadJob>("/api/admin/backups/restores", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  backupMaintenancePlans: () =>
    request<BackupMaintenancePlans>("/api/admin/backups/maintenance/plans"),
  createBackupMaintenance: (payload: {
    sourceJobId: string
    planId: string
    templateSHA256: string
    requestId: string
    password: string
    twoFactorCode?: string
    confirm: boolean
  }) =>
    request<BackupMaintenanceStatus>("/api/admin/backups/maintenance/requests", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  backupMaintenanceStatus: (requestId: string) =>
    request<BackupMaintenanceStatus>(
      `/api/admin/backups/maintenance/requests/${encodeURIComponent(requestId)}`
    ),
  createBackupDiscovery: (payload: {
    destinationId: string
    destinationsRevision: string
    requestId: string
    sourceFolderId?: string
  }) =>
    request<BackupUploadJob>("/api/admin/backups/discoveries", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  backupDiscoveryEntries: (id: string, cursor = "", signal?: AbortSignal) =>
    request<BackupDiscoveryPage>(
      `/api/admin/backups/jobs/${encodeURIComponent(id)}/discovery${cursor ? `?cursor=${encodeURIComponent(cursor)}` : ""}`,
      { signal }
    ),
  createBackupSnapshot: (payload: {
    destinationIds: string[]
    requestId: string
    destinationsRevision: string
    expectedRecipient: string
  }) =>
    request<BackupUploadJob>("/api/admin/backups/snapshots", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  backupArtifacts: () =>
    request<{ available: boolean; items: BackupArtifact[]; maxBytes: number }>(
      "/api/admin/backups/artifacts"
    ),
  backupUploadJobs: (cursor = "") =>
    request<{ items: BackupUploadJob[]; nextCursor: string }>(
      `/api/admin/backups/jobs${cursor ? `?cursor=${encodeURIComponent(cursor)}` : ""}`
    ),
  backupUploadJob: (id: string) =>
    request<BackupUploadJob>(`/api/admin/backups/jobs/${encodeURIComponent(id)}`),
  createBackupUpload: (payload: {
    artifactId: string
    destinationIds: string[]
    requestId: string
    destinationsRevision: string
  }) =>
    request<BackupUploadJob>("/api/admin/backups/jobs", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  cancelBackupUpload: (id: string) =>
    request<{ ok: boolean }>(`/api/admin/backups/jobs/${encodeURIComponent(id)}/cancel`, {
      method: "POST",
    }),
  resumeBackupUpload: (id: string, destinationsRevision: string) =>
    request<BackupUploadJob>(`/api/admin/backups/jobs/${encodeURIComponent(id)}/resume`, {
      method: "POST",
      body: JSON.stringify({ destinationsRevision }),
    }),
  deleteBackupUpload: (id: string) =>
    request<{ ok: boolean }>(`/api/admin/backups/jobs/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }),
  createBackupDestination: (payload: BackupDestinationPayload) =>
    request<{ ok: boolean }>("/api/admin/backups/destinations", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateBackupDestination: (id: string, payload: BackupDestinationPayload) =>
    request<{ ok: boolean }>(`/api/admin/backups/destinations/${encodeURIComponent(id)}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteBackupDestination: (id: string, revision: string) =>
    request<{ ok: boolean }>(`/api/admin/backups/destinations/${encodeURIComponent(id)}`, {
      method: "DELETE",
      body: JSON.stringify({ revision }),
    }),
  uploadFavicon: (file: File) => {
    const form = new FormData()
    form.append("file", file)
    return request<{ ok: boolean }>("/api/admin/settings/favicon", {
      method: "POST",
      body: form,
    })
  },
  deleteFavicon: () =>
    request<{ ok: boolean }>("/api/admin/settings/favicon", { method: "DELETE" }),
  senderLogoPack: () => request<SenderLogoPack>("/api/admin/settings/sender-logos"),
  updateSenderLogoPack: () =>
    request<{ ok: boolean; version: string; files: number; bytes: number; durationMs: number }>(
      "/api/admin/settings/sender-logos",
      { method: "POST" }
    ),
  registrationInvites: async (offset: number, limit: number, signal?: AbortSignal) => {
    const result = await request<ListResponse<RegistrationInvite>>(
      `/api/admin/registration-invites?offset=${offset}&limit=${limit}`,
      { signal }
    )
    if (!Array.isArray(result?.items)) throw new ApiError(0, "响应内容格式错误")
    result.items.forEach(validateInvite)
    return result
  },
  createRegistrationInvite: async (payload: {
    code?: string
    maxUses: number
    permissionGroupIds?: string[]
  }) => {
    const item = await request<RegistrationInvite>("/api/admin/registration-invites", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    validateInvite(item)
    const code = payload.code?.trim().toUpperCase()
    const groups = new Set(payload.permissionGroupIds)
    if (
      (code && item.code !== code) ||
      item.maxUses !== payload.maxUses ||
      item.usedCount !== 0 ||
      item.permissionGroupIds.length !== groups.size ||
      item.permissionGroupIds.some((id) => !groups.has(id))
    )
      throw new ApiError(0, "响应内容格式错误")
    return item
  },
  deleteRegistrationInvite: async (id: string) => {
    const result = await request<{ ok: boolean }>(`/api/admin/registration-invites/${id}`, {
      method: "DELETE",
    })
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  maildirSyncHealth: () => request<MaildirSyncHealth>("/api/admin/maildir-sync/health"),
  updateSystemSettings: (payload: Partial<SystemSettingsPayload>) =>
    request<SystemSettings>("/api/admin/settings", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  domainCertificate: () => request<DomainCertificateStatus>("/api/admin/domain-certificate"),
  // 后端同步签发或续期 ACME 证书，沿用较长的请求超时。
  saveDomainCertificate: (payload: DomainCertificatePayload) =>
    request<DomainCertificateStatus>("/api/admin/domain-certificate", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  renewDomainCertificate: () =>
    request<DomainCertificateStatus>("/api/admin/domain-certificate/renew", {
      method: "POST",
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  // overrides 只在设置页有未保存改动时传：让测试发送使用屏幕上的 SMTP 参数，
  // 而不是已保存的旧参数。全部字段可省略，省略即用服务端已保存的值。
  testSmtp: (to: string, overrides?: SmtpTestOverrides) =>
    request<{ ok: boolean }>("/api/admin/settings/test-smtp", {
      method: "POST",
      body: JSON.stringify({ to, ...overrides }),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  // overrides 只在设置页有未保存改动时传：用屏幕上的参数测翻译引擎。
  testTranslate: (overrides?: TranslateTestOverrides) =>
    request<{ ok: boolean; provider: string; translatedText: string }>(
      "/api/admin/settings/test-translate",
      {
        method: "POST",
        body: JSON.stringify(overrides ?? {}),
        timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
      }
    ),
  mailTemplates: () => request<ListResponse<MailTemplate>>("/api/admin/mail-templates"),
  updateMailTemplate: (
    key: string,
    payload: { subject: string; bodyText: string; bodyHtml: string }
  ) =>
    request<MailTemplate>(`/api/admin/mail-templates/${encodeURIComponent(key)}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  resetMailTemplate: (key: string) =>
    request<MailTemplate>(`/api/admin/mail-templates/${encodeURIComponent(key)}/reset`, {
      method: "POST",
    }),
  dnsRecords: (domainId: string) =>
    request<{ items: DNSRecord[] }>(`/api/admin/domains/${domainId}/dns-records`),
  checkDns: (domainId: string) =>
    request<DNSCheckResult>(`/api/admin/domains/${domainId}/check-dns`, { method: "POST" }),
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
  externalMessage: (id: string, remoteId: string) =>
    request<MailMessage>(
      `/api/mail/external-accounts/${id}/messages/${encodeURIComponent(remoteId)}`
    ),
  markExternalRead: (id: string, remoteId: string, read: boolean) =>
    request<{ ok: boolean }>(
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
