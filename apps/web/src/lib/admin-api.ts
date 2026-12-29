import { readDNSCheck, readDNSRecords, readDomains } from "./admin-domain-response"
import {
  checkMailbox,
  MAIL_DELIVERY_TIMEOUT_MS,
  readLocalMessage,
  request,
  requireSavedItem,
  sameIds,
  trimServerText,
} from "./api"
import { ApiError } from "./ui-errors"
import type {
  AdminUser,
  AdminOverview,
  Domain,
  Mailbox,
  Alias,
  MailMessage,
  DNSRecord,
  DNSCheckResult,
  ListResponse,
  SendQueueAuditEvent,
  AdminDeliveryQueueItem,
  MailTemplate,
  MaildirSyncHealth,
  SmtpTestOverrides,
  TranslateTestOverrides,
  SystemSettings,
  SystemSettingsPayload,
  SenderLogoPack,
  RegistrationInvite,
  PermissionGroup,
  PermissionInfo,
  PermissionKey,
  PermissionLimits,
  DomainCertificatePayload,
  DomainCertificateStatus,
} from "./api-types"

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

const secretFlags = {
  smtpPassword: "smtpPasswordSet",
  turnstileSecretKey: "turnstileSecretSet",
  linuxDoClientSecret: "linuxDoClientSecretSet",
  externalImapSecretKey: "externalImapSecretSet",
  externalImapGmailClientSecret: "externalImapGmailClientSecretSet",
  externalImapOutlookClientSecret: "externalImapOutlookClientSecretSet",
  translateAiKey: "translateAiKeySet",
  summaryAiKey: "summaryAiKeySet",
} as const satisfies Record<string, keyof SystemSettings>

function settingsSnapshot(data: SystemSettings, changes?: Partial<SystemSettingsPayload>) {
  const invalid = () => new ApiError(0, "响应内容格式错误")
  if (
    !data ||
    ![data.siteTitle, data.publicHostname, data.publicBaseUrl, data.smtpHost, data.smtpPort].every(
      (value) => typeof value === "string"
    ) ||
    ![data.sessionTtlHours, data.maildirScanSeconds].every(Number.isSafeInteger) ||
    ![
      data.allowInsecureHttp,
      data.openRegistration,
      data.inviteRegistrationEnabled,
      data.twoFactorEnabled,
      data.turnstileEnabled,
      data.smtpRequireTls,
    ].every((value) => typeof value === "boolean")
  )
    throw invalid()
  // GET 和 POST 的快照都可持久化。即使响应误带写入字段，也只保留是否已设置及提示。
  for (const name of Object.keys(secretFlags) as (keyof typeof secretFlags)[]) {
    Reflect.deleteProperty(data, name)
    const flag = data[secretFlags[name]]
    if (changes?.clearSecrets?.includes(name)) {
      if (flag !== false) throw invalid()
    } else if (changes?.[name] && flag !== true) throw invalid()
  }
  if (changes) {
    for (const [key, value] of Object.entries(changes)) {
      if (typeof value === "boolean" && data[key as keyof SystemSettings] !== value) throw invalid()
    }
    if (
      changes.siteTitle !== undefined &&
      data.siteTitle !== (trimServerText(changes.siteTitle) || "BlueMail Email")
    )
      throw invalid()
  }
  return data
}

