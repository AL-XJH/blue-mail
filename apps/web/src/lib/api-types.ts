export type PermissionKey =
  | "mail.access"
  | "mail.messages.read"
  | "mail.messages.send"
  | "mail.messages.drafts"
  | "mail.messages.schedule"
  | "mail.messages.organize"
  | "mail.labels.manage"
  | "mail.attachments.download"
  | "mail.contacts.manage"
  | "mail.signatures.manage"
  | "mail.rules.manage"
  | "mail.blocked_senders.manage"
  | "mail.stats.view"
  | "mail.mailboxes.apply"
  | "admin.overview.view"
  | "admin.users.view"
  | "admin.users.create"
  | "admin.users.update"
  | "admin.users.delete"
  | "admin.users.reset_password"
  | "admin.permission_groups.view"
  | "admin.permission_groups.create"
  | "admin.permission_groups.update"
  | "admin.permission_groups.delete"
  | "admin.domains.view"
  | "admin.domains.create"
  | "admin.domains.update"
  | "admin.domains.delete"
  | "admin.dns.view"
  | "admin.dns.check"
  | "admin.mailboxes.view"
  | "admin.mailboxes.create"
  | "admin.mailboxes.update"
  | "admin.mailboxes.delete"
  | "admin.aliases.view"
  | "admin.aliases.create"
  | "admin.aliases.update"
  | "admin.aliases.delete"
  | "admin.messages.view"
  | "admin.messages.read"
  | "admin.messages.attachments"
  | "admin.settings.view"
  | "admin.settings.update"
  | "admin.settings.test_smtp"
  | "admin.templates.view"
  | "admin.templates.update"
  | "admin.templates.reset"
export type PermissionInfo = {
  key: PermissionKey
  label: string
  description: string
  category: string
}
export type PermissionLimits = {
  maxAttachmentMb: number
  smtpDailyLimit: number
  smtpMinuteLimit: number
  imapMinuteLimit: number
  pop3MinuteLimit: number
  maxMailboxes: number
  maxMailboxesPerDay: number
}
type PermissionGroupSummary = { id: string; name: string }
export type PermissionGroup = {
  id: string
  name: string
  description: string
  permissions: PermissionKey[]
  limits: PermissionLimits
  system: boolean
  userCount: number
  createdAt: string
  updatedAt: string
}
export type UserPreferences = {
  showRemoteImages: boolean
}

export type User = {
  id: string
  email: string
  displayName: string
  avatarUrl?: string
  role: "admin" | "user"
  disabled: boolean
  protected: boolean
  twoFactorEnabled: boolean
  permissions: PermissionKey[]
  limits: PermissionLimits
  permissionGroupIds: string[]
  permissionGroups: PermissionGroupSummary[]
  mailboxesCreatedTotal: number
  mailboxCount: number
  mailboxQuotaBonus: number
  createdAt: string
}
export type APIToken = {
  revoked: boolean
  id: string
  name: string
  lastUsedAt?: string
  expiresAt?: string
  disabled: boolean
  scopes: string[]
  createdAt: string
  updatedAt: string
}
export type AdminUser = User & { mailboxes?: string[] }
export type AdminOverview = {
  users: number
  activeUsers: number
  domains: number
  mailboxes: number
  activeMailboxes: number
  aliases: number
  messages: number
  unreadMessages: number
  storageBytes: number
}
export type Domain = {
  id: string
  name: string
  status: "active" | "disabled"
  dkimSelector: string
  dkimPublicKey?: string
  dnsStatus: string
  dnsCheckedAt?: string
  createdAt: string
}
export type Mailbox = {
  id: string
  userId: string
  userEmail?: string
  domainId: string
  localPart: string
  address: string
  displayName: string
  quotaMb: number
  status: "active" | "disabled"
  createdAt: string
  access?: "owner" | "read"
  sharedBy?: string
  shareScope?: "all" | "custom"
  shareIncludesStarred?: boolean
  shareAllowsAttachments?: boolean
}
export type ShareUser = { id: string; email: string; displayName: string }
type MailboxShareStatus = "active" | "expiring" | "expired" | "revoked" | "left"
export type MailboxShare = {
  id: string
  mailboxId: string
  mailboxAddress: string
  ownerUserId: string
  ownerEmail: string
  ownerName: string
  sharedWithUserId: string
  sharedWithEmail: string
  sharedWithName: string
  scope: "all" | "custom"
  includeStarred: boolean
  folderIds: string[]
  folderNames: string[]
  labelIds: string[]
  labelNames: string[]
  allowAttachments: boolean
  version: number
  status: MailboxShareStatus
  expiresAt?: string
  lastAccessedAt?: string
  revokedAt?: string
  leftAt?: string
  createdAt: string
}
export type MailboxSharePayload = {
  mailboxId: string
  sharedWithUserId: string
  scope: "all" | "custom"
  includeStarred: boolean
  folderIds: string[]
  labelIds: string[]
  allowAttachments: boolean
  expiresInDays?: 0 | 7 | 30 | 90
  expiresAt?: string
}
export type MailboxShareUpdatePayload = Omit<
  MailboxSharePayload,
  "mailboxId" | "sharedWithUserId"
