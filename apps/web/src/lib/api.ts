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
  DomainCertificatePayload,
  DomainCertificatePorts,
  DomainCertificateStatus,
} from "./api-types"

export * from "./api-types"

export const REQUEST_TIMEOUT_MS = 15_000
const MINI_APP_SESSION_PATH = "/api/telegram/miniapp/session"
const PUBLIC_SETTINGS_PATH = "/api/public/settings"
const MAIL_DELIVERY_TIMEOUT_MS = 60_000
export const BULK_ACTION_TIMEOUT_MS = 120_000

// 只允许公开快照进入查询缓存，避免把意外回显的请求字段持久化。
function certificateStatus(
  data: DomainCertificateStatus,
  expected?: DomainCertificatePayload
): DomainCertificateStatus {
  const invalid = () => new ApiError(0, "响应内容格式错误")
  if (!data?.acme) throw invalid()
  const { accessUrl, publicHostname, source, certificate, secretKeyConfigured } = data
  const {
    dnsProvider,
    challenge,
    domain,
    email,
    apiTokenConfigured,
    apiTokenHint,
    autoRenew,
    lastRenewedAt,
    lastError,
  } = data.acme
  if (
    ![accessUrl, publicHostname, domain, email, apiTokenHint, lastRenewedAt, lastError].every(
      (value) => typeof value === "string"
    ) ||
    ![secretKeyConfigured, apiTokenConfigured, autoRenew].every(
      (value) => typeof value === "boolean"
    ) ||
    !["manual", "none", "acme_dns"].includes(source) ||
    !["", "cloudflare", "alidns", "dnspod"].includes(dnsProvider) ||
    !["dns-01", "http-01"].includes(challenge) ||
    (expected?.source && source !== expected.source) ||
    (expected?.challenge && challenge !== expected.challenge) ||
    (expected?.dnsProvider && (dnsProvider !== expected.dnsProvider || !apiTokenConfigured)) ||
    (expected?.autoRenew !== undefined && autoRenew !== expected.autoRenew) ||
    (expected?.source === "manual" && !certificate)
  )
    throw invalid()
  let leaf = null
  if (certificate !== null) {
    if (!certificate) throw invalid()
    const { subject, dnsNames, notAfter } = certificate
    // Go 的空 DNS 名称切片可能序列化为 null。
    if (
      typeof subject !== "string" ||
      typeof notAfter !== "string" ||
      !Number.isFinite(Date.parse(notAfter)) ||
      (dnsNames !== null &&
        (!Array.isArray(dnsNames) || dnsNames.some((name) => typeof name !== "string")))
    )
      throw invalid()
    leaf = { subject, dnsNames: dnsNames ?? [], notAfter }
  }
  return {
    accessUrl,
    publicHostname,
    source,
    certificate: leaf,
    secretKeyConfigured,
    acme: {
      dnsProvider,
      challenge,
      domain,
      email,
      apiTokenConfigured,
      apiTokenHint,
      autoRenew,
      lastRenewedAt,
      lastError,
    },
  }
}