async function confirmAdminAction(path: string, init: RequestInit & { timeoutMs?: number }) {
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

async function saveAdminMailbox(payload: MailboxCreation | MailboxPatch, id?: string) {
  const path = id === undefined ? adminMailboxPath : adminItemPath(adminMailboxPath, id)
  const item = checkMailbox(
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

function readAdminMessage(item: MailMessage, expectedId?: string) {
  readLocalMessage(item, expectedId)
  if (
    item.id === "." ||
    item.id === ".." ||
    typeof item.folder !== "string" ||
    typeof item.snippet !== "string" ||
    typeof item.receivedAt !== "string" ||
    !Number.isFinite(Date.parse(item.receivedAt)) ||
    [item.mailboxId, item.mailboxAddress, item.ownerEmail, item.recipientAddress].some(
      (value) => value !== undefined && typeof value !== "string"
    )
  )
    throw new ApiError(0, "响应内容格式错误")
  if (!expectedId) {
    // 摘要会进入 sessionStorage。即使意外收到完整邮件，也不能把正文或附件写入快照。
    delete item.bodyText
    delete item.bodyHtml
    delete item.attachments
    return item
  }
  if (
    (item.bodyText !== undefined && typeof item.bodyText !== "string") ||
    (item.bodyHtml !== undefined && typeof item.bodyHtml !== "string") ||
    (item.attachments !== undefined &&
      (!Array.isArray(item.attachments) ||
        item.attachments.some(
          (file) =>
            typeof file?.id !== "string" ||
            !file.id.trim() ||
            file.id === "." ||
            file.id === ".." ||
            file.messageId !== expectedId ||
            typeof file.filename !== "string" ||
            (file.contentId !== undefined && typeof file.contentId !== "string") ||
            !Number.isSafeInteger(file.sizeBytes) ||
            file.sizeBytes < 0
        )))
  )
    throw new ApiError(0, "响应内容格式错误")
  return item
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

// 后台路由与各分区共用这组接口，普通用户页面无需加载管理操作与回执校验。
export const adminApi = {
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
  domains: async (signal?: AbortSignal) =>
    readDomains(await request<ListResponse<Domain>>("/api/admin/domains", { signal })),
  createDomain: (name: string) =>
    request<Domain>("/api/admin/domains", { method: "POST", body: JSON.stringify({ name }) }),
  updateDomain: (id: string, payload: { status: string }) =>
    request<Domain>(adminItemPath("/api/admin/domains", id), {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteDomain: (id: string) =>
    confirmAdminAction(adminItemPath("/api/admin/domains", id), { method: "DELETE" }),
  mailboxes: async (signal?: AbortSignal) => {
    const data = await request<ListResponse<Mailbox>>(adminMailboxPath, { signal })
    if (!Array.isArray(data?.items)) throw new ApiError(0, "响应内容格式错误")
    const ids = new Set<string>()
    for (const item of data.items) {
      checkMailbox(item)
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
  adminMessages: async (
    params: { mailboxId?: string; folder?: string; q?: string; cursor?: string } = {},
    signal?: AbortSignal
  ) => {
    const query = new URLSearchParams()
    if (params.mailboxId) query.set("mailboxId", params.mailboxId)
    if (params.folder) query.set("folder", params.folder)
    if (params.q) query.set("q", params.q)
    if (params.cursor) query.set("cursor", params.cursor)
    const suffix = query.toString()
    const page = await request<ListResponse<MailMessage>>(
      `/api/admin/messages${suffix ? `?${suffix}` : ""}`,
      { signal }
    )
    if (
      !Array.isArray(page?.items) ||
      (page.nextCursor !== undefined && typeof page.nextCursor !== "string") ||
      (page.nextCursor && page.nextCursor === params.cursor)
    )
      throw new ApiError(0, "响应内容格式错误")
    const seen = new Set<string>()
    const mailbox = params.mailboxId
    for (const item of page.items) {
      readAdminMessage(item)
      if (
        seen.has(item.id) ||
        (mailbox === "unregistered"
          ? !!item.mailboxId
          : mailbox && mailbox !== "all" && item.mailboxId !== mailbox)
      )
        throw new ApiError(0, "响应内容格式错误")
      seen.add(item.id)
    }
    return { items: page.items, nextCursor: page.nextCursor }
  },
  adminMessage: async (id: string, signal?: AbortSignal) => {
    const path = adminItemPath("/api/admin/messages", id)
    return readAdminMessage(await request<MailMessage>(path, { signal }), id)
  },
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
    request<SystemSettings>("/api/admin/settings", { signal }).then(settingsSnapshot),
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
      // 站点域名和 Mini App 开关可能各自等待证书与菜单同步。
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }).then((data) => settingsSnapshot(data, payload)),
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
    confirmAdminAction("/api/admin/settings/test-smtp", {
      method: "POST",
      body: JSON.stringify({ to, ...overrides }),
      timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
    }),
  // overrides 只在设置页有未保存改动时传：用屏幕上的参数测翻译引擎。
  testTranslate: async (overrides?: TranslateTestOverrides) => {
    const result = await request<{ ok: boolean; provider: string; translatedText: string }>(
      "/api/admin/settings/test-translate",
      {
        method: "POST",
        body: JSON.stringify(overrides ?? {}),
        timeoutMs: MAIL_DELIVERY_TIMEOUT_MS,
      }
    )
    if (
      result?.ok !== true ||
      (result.provider !== "builtin" && result.provider !== "ai") ||
      (overrides?.provider !== undefined && overrides.provider !== result.provider) ||
      typeof result.translatedText !== "string" ||
      !result.translatedText.trim()
    )
      throw new ApiError(0, "响应内容格式错误")
    return result
  },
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
  dnsRecords: async (domainId: string, name: string, signal?: AbortSignal) => {
    const path = adminItemPath("/api/admin/domains", domainId) + "/dns-records"
    return readDNSRecords(await request<{ items: DNSRecord[] }>(path, { signal }), name)
  },
  checkDns: async (domainId: string, name: string) => {
    const path = adminItemPath("/api/admin/domains", domainId) + "/check-dns"
    return readDNSCheck(await request<DNSCheckResult>(path, { method: "POST" }), name)
  },
}