> & { version: number }
export type MailboxShareAuditEvent = {
  id: string
  shareId: string
  actorEmail: string
  event: "created" | "updated" | "renewed" | "revoked" | "left" | "accessed"
  details: Record<string, unknown>
  createdAt: string
}
export type UserNotification = {
  id: string
  type: string
  title: string
  body: string
  data: Record<string, unknown>
  readAt?: string
  createdAt: string
}
export type Alias = {
  id: string
  domainId: string
  source: string
  destination: string
  enabled: boolean
  createdAt: string
}
export type MailFolder = {
  id: string
  name: string
  role: string
  sortOrder: number
  unreadCount: number
  totalCount: number
  uidValidity: number
  uidNext: number
  highestModseq: number
}
export type Attachment = {
  id: string
  messageId: string
  filename: string
  contentType: string
  sizeBytes: number
  createdAt: string
  contentId?: string
}
export type MailLabel = {
  id: string
  mailboxId?: string
  name: string
  color: string
  sortOrder?: number
  messageCount?: number
}
export type BulkMessageAction =
  | "read"
  | "unread"
  | "star"
  | "unstar"
  | "archive"
  | "unarchive"
  | "trash"
  | "spam"
  | "untrash"
  | "notspam"
  | "delete"

export type MailMessage = {
  id: string
  mailboxId?: string
  mailboxAddress?: string
  ownerEmail?: string
  recipientAddress?: string
  folderId: string
  folder: string
  messageUid: string
  imapUid: number
  imapModseq: number
  messageId: string
  threadId?: string
  threadCount?: number
  inReplyTo?: string
  references?: string
  subject: string
  from: string
  fromName?: string
  replyTo?: string
  to: string[]
  cc: string[]
  bcc?: string[]
  sentAt: string
  receivedAt: string
  snippet: string
  verificationCode?: string
  bodyText?: string
  bodyHtml?: string
  isRead: boolean
  isStarred: boolean
  hasAttachments: boolean
  sizeBytes: number
  attachments?: Attachment[]
  labels?: MailLabel[]
  sendQueueId?: string
  sendQueueStatus?: SendQueueStatus
  externalAccountId?: string
}
export type DNSRecord = { type: string; name: string; value: string; ttl: number }
export type DNSCheckResult = {
  domain: string
  status: string
  checks: Record<string, { ok: boolean; uncertain?: boolean; message: string; found?: string[] }>
}
export type ListResponse<T> = { items: T[]; nextCursor?: string; totalCount?: number }
export type MailTranslation = {
  translatedText: string
  translatedHtml?: string
  sourceLanguage?: string
  targetLanguage: string
  truncated: boolean
  provider?: "ai" | "builtin"
}
export type SendPayload = {
  mailboxId?: string
  // 发件地址：留空用邮箱自身地址；别名/授权地址必须命中 send_as_grants。
  from?: string
  // 客户端生成的幂等键：超时重试/双击不会在草稿箱里出现两份。
  clientToken?: string
  to: string[]
  cc: string[]
  bcc: string[]
  subject: string
  text: string
  html: string
  inReplyTo?: string
  references?: string
  attachments: { filename: string; contentType: string; contentBase64: string }[]
}
export type DraftPayload = Omit<SendPayload, "attachments"> & {
  attachments?: SendPayload["attachments"]
  // 打开/上次保存草稿时的 imapModseq。带上它时服务端按 CAS 更新，
  // 另一个标签页先保存过会返回 409，避免后写整封覆盖先写。
  baseModseq?: number
}
export type ScheduleSendPayload = SendPayload & {
  draftId?: string
  // 分别发送 + 定时：同一批收件人的排期共享一个批次号，删草稿时整批取消。
  batchId?: string
  sendAt: string
}
export type ScheduledSend = {
  id: string
  mailboxId: string
  draftId?: string
  subject: string
  to: string[]
  snippet: string
  sendAt: string
  status: "pending" | "sending" | "sent" | "failed" | "canceled" | "cancelled"
  error?: string
  createdAt: string
  updatedAt: string
  sentAt?: string
}
export type SendQueueStatus = "queued" | "sending" | "delivered" | "failed" | "canceled"
export type SendQueueItem = {
  id: string
  mailboxId: string
  sentMessageId?: string
  messageId?: string
  mailFrom?: string
  headerFrom?: string
  subject: string
  recipients: string[]
  source: string
  status: SendQueueStatus
  attemptCount: number
  maxAttempts: number
  nextAttemptAt?: string
  /** scheduled = 还会自动退避重试；terminal = 不会再自动尝试；非 failed 行为空。 */
  retryState?: "scheduled" | "terminal"
  /** 与后端手动重试接口的守卫一致：报文还在、且上次不是「结果未知」。 */
  retryable?: boolean
  payloadAvailable?: boolean
  lastError?: string
  error?: string
  failureReason?: string
  createdAt: string
  updatedAt: string
  deliveredAt?: string
  rejectedRecipients?: SendQueueRejection[]
}
type SendQueueRejection = {
  recipient: string
  reason: string
  occurredAt: string
}
export type SendQueueAuditEvent = {
  id: string
  queueId?: string
  mailboxId?: string
  mailboxAddress?: string
  sentMessageId?: string
  messageId?: string
  source?: string
  status?: SendQueueStatus
  event?: string
  eventType?: string
  mailFrom?: string
  headerFrom?: string
  recipients?: string[]
  message?: string
  error?: string
  attemptCount?: number
  createdAt: string
}
export type AdminDeliveryQueueItem = {
  id: string
  queueType: "send" | "webhook" | "telegram"
  status: "pending" | "failed" | "delivered" | "canceled"
  attemptCount: number
  maxAttempts: number
  nextAttemptAt?: string
  deliveryState?: "ready" | "backoff" | "in_flight" | "recovery_pending"
  readyForSeconds?: number
  smtpRejectionCount?: number
  inFlight?: boolean
  leaseRemainingSeconds?: number
  retryBlockedReason?: "outcome_unknown" | "payload_missing" | "in_flight"
  /** scheduled 还会自动重试，terminal 不会。通知队列的 scheduled 任务状态是 pending。 */
  retryState?: "scheduled" | "terminal"
  /** send 队列的原始报文是否还在；7 天清理后为 false，重试必然 409。 */
  payloadAvailable?: boolean
  /** 与重试接口守卫一致：failed、报文在、上次不是「结果未知」、且当前无租约。 */
  retryable?: boolean
  /** 与取消接口守卫一致：send 只允许 queued/failed，webhook/telegram 未投递即可；都要求无租约。 */
  cancelable?: boolean
  lastError?: string
  createdAt: string
  updatedAt: string
  deliveredAt?: string
}
export type Contact = { id: string; name: string; email: string; note: string; createdAt: string }
export type MailSignature = {
  id: string
  mailboxId: string
  name: string
  content: string
  isDefault: boolean
  createdAt: string
  updatedAt: string
}
export type SignaturePayload = Pick<MailSignature, "mailboxId" | "name" | "content" | "isDefault">
type MailRuleConditionField =
  "all" | "from" | "to" | "cc" | "subject" | "body" | "attachment" | "size" | "date"