export async function request<T>(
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

// 数据库会重新排序共享范围和权限组，回执中的 ID 必须逐项匹配且不能重复。
function sameIds(actual: string[], expected: string[]) {
  if (!Array.isArray(actual) || actual.length !== expected.length) return false
  const remaining = new Set(expected)
  return actual.every((id) => remaining.delete(id))
}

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

// 与 Go strings.TrimSpace 一致，包括 U+0085，不剥掉 U+FEFF。
function trimServerText(value = "") {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")
}

// 创建和更新在提交后回读用户，期间另一位管理员可能又更改了角色、状态或权限组。
async function saveAdminUser(
  payload: Partial<
    Pick<AdminUser, "email" | "displayName" | "role" | "disabled" | "permissionGroupIds">
  >,
  id?: string
) {
  const path = id === undefined ? "/api/admin/users" : "/api/admin/users/" + encodeURIComponent(id)
  const item = requireSavedItem(
    await request<AdminUser>(path, { method: "POST", body: JSON.stringify(payload) }),
    id
  )
  const email = payload.email?.trim().toLowerCase()
  const name =
    payload.displayName === undefined ? undefined : trimServerText(payload.displayName) || email
  const groups = payload.permissionGroupIds
  if (
    (email !== undefined && item.email !== email) ||
    (name !== undefined && item.displayName !== name) ||
    (payload.role !== undefined && item.role !== payload.role) ||
    (payload.disabled !== undefined && item.disabled !== payload.disabled) ||
    (item.role !== "admin" && item.role !== "user") ||
    typeof item.disabled !== "boolean" ||
    !Array.isArray(item.permissionGroupIds)
  )
    throw new ApiError(0, "响应内容格式错误")
  // 未改动权限组时服务端沿用原分配。显式清空则回退到普通用户组。
  if (item.role === "admin") {
    if (
      (groups !== undefined && payload.role !== "admin") ||
      !sameIds(item.permissionGroupIds, ["pg_super_admin"])
    )
      throw new ApiError(0, "响应内容格式错误")
  } else if (id === undefined || groups !== undefined) {
    if (!sameIds(item.permissionGroupIds, groups?.length ? groups : ["pg_regular_user"]))
      throw new ApiError(0, "响应内容格式错误")
  }
  return item
}

async function confirmAdminAction(path: string, init: RequestInit) {
  const result = await request<{ ok: boolean }>(path, init)
  if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
  return result
}

type PermissionGroupInput = Pick<PermissionGroup, "name" | "description" | "permissions" | "limits">
const groupPath = "/api/admin/permission-groups"
const quotaKeys: (keyof PermissionLimits)[] = [
  "maxAttachmentMb",
  "smtpDailyLimit",
  "smtpMinuteLimit",
  "imapMinuteLimit",
  "pop3MinuteLimit",
  "maxMailboxes",
  "maxMailboxesPerDay",
]

function checkLimits(limits: PermissionLimits, expected?: PermissionLimits) {
  if (
    !limits ||
    quotaKeys.some(
      (key) =>
        !Number.isSafeInteger(limits[key]) ||
        limits[key] < 0 ||
        (expected && limits[key] !== expected[key])
    )
  )
    throw new ApiError(0, "响应内容格式错误")
  return limits
}

function adminItemPath(collection: string, id: string) {
  if (typeof id !== "string" || !id.trim() || id === "." || id === "..")
    throw new ApiError(400, "记录已变化，请刷新后重试")
  return collection + "/" + encodeURIComponent(id)
}

function checkGroup(group: PermissionGroup) {
  requireSavedItem(group)
  if (
    group.id === "." ||
    group.id === ".." ||
    typeof group.name !== "string" ||
    !trimServerText(group.name) ||
    typeof group.description !== "string" ||
    typeof group.system !== "boolean" ||
    ((group.id === "pg_super_admin" || group.id === "pg_regular_user") && !group.system) ||
    !Number.isSafeInteger(group.userCount) ||
    group.userCount < 0 ||
    !Array.isArray(group.permissions) ||
    new Set(group.permissions).size !== group.permissions.length
  )
    throw new ApiError(0, "响应内容格式错误")
}

async function permissionGroups(signal?: AbortSignal) {
  const data = await request<ListResponse<PermissionGroup> & { catalog: PermissionInfo[] }>(
    groupPath,
    { signal }
  )
  if (!Array.isArray(data?.items) || !Array.isArray(data.catalog) || !data.catalog.length)
    throw new ApiError(0, "响应内容格式错误")
  const keys = new Set<PermissionKey>()
  for (const entry of data.catalog) {
    if (
      typeof entry?.key !== "string" ||
      !entry.key.trim() ||
      keys.has(entry.key) ||
      typeof entry.label !== "string" ||
      typeof entry.description !== "string" ||
      typeof entry.category !== "string"
    )
      throw new ApiError(0, "响应内容格式错误")
    keys.add(entry.key)
  }
  const ids = new Set<string>()
  for (const group of data.items) {
    checkGroup(group)
    if (ids.has(group.id) || group.permissions.some((key) => !keys.has(key)))
      throw new ApiError(0, "响应内容格式错误")
    ids.add(group.id)
    // 旧版列表可省略整组限额，由默认值接口补齐，不能把残缺字段显示为不限。
    if (group.limits !== undefined) checkLimits(group.limits)
  }
  return data
}

async function savePermissionGroup(payload: PermissionGroupInput, id?: string) {
  const group = await request<PermissionGroup>(
    id === undefined ? groupPath : adminItemPath(groupPath, id),
    {
      method: "POST",
      body: JSON.stringify(payload),
    }
  )
  // 提交后服务端重新读取权限组，目录顺序可能变化，但不能遗漏或新增授权。
  checkGroup(group)
  checkLimits(group.limits, payload.limits)
  if (
    (id === undefined ? group.system : group.id !== id) ||
    group.name !== trimServerText(payload.name) ||
    group.description !== trimServerText(payload.description) ||
    !sameIds(group.permissions, payload.permissions)
  )
    throw new ApiError(0, "响应内容格式错误")
  return group
}

type DomainCollection = { enabled: boolean; targetMailboxId: string }

async function domainCollection(id: string, change?: DomainCollection) {
  const path = adminItemPath("/api/admin/domains", id) + "/collection"
  const item = await request<DomainCollection>(
    path,
    change ? { method: "POST", body: JSON.stringify(change) } : {}
  )
  if (
    typeof item?.enabled !== "boolean" ||
    typeof item.targetMailboxId !== "string" ||
    (item.enabled ? !item.targetMailboxId.trim() : item.targetMailboxId !== "") ||
    (change &&
      (item.enabled !== change.enabled ||
        item.targetMailboxId !== (change.enabled ? change.targetMailboxId : "")))
  )
    throw new ApiError(0, "响应内容格式错误")
  return { enabled: item.enabled, targetMailboxId: item.targetMailboxId }
}

const adminMailboxPath = "/api/admin/mailboxes"
type MailboxCreation = Pick<
  Mailbox,
  "domainId" | "localPart" | "displayName" | "quotaMb" | "userId"
>
type MailboxPatch = Partial<Pick<Mailbox, "userId" | "displayName" | "quotaMb" | "status">>

function checkAdminMailbox(item: Mailbox, id?: string) {
  requireSavedItem(item, id)
  if (
    [item.userId, item.domainId, item.localPart, item.address].some(
      (value) => typeof value !== "string" || !value.trim()
    ) ||
    !item.address.startsWith(item.localPart + "@") ||
    item.address.length <= item.localPart.length + 1 ||
    typeof item.displayName !== "string" ||
    (item.userEmail !== undefined && typeof item.userEmail !== "string") ||
    !Number.isSafeInteger(item.quotaMb) ||
    item.quotaMb < 0 ||
    (item.status !== "active" && item.status !== "disabled")
  )
    throw new ApiError(0, "响应内容格式错误")
  return item
}

async function saveAdminMailbox(payload: MailboxCreation | MailboxPatch, id?: string) {
  const path = id === undefined ? adminMailboxPath : adminItemPath(adminMailboxPath, id)
  const item = checkAdminMailbox(
    await request<Mailbox>(path, { method: "POST", body: JSON.stringify(payload) }),
    id
  )
  const creating = "domainId" in payload
  const name = trimServerText(payload.displayName)
  if (
    (creating &&
      (item.domainId !== payload.domainId ||
        item.localPart !== trimServerText(payload.localPart).toLowerCase() ||
        item.status !== "active")) ||
    (payload.displayName !== undefined &&
      item.displayName !== (creating && !name ? item.address : name)) ||
    (payload.userId !== undefined && item.userId !== trimServerText(payload.userId)) ||
    (payload.quotaMb !== undefined && item.quotaMb !== payload.quotaMb) ||
    ("status" in payload && payload.status !== undefined && item.status !== payload.status)
  )
    throw new ApiError(0, "响应内容格式错误")
  return item
}

const aliasPath = "/api/admin/aliases"
type AliasInput = Pick<Alias, "domainId" | "source" | "destination" | "enabled">
type AliasPatch = Pick<Alias, "enabled"> & Partial<Pick<Alias, "source" | "destination">>

function checkAlias(item: Alias, id?: string) {
  requireSavedItem(item, id)
  // 旧的无效地址仍允许停用和删除；不在读取列表时套用新建地址的规则。
  if (
    typeof item.domainId !== "string" ||
    !item.domainId.trim() ||
    typeof item.source !== "string" ||
    typeof item.destination !== "string" ||
    typeof item.enabled !== "boolean"
  )
    throw new ApiError(0, "响应内容格式错误")
}

async function saveAlias(payload: AliasInput | AliasPatch, id?: string) {
  const path = id === undefined ? aliasPath : adminItemPath(aliasPath, id)
  const item = await request<Alias>(path, { method: "POST", body: JSON.stringify(payload) })
  checkAlias(item, id)
  const source = trimServerText(payload.source).toLowerCase()
  const destination = payload.destination
    ?.split(",")
    .map((part) => trimServerText(part).toLowerCase())
    .join(",")
  if (
    ("domainId" in payload && item.domainId !== payload.domainId) ||
    item.enabled !== payload.enabled ||
    (payload.source !== undefined &&
      (source.includes("@")
        ? item.source !== source
        : !item.source.startsWith(source + "@") || item.source.length <= source.length + 1)) ||
    (destination !== undefined && item.destination !== destination)
  )
    throw new ApiError(0, "响应内容格式错误")
  return item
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

function checkedTemplate(template: MailTemplate) {
  if (
    typeof template?.key !== "string" ||
    !template.key.trim() ||
    typeof template.revision !== "string" ||
    !template.revision.trim() ||
    typeof template.customized !== "boolean" ||
    ![template.name, template.subject, template.bodyText, template.bodyHtml].every(
      (value) => typeof value === "string"
    ) ||
    (template.updatedAt !== null &&
      (typeof template.updatedAt !== "string" || !Number.isFinite(Date.parse(template.updatedAt))))
  )
    throw new ApiError(0, "响应内容格式错误")
  return template
}

type TemplateEdit = Pick<MailTemplate, "revision" | "subject" | "bodyText" | "bodyHtml">

async function writeTemplate(
  key: string,
  change: TemplateEdit | { revision: string },
  reset: boolean
) {
  // 缺省 revision 会触发服务端兼容旧客户端的无条件写入。旧快照必须先刷新。
  if (typeof change.revision !== "string" || !change.revision.trim())
    throw new ApiError(409, "邮件模板已更改，请刷新后重试")
  const path = "/api/admin/mail-templates/" + encodeURIComponent(key) + (reset ? "/reset" : "")
  const saved = checkedTemplate(
    await request<MailTemplate>(path, {
      method: "POST",
      body: JSON.stringify(change),
    })
  )
  if (
    saved.key !== key ||
    saved.revision === change.revision ||
    !saved.updatedAt ||
    (reset && saved.customized)
  )
    throw new ApiError(0, "响应内容格式错误")
  return saved
}

function validateInvite(item: RegistrationInvite) {
  requireSavedItem(item)
  if (
    typeof item.revision !== "string" ||
    !item.revision.trim() ||
    typeof item.code !== "string" ||
    !/^[A-Z0-9_-]{4,64}$/.test(item.code) ||
    !Number.isSafeInteger(item.maxUses) ||
    item.maxUses < 1 ||
    !Number.isSafeInteger(item.usedCount) ||
    item.usedCount < 0 ||
    item.usedCount > item.maxUses ||
    item.remainingUses !== item.maxUses - item.usedCount ||
    !Array.isArray(item.permissionGroupIds) ||
    !Array.isArray(item.permissionGroups) ||
    item.permissionGroups.length !== item.permissionGroupIds.length ||
    new Set(item.permissionGroupIds).size !== item.permissionGroupIds.length ||
    (item.unavailableGroupIds !== undefined &&
      (!Array.isArray(item.unavailableGroupIds) ||
        item.unavailableGroupIds.some((id) => !item.permissionGroupIds.includes(id)))) ||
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

type DeliveryQueuePage = ListResponse<AdminDeliveryQueueItem> & {
  page: number
  limit: number
  truncated?: boolean
  hasMore?: boolean
}

function readQueuePage(data: DeliveryQueuePage, query: URLSearchParams) {
  const invalid = () => new ApiError(0, "响应内容格式错误")
  const limit = Number(query.get("limit") ?? 50)
  const page = Number(query.get("page") ?? 1)
  const count = (value: number) => Number.isSafeInteger(value) && value >= 0
  const flag = (value?: boolean) => value === undefined || typeof value === "boolean"
  // 统计与分页查询之间允许任务进出队列，不能要求总数恰好匹配本页长度。
  if (
    !Array.isArray(data?.items) ||
    data.items.length > limit ||
    (data.page !== undefined && data.page !== page) ||
    (data.limit !== undefined && data.limit !== limit) ||
    (data.totalCount !== undefined && !count(data.totalCount)) ||
    !flag(data.truncated) ||
    !flag(data.hasMore)
  )
    throw invalid()
  const seen = new Set<string>()
  for (const row of data.items) {
    const { id, queueType, status, inFlight, retryable, cancelable } = requireSavedItem(row)
    // 精确查询允许不同队列出现同一 ID。同一队列中只能对应一项操作。
    const key = queueType + ":" + id
    if (
      seen.has(key) ||
      id !== id.trim() ||
      id === "." ||
      id === ".." ||
      !["send", "webhook", "telegram"].includes(queueType) ||
      !["pending", "failed", "delivered", "canceled"].includes(status) ||
      (query.has("queueId") && query.get("queueId") !== id) ||
      (query.has("queueType") && query.get("queueType") !== queueType) ||
      (query.has("status") && query.get("status") !== status) ||
      !count(row.attemptCount) ||
      !count(row.maxAttempts) ||
      typeof row.createdAt !== "string" ||
      typeof row.updatedAt !== "string" ||
      (row.lastError !== undefined && typeof row.lastError !== "string") ||
      !flag(inFlight) ||
      !flag(retryable) ||
      !flag(cancelable) ||
      !flag(row.payloadAvailable) ||
      ((retryable || cancelable) &&
        (inFlight ||
          row.deliveryState === "in_flight" ||
          status === "delivered" ||
          status === "canceled")) ||
      (retryable &&
        (status !== "failed" ||
          row.retryBlockedReason ||
          (queueType === "send" && row.payloadAvailable === false)))
    )
      throw invalid()
    seen.add(key)
  }
  return data
}

async function writeQueueTask(
  queueType: AdminDeliveryQueueItem["queueType"],
  id: string,
  retry: boolean
) {
  if (
    !["send", "webhook", "telegram"].includes(queueType) ||
    !id.trim() ||
    id === "." ||
    id === ".."
  )
    throw new ApiError(0, "响应内容格式错误")
  const path = `/api/admin/delivery-queue/${queueType}/${encodeURIComponent(id)}`
  const result = await request<{ ok: boolean }>(retry ? path + "/retry" : path, {
    method: retry ? "POST" : "DELETE",
  })
  if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
  return result
}

// 只有密码登录的第一步可以返回挑战。其余成功响应都必须明确对应一个可用账号，
// 避免清掉当前会话后才发现返回的是空对象或另一次挑战。
function authenticatedUser(data: LoginResponse) {
  const user = data?.user
  if (
    !user ||
    user.disabled ||
    (data.twoFactorRequired !== undefined && data.twoFactorRequired !== false) ||
    data.challengeToken !== undefined
  )
    throw new ApiError(0, "响应内容格式错误")
  return { user: requireSavedItem(user) }
}

async function submitAuth(
  path: string,
  payload: RegisterPayload | LinuxDoRegistrationPayload | { code: string }
) {
  return authenticatedUser(
    await request<LoginResponse>(path, { method: "POST", body: JSON.stringify(payload) })
  )
}

export const api = {
  publicSettings: () => request<PublicSettings>(PUBLIC_SETTINGS_PATH),
  miniAppSession: (initData: string) =>
    request<{ ok: boolean; user: User }>(MINI_APP_SESSION_PATH, {
      method: "POST",
      body: JSON.stringify({ initData }),
    }),
  register: (payload: RegisterPayload) => submitAuth("/api/auth/register", payload),
  login: async (payload: LoginPayload): Promise<LoginResponse> => {
    const data = await request<LoginResponse>("/api/auth/login", {
      method: "POST",
      body: JSON.stringify(payload),
    })
    if (data?.twoFactorRequired !== true) return authenticatedUser(data)
    if (
      payload.challengeToken ||
      data.user !== undefined ||
      typeof data.challengeToken !== "string" ||
      !data.challengeToken.trim()
    )
      throw new ApiError(0, "响应内容格式错误")
    return { twoFactorRequired: true, challengeToken: data.challengeToken }
  },
  linuxDoPendingRegistration: () =>
    request<LinuxDoPendingRegistration>("/api/auth/linuxdo/pending-registration"),
  linuxDoRegister: (payload: LinuxDoRegistrationPayload) =>
    submitAuth("/api/auth/linuxdo/register", payload),
  linuxDoTwoFactor: (code: string) => submitAuth("/api/auth/linuxdo/2fa", { code }),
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
  mailboxApplyOptions: () => request<MailboxApplyOptions>("/api/me/mailbox-apply-options"),
  applyMailbox: (payload: { domainId: string; localPart: string; displayName: string }) =>
    request<Mailbox>("/api/me/mailboxes/apply", { method: "POST", body: JSON.stringify(payload) }),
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
  adminOverview: (signal?: AbortSignal) =>
    request<AdminOverview>("/api/admin/overview", { signal }),
  users: (signal?: AbortSignal) => request<ListResponse<AdminUser>>("/api/admin/users", { signal }),
  permissionGroups,
  createPermissionGroup: (payload: PermissionGroupInput) => savePermissionGroup(payload),
  updatePermissionGroup: (id: string, payload: PermissionGroupInput) =>
    savePermissionGroup(payload, id),
  defaultPermissionLimits: async () =>
    checkLimits(await request<PermissionLimits>("/api/admin/permission-limits/defaults")),
  deletePermissionGroup: async (id: string) =>
    confirmAdminAction(adminItemPath(groupPath, id), { method: "DELETE" }),
  createUser: (payload: {
    email: string
    displayName: string
    role: "admin" | "user"
    password: string
    currentPassword: string
    disabled: boolean
    permissionGroupIds?: string[]
  }) => saveAdminUser(payload),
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
  ) => saveAdminUser(payload, id),
  resetUserPassword: (id: string, password: string, currentPassword: string) =>
    confirmAdminAction(`/api/admin/users/${encodeURIComponent(id)}/password`, {
      method: "POST",
      body: JSON.stringify({ password, currentPassword }),
    }),
  resetUserTwoFactor: (id: string, currentPassword: string) =>
    confirmAdminAction(`/api/admin/users/${encodeURIComponent(id)}/two-factor/reset`, {
      method: "POST",
      body: JSON.stringify({ currentPassword }),
    }),
  // 删除用户/邮箱是不可逆操作，后端要求当前密码二次认证（空体 => 401）。
  deleteUser: (id: string, password?: string) =>
    confirmAdminAction(`/api/admin/users/${encodeURIComponent(id)}`, {
      method: "DELETE",
      body: JSON.stringify({ currentPassword: password || "" }),
    }),
  domainCollection: (id: string) => domainCollection(id),
  domainCollectionTargets: async (signal?: AbortSignal) => {
    const data = await request<{ items: { id: string; address: string }[] }>(
      "/api/admin/domain-collection-targets",
      { signal }
    )
    if (!Array.isArray(data?.items)) throw new ApiError(0, "响应内容格式错误")
    const ids = new Set<string>()
    for (const item of data.items) {
      requireSavedItem(item)
      if (ids.has(item.id) || typeof item.address !== "string" || !item.address.trim())
        throw new ApiError(0, "响应内容格式错误")
      ids.add(item.id)
    }
    return data
  },
  setDomainCollection: (id: string, payload: DomainCollection) => domainCollection(id, payload),
  localDeliveryJobs: async (
    targetMailboxId: string,
    status: "pending" | "failed",
    signal?: AbortSignal
  ) => {
    const params = new URLSearchParams({ targetMailboxId, status, limit: "5" })
    const data = await request<{
      items: {
        id: string
        targetMailboxId: string
        status: string
        attempts: number
        lastError: string
      }[]
      hasMore: boolean
    }>("/api/admin/local-delivery-jobs?" + params, { signal })
    if (!Array.isArray(data?.items) || data.items.length > 5 || typeof data.hasMore !== "boolean")
      throw new ApiError(0, "响应内容格式错误")
    const ids = new Set<string>()
    for (const job of data.items) {
      requireSavedItem(job)
      if (
        ids.has(job.id) ||
        job.targetMailboxId !== targetMailboxId ||
        (status === "pending"
          ? job.status !== "queued" && job.status !== "sending"
          : job.status !== status) ||
        !Number.isSafeInteger(job.attempts) ||
        job.attempts < 0 ||
        typeof job.lastError !== "string"
      )
        throw new ApiError(0, "响应内容格式错误")
      ids.add(job.id)
    }
    return data
  },
  domains: (signal?: AbortSignal) =>
    request<ListResponse<Domain>>("/api/admin/domains", { signal }),
  createDomain: (name: string) =>
    request<Domain>("/api/admin/domains", { method: "POST", body: JSON.stringify({ name }) }),
  updateDomain: (id: string, payload: { status: string }) =>
    request<Domain>(`/api/admin/domains/${id}`, { method: "POST", body: JSON.stringify(payload) }),
  deleteDomain: (id: string) =>
    request<{ ok: boolean }>(`/api/admin/domains/${id}`, { method: "DELETE" }),
  mailboxes: async (signal?: AbortSignal) => {
    const data = await request<ListResponse<Mailbox>>(adminMailboxPath, { signal })
    if (!Array.isArray(data?.items)) throw new ApiError(0, "响应内容格式错误")
    const ids = new Set<string>()
    for (const item of data.items) {
      checkAdminMailbox(item)
      if (ids.has(item.id)) throw new ApiError(0, "响应内容格式错误")
      ids.add(item.id)
    }
    return data
  },
  createMailbox: (payload: MailboxCreation) => saveAdminMailbox(payload),
  updateMailbox: (id: string, payload: MailboxPatch) => saveAdminMailbox(payload, id),
  // 四项统计缺一不可，不能把缺失或无效的影响范围当作零损失。
  mailboxTransferImpact: async (id: string) => {
    const keys = ["importedMessages", "externalAccounts", "scheduledSends", "activeShares"] as const
    const impact = await request<Record<(typeof keys)[number], number>>(
      adminItemPath(adminMailboxPath, id) + "/transfer-impact"
    )
    if (!impact || keys.some((key) => !Number.isSafeInteger(impact[key]) || impact[key] < 0))
      throw new ApiError(0, "响应内容格式错误")
    return impact
  },
  deleteMailbox: async (id: string, password?: string) =>
    confirmAdminAction(adminItemPath(adminMailboxPath, id), {
      method: "DELETE",
      body: JSON.stringify({ currentPassword: password || "" }),
    }),
  aliases: async (signal?: AbortSignal) => {
    const data = await request<ListResponse<Alias>>(aliasPath, { signal })
    if (!Array.isArray(data?.items)) throw new ApiError(0, "响应内容格式错误")
    const ids = new Set<string>()
    for (const item of data.items) {
      checkAlias(item)
      if (ids.has(item.id)) throw new ApiError(0, "响应内容格式错误")
      ids.add(item.id)
    }
    return data
  },
  createAlias: (payload: AliasInput) => saveAlias(payload),
  updateAlias: (id: string, payload: AliasPatch) => saveAlias(payload, id),
  deleteAlias: async (id: string) =>
    confirmAdminAction(adminItemPath(aliasPath, id), { method: "DELETE" }),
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
  adminDeliveryQueue: async (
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
    const data = await request<DeliveryQueuePage>(
      `/api/admin/delivery-queue${suffix ? `?${suffix}` : ""}`,
      { signal }
    )
    return readQueuePage(data, query)
  },
  retryAdminDeliveryQueue: (queueType: AdminDeliveryQueueItem["queueType"], id: string) =>
    writeQueueTask(queueType, id, true),
  cancelAdminDeliveryQueue: (queueType: AdminDeliveryQueueItem["queueType"], id: string) =>
    writeQueueTask(queueType, id, false),
  systemSettings: (signal?: AbortSignal) =>
    request<SystemSettings>("/api/admin/settings", { signal }),
  uploadFavicon: (file: File) => {
    const form = new FormData()
    form.append("file", file)
    return confirmAdminAction("/api/admin/settings/favicon", {
      method: "POST",
      body: form,
    })
  },
  deleteFavicon: () => confirmAdminAction("/api/admin/settings/favicon", { method: "DELETE" }),
  senderLogoPack: () => request<SenderLogoPack>("/api/admin/settings/sender-logos"),
  updateSenderLogoPack: async () => {
    const result = await request<{
      ok: boolean
      version: string
      files: number
      bytes: number
      durationMs: number
    }>("/api/admin/settings/sender-logos", {
      method: "POST",
      // 服务端读取清单和下载图标包分别允许 20s 和 180s，另留解压时间。
      timeoutMs: 240_000,
    })
    if (
      result?.ok !== true ||
      typeof result.version !== "string" ||
      !result.version.trim() ||
      !Number.isSafeInteger(result.files) ||
      result.files <= 0 ||
      !Number.isSafeInteger(result.bytes) ||
      result.bytes < 0 ||
      !Number.isSafeInteger(result.durationMs) ||
      result.durationMs < 0
    )
      throw new ApiError(0, "响应内容格式错误")
    return result
  },
  registrationInvites: async (start: number | string, limit: number, signal?: AbortSignal) => {
    const params = new URLSearchParams({ limit: String(limit) })
    if (typeof start === "number") params.set("offset", String(start))
    else if (start) params.set("cursor", start)
    const result = await request<ListResponse<RegistrationInvite> & { hasMore: boolean }>(
      "/api/admin/registration-invites?" + params,
      { signal }
    )
    if (!Array.isArray(result?.items) || result.items.length > limit)
      throw new ApiError(0, "响应内容格式错误")
    result.items.forEach(validateInvite)
    const { items, nextCursor, hasMore } = result
    if (
      new Set(items.map((item) => item.id)).size !== items.length ||
      (typeof start === "string" &&
        (typeof hasMore !== "boolean" ||
          (hasMore
            ? items.length !== limit ||
              typeof nextCursor !== "string" ||
              !/^[A-Za-z0-9_-]{1,512}$/.test(nextCursor) ||
              nextCursor === start
            : nextCursor !== undefined)))
    )
      throw new ApiError(0, "响应内容格式错误")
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
      item.unavailableGroupIds?.length ||
      item.usedCount !== 0 ||
      item.permissionGroupIds.length !== groups.size ||
      item.permissionGroupIds.some((id) => !groups.has(id))
    )
      throw new ApiError(0, "响应内容格式错误")
    return item
  },
  deleteRegistrationInvite: async (id: string) => {
    if (!id.trim() || id === "." || id === "..") throw new ApiError(400, "无效的邀请码")
    const result = await request<{ ok: boolean }>(
      "/api/admin/registration-invites/" + encodeURIComponent(id),
      {
        method: "DELETE",
      }
    )
    if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
    return result
  },
  maildirSyncHealth: () => request<MaildirSyncHealth>("/api/admin/maildir-sync/health"),
  updateSystemSettings: (payload: Partial<SystemSettingsPayload>) =>
    request<SystemSettings>("/api/admin/settings", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  domainCertificatePorts: async (signal?: AbortSignal): Promise<DomainCertificatePorts> => {
    const data = await request<DomainCertificatePorts>(
      "/api/admin/domain-certificate/port-status",
      { signal, cache: "no-store" }
    )
    const { httpPort, httpsPort, http01Available, reason } = data ?? {}
    if (
      ![httpPort, httpsPort].every((port) => Number.isInteger(port) && port > 0 && port <= 65535) ||
      typeof http01Available !== "boolean" ||
      (http01Available
        ? reason !== ""
        : reason !== "port_80_required" && reason !== "challenge_unreachable")
    ) {
      throw new ApiError(0, "响应内容格式错误")
    }
    return { httpPort, httpsPort, http01Available, reason }
  },
  domainCertificate: () =>
    request<DomainCertificateStatus>("/api/admin/domain-certificate").then(certificateStatus),
  // 后端同步签发或续期 ACME 证书，沿用较长的请求超时。
  saveDomainCertificate: (payload: DomainCertificatePayload) =>
    request<DomainCertificateStatus>("/api/admin/domain-certificate", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }).then((data) => certificateStatus(data, payload)),
  renewDomainCertificate: () =>
    request<DomainCertificateStatus>("/api/admin/domain-certificate/renew", {
      method: "POST",
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }).then((data) => certificateStatus(data, { source: "acme_dns" })),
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
  mailTemplates: async () => {
    const list = await request<ListResponse<MailTemplate>>("/api/admin/mail-templates")
    if (
      !Array.isArray(list?.items) ||
      new Set(list.items.map((item) => checkedTemplate(item).key)).size !== list.items.length
    )
      throw new ApiError(0, "响应内容格式错误")
    return list
  },
  updateMailTemplate: (key: string, payload: TemplateEdit) => writeTemplate(key, payload, false),
  resetMailTemplate: (key: string, revision: string) => writeTemplate(key, { revision }, true),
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
