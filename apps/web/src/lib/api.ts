import { ApiError, TimeoutError, errorMessage } from "./ui-errors"
import { authSessionGeneration, expireAuthSession } from "./auth-session"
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

let unauthorizedHandler: (() => void) | null = null

// 401 的处理放到 main.tsx 注册：api.ts 不能反向 import QueryClient，
// 否则 main → api → main 成环。会话状态独立于会被删除的 query。
export function setUnauthorizedHandler(handler: (() => void) | null) {
  unauthorizedHandler = handler
}

export * from "./api-types"

export const REQUEST_TIMEOUT_MS = 15_000
const MAIL_DELIVERY_TIMEOUT_MS = 60_000
const BULK_ACTION_TIMEOUT_MS = 120_000

async function request<T>(
  path: string,
  init: RequestInit & { timeoutMs?: number } = {}
): Promise<T> {
  const { timeoutMs, ...requestInit } = init
  const generation = authSessionGeneration()
  const controller = new AbortController()
  let timedOut = false
  const timeout = window.setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs || REQUEST_TIMEOUT_MS)
  const externalSignal = requestInit.signal
  const abortFromExternalSignal = () => controller.abort()
  if (externalSignal) {
    if (externalSignal.aborted) controller.abort()
    else externalSignal.addEventListener("abort", abortFromExternalSignal, { once: true })
  }
  try {
    const res = await fetch(path, {
      credentials: "include",
      ...requestInit,
      headers: {
        ...(requestInit.body instanceof FormData ? {} : { "Content-Type": "application/json" }),
        ...(requestInit.headers || {}),
      },
      signal: controller.signal,
    })
    if (!res.ok) {
      // 会话没了：把本地缓存快照也清掉，别让下次打开先画出上一个会话的邮件。
      if (
        res.status === 401 &&
        !path.startsWith("/api/auth/") &&
        res.headers.get("X-BlueMail-Session") !== "valid"
      ) {
        expireAuthSession(generation, () => unauthorizedHandler?.())
      }
      let message = `${res.status} ${res.statusText}`
      try {
        const body = await res.json()
        message = body.error || message
      } catch {
        // Keep the HTTP status when the error response is not JSON.
      }
      throw new ApiError(res.status, message)
    }
    // 204 No Content / 空 body 是合法响应（大量 DELETE 接口），不能当 JSON 解析失败。
    const text = await res.text()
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
    if (generation !== authSessionGeneration() && !path.startsWith("/api/auth/")) {
      throw new ApiError(401, "unauthorized")
    }
    return data
  } catch (error) {
    if (error instanceof DOMException && error.name === "AbortError") {
      if (timedOut) {
        throw new TimeoutError("请求超时，请检查后端服务是否正常", { cause: error })
      }
      // 调用方主动取消（翻页、路由切换）不是后端故障，保留 AbortError 交给调用方处理。
      throw error
    }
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

export const api = {
  publicSettings: () => request<PublicSettings>("/api/public/settings"),
  miniAppSession: (initData: string) =>
    request<{ ok: boolean; user: User }>("/api/telegram/miniapp/session", {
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
  logout: () => request<{ ok: boolean }>("/api/auth/logout", { method: "POST" }),
  me: () => request<{ user: User; preferences?: UserPreferences }>("/api/me"),
  linuxDoIdentity: () => request<LinuxDoIdentity>("/api/me/auth/linuxdo"),
  startLinuxDoLink: (payload: { currentPassword: string; twoFactorCode?: string }) =>
    request<{ url: string }>("/api/me/auth/linuxdo/link", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  unlinkLinuxDo: (payload: { currentPassword: string; twoFactorCode?: string }) =>
    request<{ ok: boolean; unlinked: boolean }>("/api/me/auth/linuxdo", {
      method: "DELETE",
      body: JSON.stringify(payload),
    }),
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
  updateAvatar: (file: File) => {
    const form = new FormData()
    form.append("file", file)
    return request<{ ok: boolean; avatarUrl: string }>("/api/me/avatar", {
      method: "POST",
      body: form,
    })
  },
  deleteAvatar: () => request<{ ok: boolean }>("/api/me/avatar", { method: "DELETE" }),
  changePassword: (payload: { currentPassword: string; newPassword: string }) =>
    request<{ ok: boolean }>("/api/me/password", { method: "POST", body: JSON.stringify(payload) }),
  apiTokens: () => request<ListResponse<APIToken>>("/api/me/api-tokens"),
  createApiToken: (payload: {
    name: string
    expiresAt?: string
    scopes: string[]
    currentPassword: string
    twoFactorCode?: string
  }) =>
    request<{ token: string; item: APIToken }>("/api/me/api-tokens", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateApiToken: (
    id: string,
    payload: {
      name?: string
      expiresAt?: string
      disabled?: boolean
      scopes?: string[]
      currentPassword?: string
      twoFactorCode?: string
    }
  ) =>
    request<APIToken>(`/api/me/api-tokens/${id}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteApiToken: (id: string) =>
    request<{ ok: boolean }>(`/api/me/api-tokens/${id}`, { method: "DELETE" }),
  setupTwoFactor: (currentPassword: string) =>
    request<{ secret: string; otpauthUrl: string }>("/api/me/2fa/setup", {
      method: "POST",
      body: JSON.stringify({ currentPassword }),
    }),
  enableTwoFactor: (code: string, currentPassword: string) =>
    request<{ user: User }>("/api/me/2fa/enable", {
      method: "POST",
      body: JSON.stringify({ code, currentPassword }),
    }),
  disableTwoFactor: (code: string, currentPassword: string) =>
    request<{ user: User }>("/api/me/2fa/disable", {
      method: "POST",
      body: JSON.stringify({ code, currentPassword }),
    }),
  contacts: () => request<ListResponse<Contact>>("/api/me/contacts"),
  createContact: (payload: { name: string; email: string; note: string }) =>
    request<Contact>("/api/me/contacts", { method: "POST", body: JSON.stringify(payload) }),
  deleteContact: (id: string) =>
    request<{ ok: boolean }>(`/api/me/contacts/${id}`, { method: "DELETE" }),
  signatures: () => request<ListResponse<MailSignature>>("/api/me/signatures"),
  createSignature: (payload: {
    mailboxId: string
    name: string
    content: string
    isDefault: boolean
  }) =>
    request<MailSignature>("/api/me/signatures", { method: "POST", body: JSON.stringify(payload) }),
  updateSignature: (
    id: string,
    payload: { mailboxId: string; name: string; content: string; isDefault: boolean }
  ) =>
    request<MailSignature>(`/api/me/signatures/${id}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  setDefaultSignature: (id: string) =>
    request<MailSignature>(`/api/me/signatures/${id}/default`, { method: "POST" }),
  deleteSignature: (id: string) =>
    request<{ ok: boolean }>(`/api/me/signatures/${id}`, { method: "DELETE" }),
  defaultSignature: (mailboxId?: string) =>
    request<{ signature: MailSignature | null }>(
      `/api/me/signatures/default${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  rules: () => request<ListResponse<MailRule>>("/api/me/rules"),
  createRule: (payload: {
    mailboxId: string
    name: string
    matchMode: "all" | "any"
    conditions: MailRuleCondition[]
    actions: MailRuleAction[]
    applyToExisting: boolean
    stopProcessing: boolean
    enabled: boolean
  }) => request<MailRule>("/api/me/rules", { method: "POST", body: JSON.stringify(payload) }),
  deleteRule: (id: string) => request<{ ok: boolean }>(`/api/me/rules/${id}`, { method: "DELETE" }),
  telegramSettings: () => request<TelegramSettings>("/api/me/telegram"),
  saveTelegramSettings: (payload: {
    botToken?: string
    chatId: string
    enabled: boolean
    currentPassword?: string
    twoFactorCode?: string
  }) =>
    request<TelegramSettings>("/api/me/telegram", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteTelegramSettings: () => request<{ ok: boolean }>("/api/me/telegram", { method: "DELETE" }),
  testTelegramSettings: () => request<{ ok: boolean }>("/api/me/telegram/test", { method: "POST" }),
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
  createBlockedSender: (payload: { mailboxId: string; email: string; reason: string }) =>
    request<BlockedSender>("/api/me/blocked-senders", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteBlockedSender: (id: string) =>
    request<{ ok: boolean }>(`/api/me/blocked-senders/${id}`, { method: "DELETE" }),
  allowedSenders: () => request<ListResponse<AllowedSender>>("/api/me/allowed-senders"),
  createAllowedSender: (payload: { mailboxId: string; email: string; reason: string }) =>
    request<AllowedSender>("/api/me/allowed-senders", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteAllowedSender: (id: string) =>
    request<{ ok: boolean }>(`/api/me/allowed-senders/${id}`, { method: "DELETE" }),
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
  shareUsers: (q: string) =>
    request<ListResponse<ShareUser>>(`/api/me/share-users?q=${encodeURIComponent(q)}`),
  mailboxShares: (mailboxId?: string) =>
    request<ListResponse<MailboxShare>>(
      `/api/me/mailbox-shares${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  receivedMailboxShares: () =>
    request<ListResponse<MailboxShare>>("/api/me/mailbox-shares/received"),
  createMailboxShare: (payload: MailboxSharePayload) =>
    request<MailboxShare>("/api/me/mailbox-shares", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateMailboxShare: (id: string, payload: MailboxShareUpdatePayload) =>
    request<MailboxShare>(`/api/me/mailbox-shares/${id}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteMailboxShare: (id: string) =>
    request<{ ok: boolean }>(`/api/me/mailbox-shares/${id}`, { method: "DELETE" }),
  leaveMailboxShare: (id: string) =>
    request<{ ok: boolean }>(`/api/me/mailbox-shares/${id}/leave`, { method: "DELETE" }),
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
      // 省略 displayName / permissionGroupIds 表示「保持原值」，列表里的快捷
      // 操作只提交真正要改的字段，避免用过期的行快照覆盖别人的修改。
      displayName?: string
      role: "admin" | "user"
      disabled: boolean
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
    payload: { userId: string; displayName: string; quotaMb: number; status: string }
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
  updateAlias: (id: string, payload: { source: string; destination: string; enabled: boolean }) =>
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
    params: { queueType?: string; status?: string; page?: number; limit?: number } = {},
    signal?: AbortSignal
  ) => {
    const query = new URLSearchParams()
    if (params.queueType && params.queueType !== "all") query.set("queueType", params.queueType)
    if (params.status && params.status !== "all") query.set("status", params.status)
    if (params.page) query.set("page", String(params.page))
    if (params.limit) query.set("limit", String(params.limit))
    const suffix = query.toString()
    return request<ListResponse<AdminDeliveryQueueItem> & { page: number; limit: number }>(
      `/api/admin/delivery-queue${suffix ? `?${suffix}` : ""}`,
      { signal }
    )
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
  registrationInvites: () =>
    request<ListResponse<RegistrationInvite>>("/api/admin/registration-invites"),
  createRegistrationInvite: (payload: {
    code?: string
    maxUses: number
    permissionGroupIds?: string[]
  }) =>
    request<RegistrationInvite>("/api/admin/registration-invites", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteRegistrationInvite: (id: string) =>
    request<{ ok: boolean }>(`/api/admin/registration-invites/${id}`, { method: "DELETE" }),
  maildirSyncHealth: () => request<MaildirSyncHealth>("/api/admin/maildir-sync/health"),
  updateSystemSettings: (payload: SystemSettingsPayload) =>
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
  myMailboxes: () => request<ListResponse<Mailbox>>("/api/mail/mailboxes"),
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
    request<{ ok: boolean }>(
      `/api/mail/external-accounts/${id}/messages/${encodeURIComponent(remoteId)}/star`,
      { method: "POST", body: JSON.stringify({ starred }) }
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
  messages: (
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
    return request<ListResponse<MailMessage>>(`/api/mail/messages?${params.toString()}`, {
      signal,
    })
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
  message: (id: string, options: { markRead?: boolean; signal?: AbortSignal } = {}) =>
    request<MailMessage>(
      `/api/mail/messages/${id}${options.markRead === false ? "?markRead=0" : ""}`,
      { signal: options.signal }
    ),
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
  send: (payload: SendPayload) =>
    request<MailMessage>("/api/mail/send", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  scheduledSends: (mailboxId?: string) =>
    request<ListResponse<ScheduledSend>>(
      `/api/mail/scheduled-sends${mailboxId ? `?mailboxId=${encodeURIComponent(mailboxId)}` : ""}`
    ),
  scheduleSend: (payload: ScheduleSendPayload) =>
    request<ScheduledSend>("/api/mail/schedule-send", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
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
  saveDraft: (payload: DraftPayload, id?: string) =>
    request<MailMessage>(id ? `/api/mail/drafts/${id}` : "/api/mail/drafts", {
      method: "POST",
      body: JSON.stringify(payload),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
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
  star: (id: string, starred: boolean) =>
    request<{ ok: boolean }>(`/api/mail/messages/${id}/star`, {
      method: "POST",
      body: JSON.stringify({ starred }),
    }),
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