type MailRuleConditionOperator =
  | "contains"
  | "not-contains"
  | "equals"
  | "not-equals"
  | "starts-with"
  | "ends-with"
  | "gt"
  | "gte"
  | "lt"
  | "lte"
  | "before"
  | "after"
  | "on"
export type MailRuleCondition = {
  field?: MailRuleConditionField
  operator?: MailRuleConditionOperator
  value?: string
  matchMode?: "all" | "any"
  conditions?: MailRuleCondition[]
}
export type MailRuleAction = {
  type: "archive" | "trash" | "star" | "mark-read" | "label" | "move" | "forward" | "telegram"
  value?: string
  labelId?: string
}
export type MailRule = {
  id: string
  mailboxId: string
  name: string
  matchMode: "all" | "any"
  conditions: MailRuleCondition[]
  actions: MailRuleAction[]
  applyToExisting: boolean
  stopProcessing: boolean
  // 旧版扁平字段仅为兼容旧规则保留；conditions/actions 存在时以它们为准。
  /** @deprecated 使用 conditions；此字段由服务端派生，仅保留兼容。 */
  fromContains: string
  /** @deprecated 使用 conditions；此字段由服务端派生，仅保留兼容。 */
  subjectContains: string
  /** @deprecated 使用 actions[].type；此字段由服务端派生，仅保留兼容。 */
  action: MailRuleAction["type"]
  enabled: boolean
  createdAt: string
  appliedExistingCount?: number
  appliedExistingFailed?: number
}
export type TelegramSettings = {
  available: boolean
  configured: boolean
  tokenSet: boolean
  botUsername: string
  chatId: string
  enabled: boolean
  lastDeliveredAt?: string
  lastError?: string
}
export type ForwardAddress = {
  id: string
  email: string
  verified: boolean
  expiresAt?: string
  verifiedAt?: string
  createdAt: string
}
export type BlockedSender = {
  id: string
  mailboxId: string
  email: string
  reason: string
  createdAt: string
  // 添加时顺手删掉了同作用域的白名单条目
  removedOpposite?: boolean
}
export type AllowedSender = {
  id: string
  mailboxId: string
  email: string
  reason: string
  createdAt: string
  // 添加时顺手删掉了同作用域的黑名单条目
  removedOpposite?: boolean
}
export type MailStatsSummary = Pick<
  MailStats,
  | "totalMessages"
  | "unreadMessages"
  | "starredMessages"
  | "storageBytes"
  | "quotaBytes"
  | "quotaUsedPct"
>
export type MailStats = {
  totalMessages: number
  unreadMessages: number
  starredMessages: number
  autoSpamCount: number
  attachmentCount: number
  attachmentBytes: number
  storageBytes: number
  quotaBytes: number
  quotaUsedPct: number
  byFolder: { folder: string; role: string; count: number; unread: number; bytes: number }[]
}
export type ExternalImapStorageMode = "local" | "remote"
export type ExternalImapTlsMode = "tls" | "starttls" | "plain"
type ExternalImapAuthMode = "password" | "oauth2"
export type ExternalImapAccount = {
  id: string
  mailboxId: string
  name: string
  host: string
  port: number
  tlsMode: ExternalImapTlsMode
  username: string
  authMode: ExternalImapAuthMode
  oauthProvider?: ExternalImapOAuthProvider
  oauthEmail?: string
  oauthConfigured?: boolean
  storageMode: ExternalImapStorageMode
  syncReadState: boolean
  enabled: boolean
  lastSyncAt?: string
  lastStatus: string
  lastError?: string
  createdAt: string
  updatedAt: string
}
export type ExternalImapAccountPayload = {
  mailboxId: string
  name: string
  host: string
  port: number
  tlsMode: ExternalImapTlsMode
  username: string
  password?: string
  storageMode: ExternalImapStorageMode
  syncReadState: boolean
  enabled: boolean
}
export type ExternalImapOAuthProvider = "gmail" | "outlook"
export type ExternalImapOAuthStartPayload = {
  /** 非空表示重新授权已有账号：只换 token，不动绑定邮箱和本地邮件。 */
  accountId?: string
  mailboxId: string
  name?: string
  email?: string
  storageMode: ExternalImapStorageMode
  syncReadState: boolean
  enabled: boolean
}
// 标准角色之外，后端也会把自定义文件夹名原样作为 role 返回；
// 交集类型保留任意字符串的扩展入口，标准角色仍参与字面量补全。
type ExternalImapFolderCustomRole = string & Record<never, never>
export type ExternalImapFolder = {
  name: string
  displayName?: string
  hidden?: boolean
  role:
    | "Inbox"
    | "Sent"
    | "Drafts"
    | "Archive"
    | "Spam"
    | "Trash"
    | "All"
    | "Imported"
    | ExternalImapFolderCustomRole
  unreadCount: number
  totalCount: number
}
export type ExternalImapSyncRun = {
  id: string
  accountId: string
  folder?: string
  status: string
  imported: number
  skipped: number
  failed: number
  error?: string
  startedAt: string
  finishedAt?: string
}
export type MailTemplate = {
  key: string
  name: string
  subject: string
  bodyText: string
  bodyHtml: string
  updatedAt: string | null
  revision: string
  customized: boolean
}
export type MailboxApplyOptions = {
  enabled: boolean
  domains: Domain[]
  reservedPrefixes?: string[]
}
type MaildirSyncCounts = {
  directoriesChecked: number
  directoriesScanned: number
  filesScanned: number
  imported: number
  backfilled: number
  cleaned: number
  fileErrors: number
}
type MaildirSyncRun = {
  startedAt: string
  finishedAt?: string
  durationMs: number
  status: "running" | "success" | "partial" | "error"
  error?: string
  counts: MaildirSyncCounts
}
export type MaildirSyncHealth = {
  configured: boolean
  enabled: boolean
  root: string
  scanSeconds: number
  workerStarted: boolean
  running: boolean
  currentRun?: MaildirSyncRun
  lastRun?: MaildirSyncRun
  lastError?: string
  nextRunAt?: string
  recentErrors: string[]
  summary: MaildirSyncCounts
}
// 域名证书：与后端 GET/POST /api/admin/domain-certificate 的契约一致。
// 私钥与 DNS Token 服务端不回显，因此这里没有对应的读取字段。
export type DomainCertificateSource = "none" | "manual" | "acme_dns"

// DNS-01 服务商名称，与后端 acmedns 注册表一致。
export type DomainDNSProvider = "cloudflare" | "alidns" | "dnspod"

// ACME 验证方式：http-01 走 80 端口文件，不需要任何 DNS 凭据；dns-01 走服务商 API。
export type DomainACMEChallenge = "http-01" | "dns-01"

export type DomainCertificatePorts = {
  httpPort: number
  httpsPort: number
  http01Available: boolean
  reason: "" | "port_80_required" | "challenge_unreachable"
}

export type DomainCertificateStatus = {
  accessUrl: string
  publicHostname: string
  source: DomainCertificateSource
  certificate: {
    subject: string
    dnsNames: string[]
    notAfter: string
  } | null
  acme: {
    dnsProvider: DomainDNSProvider | ""
    challenge: DomainACMEChallenge
    domain: string
    email: string
    apiTokenConfigured: boolean
    apiTokenHint: string
    autoRenew: boolean
    lastRenewedAt: string
    lastError: string
  }
  secretKeyConfigured: boolean
}

export type DomainCertificatePayload = {
  accessUrl?: string
  publicHostname?: string
  source?: DomainCertificateSource
  certificatePem?: string
  privateKeyPem?: string
  dnsProvider?: DomainDNSProvider
  challenge?: DomainACMEChallenge
  dnsApiToken?: string
  domain?: string
  acmeEmail?: string
  autoRenew?: boolean
}

export type SystemSettings = {
  publicHostname: string
  publicBaseUrl: string
  siteTitle: string
  smtpHost: string
  smtpPort: string
  smtpUsername: string
  smtpPasswordSet: boolean
  smtpPasswordHint: string
  smtpRequireTls: boolean
  maildirRoot: string
  maildirScanSeconds: number
  sessionTtlHours: number
  allowInsecureHttp: boolean
  openRegistration: boolean
  inviteRegistrationEnabled: boolean
  twoFactorEnabled: boolean
  turnstileEnabled: boolean
  turnstileSiteKey: string
  turnstileSecretSet: boolean
  turnstileSecretHint: string
  linuxDoSSOEnabled: boolean
  linuxDoRegistrationEnabled: boolean
  linuxDoClientId: string
  linuxDoClientSecretSet: boolean
  linuxDoClientSecretHint: string
  linuxDoCallbackUrl: string
  linuxDoRegistrationGroupIds: string[]
  catchAllEnabled: boolean
  mailAutoRefresh: boolean
  mailRefreshSeconds: number
  userMailboxApplyEnabled: boolean
  userMailboxDomainIds: string[]
  reservedMailboxPrefixes: string
  externalImapEnabled: boolean
  externalImapSecretSet: boolean
  externalImapSecretHint: string
  externalImapSyncSeconds: number
  externalImapAllowPrivateHosts: boolean
  externalImapGmailClientId: string
  externalImapGmailClientSecretSet: boolean
  externalImapGmailClientSecretHint: string
  externalImapOutlookClientId: string
  externalImapOutlookClientSecretSet: boolean
  externalImapOutlookClientSecretHint: string
  mailTranslateEnabled: boolean
  mailTranslateAuto: boolean
  telegramTranslateEnabled: boolean
  translateProvider: string
  translateAiBaseUrl: string
  translateAiKeySet: boolean
  translateAiKeyHint: string
  translateAiModel: string
  translateAiPrompt: string
  translateAiThinking: "default" | "on" | "off"
  telegramMiniAppEnabled: boolean
  telegramSummaryEnabled: boolean
  summaryAiBaseUrl: string
  summaryAiKeySet: boolean
  summaryAiKeyHint: string
  summaryAiModel: string
  summaryAiThinking: "default" | "on" | "off"
}
// 测试发送时针对「设置页尚未保存」的 SMTP 参数覆盖项。只有超级管理员能用。
export type SmtpTestOverrides = {
  smtpHost?: string
  smtpPort?: string
  smtpUsername?: string
  smtpPassword?: string
  smtpRequireTls?: boolean
}
// 测试翻译时针对「设置页尚未保存」的翻译参数覆盖项。只有超级管理员能用。
export type TranslateTestOverrides = {
  text?: string
  provider?: string
  translateAiBaseUrl?: string
  translateAiKey?: string
  translateAiModel?: string
  translateAiPrompt?: string
  translateAiThinking?: "default" | "on" | "off"
}

export type SystemSettingsPayload = Omit<
  SystemSettings,
  | "smtpPasswordSet"
  | "smtpPasswordHint"
  | "turnstileSecretSet"
  | "turnstileSecretHint"
  | "linuxDoClientSecretSet"
  | "linuxDoClientSecretHint"
  | "linuxDoCallbackUrl"
  | "externalImapSecretSet"
  | "externalImapSecretHint"
  | "externalImapGmailClientSecretSet"
  | "externalImapGmailClientSecretHint"
  | "externalImapOutlookClientSecretSet"
  | "externalImapOutlookClientSecretHint"
  | "translateAiKeySet"
  | "translateAiKeyHint"
  | "summaryAiKeySet"
  | "summaryAiKeyHint"
> & {
  smtpPassword: string
  turnstileSecretKey: string
  linuxDoClientSecret: string
  externalImapSecretKey: string
  externalImapGmailClientSecret: string
  externalImapOutlookClientSecret: string
  translateAiKey: string
  summaryAiKey: string
  clearSecrets?: string[]
}
export type PublicDomain = { id: string; name: string }
export type PublicSettings = {
  openRegistration: boolean
  inviteRegistrationEnabled: boolean
  turnstileEnabled: boolean
  turnstileSiteKey: string
  publicHostname: string
  siteTitle: string
  mailAutoRefresh: boolean
  mailRefreshMs: number
  mailTranslateAuto?: boolean
  maxOutboundMessageBytes?: number
  externalImapEnabled: boolean
  externalImapGmailOAuth: boolean
  externalImapOutlookOAuth: boolean
  linuxDoSSOEnabled: boolean
  linuxDoRegistrationEnabled: boolean
  twoFactorEnabled?: boolean
  telegramMiniAppEnabled?: boolean
  mailboxDomains?: PublicDomain[]
}
export type LoginPayload = {
  email?: string
  password?: string
  turnstileToken?: string
  challengeToken?: string
  twoFactorCode?: string
}
export type LoginResponse = { user?: User; twoFactorRequired?: boolean; challengeToken?: string }
export type RegisterPayload = {
  email: string
  displayName: string
  password: string
  turnstileToken?: string
  domainId?: string
  localPart?: string
  inviteCode?: string
}
export type RegistrationInvite = {
  id: string
  revision: string
  code: string
  maxUses: number
  usedCount: number
  remainingUses: number
  permissionGroupIds: string[]
  permissionGroups: PermissionGroupSummary[]
  unavailableGroupIds?: string[]
  createdByEmail?: string
  createdAt: string
}
export type LinuxDoIdentity = { linked: boolean; username?: string }
type BackupS3Settings = {
  endpoint: string
  region: string
  bucket: string
  prefix: string
  pathStyle: boolean
}
export type BackupDestination = {
  id: string
  name: string
  type: "s3" | "webdav" | "drive"
  disabled: boolean
  credentialsSet: boolean
  sessionTokenSet: boolean
  lastSuccessAt?: string
  keepLast: number
  s3?: BackupS3Settings
  webdav?: { url: string }
  drive?: { folderId: string }
}
export type BackupSchedulePeriod = "daily" | "hourly" | "weekly" | "monthly" | "interval"
export type BackupScheduleUnit = "minutes" | "hours" | "days"
export type BackupSchedule = {
  destinationId: string
  enabled: boolean
  time: string
  timezone: string
  period?: BackupSchedulePeriod
  minute?: number
  weekdays?: number[]
  dayOfMonth?: number
  interval?: number
  unit?: BackupScheduleUnit
  nextRunAt?: string
  lastJobId?: string
  lastErrorCode?: string
}
export type BackupScheduleList = { revision: string; items: BackupSchedule[] }
export type BackupSchedulePayload = {
  revision: string
  destinationsRevision: string
  expectedRecipient: string
  enabled: boolean
  time?: string
  timezone: string
  period?: BackupSchedulePeriod
  minute?: number
  weekdays?: number[]
  dayOfMonth?: number
  interval?: number
  unit?: BackupScheduleUnit
}

export type BackupEncryptionConfiguration = {
  mode: "password" | "key"
  configured: boolean
  passwordSet: boolean
  recipient: string
  revision: string
}

export type BackupArtifact = {
  version: number
  id: string
  sha256: string
  bytes: number
  publishedAt: string
}
export type BackupUploadJob = {
  id: string
  kind?: "upload" | "snapshot" | "restore" | "discover"
  phase?:
    | "queued"
    | "collecting"
    | "encrypting"
    | "uploading"
    | "retaining"
    | "downloading"
    | "decrypting"
    | "discovering"
    | "completed"
  recipient?: string
  summary?: {
    snapshotStarted: string
    snapshotFinished: string
    attempts: number
    messages: number
    drafts: number
    attachments: number
    attachmentsMissing?: number
    attachmentsOrphaned?: number
    unindexed: number
    dkimKeys: number
    externalCachedMessagesOnly: number
    bytesBeforeReport: number
  }
  artifact: BackupArtifact
  status: "queued" | "running" | "succeeded" | "partial" | "failed" | "cancelled" | "interrupted"
  createdAt: string
  startedAt?: string
  completedAt?: string
  destinationNames: string[]
  locations: {
    id: string
    name: string
    type: string
    endpoint: string
    bucket?: string
    prefix?: string
    region?: string
    folderId?: string
  }[]
  results: {
    destination_id: string
    state: string
    attempts: number
    object_key?: string
    error_code?: string
    completed_at?: string
    index_state?: "succeeded" | "failed"
    index_error_code?: string
  }[]
  cancelRequested: boolean
  canResume?: boolean
  resumeCount?: number
  transfers?: Record<string, { phase: string; bytes: number; total: number; cleanupError?: string }>
  resumeAudit?: {
    at: string
    actorId: string
    previousStatus: string
    previousErrorCode?: string
  }[]
  retention?: { destinationId: string; deleted: number; errorCode?: string }[]
  pruned?: Record<string, { state: "pending" | "deleted" | "missing"; at: string; jobId: string }>
  restore?: {
    discoveryEntryId?: string
    sourceJobId: string
    destinationId: string
    ready: boolean
    manifest?: { version: number; scope: string; driver: string; created: string }
  }
  discovery?: { count: number; ready: boolean; sourceFolderId?: string }
  errorCode?: string
}
export type BackupDiscoveryEntry = {
  id: string
  originalDestinationId: string
  objectKey: string
  sha256: string
  bytes: number
  completedAt: string
}
type BackupMaintenancePlan = {
  id: string
  templateSHA256: string
  driver: string
  queueQuarantine: boolean
}
export type BackupMaintenancePlans = { available: boolean; items: BackupMaintenancePlan[] }
export type BackupMaintenanceStatus = {
  version: number
  id: string
  planId: string
  webJob: string
  state: "queued" | "preparing" | "maintaining" | "succeeded" | "failed" | "needsRecovery"
  phase: "queued" | "preparing" | "importing" | "maintenance" | "completed" | "interrupted"
  errorCode?: string
  createdAt: string
  updatedAt: string
  progress?: {
    step:
      | "queued"
      | "checking-source"
      | "copying"
      | "checking-copy"
      | "importing"
      | "preflight"
      | "stopping"
      | "installing"
      | "validating"
      | "committing"
      | "starting"
      | "health-check"
      | "rolling-back"
      | "recovering-original"
      | "completed"
    startedAt: string
  }
}
export type BackupDriveClientConfiguration = {
  source: "environment" | "database" | "none"
  configured: boolean
  editable: boolean
  clientId: string
  clientSecretSet: boolean
  revision: string
  redirectUri: string
}
export type BackupDriveClientPayload = {
  revision: string
  clientId: string
  clientSecret: string
}
export type BackupDiscoveryPage = {
  items: BackupDiscoveryEntry[]
  nextCursor?: string
}
export type BackupDestinationList = {
  encryptionConfigured: boolean
  maxKeepLast: number
  revision: string
  items: BackupDestination[]
}
export type BackupDestinationPayload = {
  revision: string
  name: string
  type: "s3" | "webdav" | "drive"
  disabled: boolean
  s3?: BackupS3Settings & {
    accessKeyId?: string
    secretAccessKey?: string
    sessionToken?: string
    clearSessionToken?: boolean
  }
  webdav?: { url: string; username?: string; password?: string }
  drive?: Record<string, never>
}
export type LinuxDoPendingRegistration = {
  username: string
  displayName: string
  domains: PublicDomain[]
}
export type LinuxDoRegistrationPayload = {
  domainId: string
  localPart: string
  displayName: string
  password: string
  turnstileToken?: string
}

export type SenderLogoPack = {
  dir: string
  source: string
  installed: {
    version: string
    sha256: string
    files: number
    bytes: number
    appliedAt: string
  } | null
  files: number
}
