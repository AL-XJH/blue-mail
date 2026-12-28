const knownErrors: Record<string, string> = {
  "cross-site request rejected": "访问地址与服务器设置不一致，请用管理员设置的访问地址打开",
  backup_encryption_invalid: "备份加密设置无效，请检查密码与加密方式",
  backup_encryption_conflict: "备份加密设置已变化，请关闭窗口重新打开后重试",
  backup_encryption_unavailable: "无法读取或保存备份加密设置，请检查服务器加密配置",
  backup_encryption_current_password_invalid: "当前备份密码错误",
  backup_maintenance_unavailable: "主机覆盖恢复暂不可用，请联系管理员检查维护配置",
  backup_maintenance_conflict: "覆盖恢复计划或请求已变化，请刷新计划后重试",
  backup_maintenance_not_found: "尚未找到此覆盖恢复请求，请保留请求编号并稍后查询",
  backup_resume_unavailable: "此任务无法继续，请检查归档、地点配置和任务状态",
  backup_restore_busy: "其他备份或恢复任务正在执行，请稍后重试",
  backup_restore_configuration_unavailable: "私有恢复工作区不可用或配置已变化",
  backup_restore_source_unavailable: "此备份副本不可恢复，地点配置、收据或保留状态已变化",
  backup_restore_reauthentication_failed: "管理员密码或两步验证码错误",
  backup_drive_authorization_failed: "Google Drive 授权未完成，请重新授权",
  backup_drive_client_invalid: "Google Drive 客户端配置无效，请检查客户端 ID 和密钥",
  backup_drive_client_conflict: "Google Drive 客户端配置已变化，请关闭窗口重新打开后重试",
  backup_drive_client_unavailable: "无法读取或保存 Google Drive 客户端配置，请检查服务器加密设置",
  reauthorization_required: "Google Drive 授权已失效，请重新授权",
  backup_key_unavailable: "备份加密密钥缺失或不匹配，请检查服务器配置",
  backup_destination_invalid: "备份地点配置无效，请检查名称、HTTPS 地址和存储参数",
  backup_credentials_required: "请完整填写凭据；更换地址或密钥对时需重新填写",
  backup_revision_conflict: "备份配置已变化，请关闭弹窗并刷新后重试",
  backup_destination_limit: "备份地点数量或配置总大小已达到上限",
  backup_restore_workspace_limit: "恢复工作区条目过多，请清理 /backups/restore 后重试",
  backup_destination_not_found: "备份地点已不存在，请刷新后重试",
  backup_job_not_found: "该备份任务已不存在，请刷新后重试",
  backup_job_active: "任务仍在排队或执行中，结束后才能删除",
  backup_restore_record_kept: "恢复任务记录不支持手动删除",
  backup_destination_unavailable: "备份地点配置已变化，无法删除其远端副本",
  backup_delete_remote_failed: "远端副本未能确认删除，记录已保留，请稍后重试",
  backup_store_unavailable: "无法读取或保存备份配置，请稍后重试",
  backup_execution_unavailable: "服务端尚未配置可验证的加密归档目录",
  backup_queue_full: "上传队列已满，请稍后重试",
  "resource is a unified collection target; change or disable collection first":
    "请先更换或关闭引用此目标的统一收件设置",
  "collection target must be an active local mailbox without a forwarding alias":
    "请选择启用的站内邮箱，目标不能配置别名转发",
  "collection target cannot be a forwarding alias": "统一收件目标不能设置别名转发",
  "collection source domain must be active": "统一收件所属域尚未启用，请先启用该域",
  "collection target mailbox not found": "未找到所选的统一收件目标邮箱",
  "collection target mailbox must be active": "所选的统一收件目标邮箱已停用，请重新选择",
  "collection target domain must be active": "所选统一收件目标邮箱所在域已停用，请重新选择",
  "collection target owner must be active": "所选统一收件目标邮箱的所属用户已被禁用，请重新选择",
  unauthorized: "登录会话已失效，请重新登录",
  "invalid verification code": "验证码错误",
  forbidden: "无权执行此操作",
  "permission required": "无权执行此操作",
  "external imap is disabled": "外部 IMAP 未启用",
  "invalid oauth state": "授权状态无效或已过期，请重试",
  "missing oauth code": "授权失败",
  "oauth exchange failed": "授权失败",
  "gmail oauth is not configured": "管理员尚未配置 Gmail OAuth，请联系管理员",
  "outlook oauth is not configured": "管理员尚未配置 Outlook OAuth，请联系管理员",
  "oauth provider did not return an email address": "服务商未返回邮箱地址，请确认授权的是邮箱账号",
  "oauth account email does not match requested external email": "授权邮箱与填写的邮箱不一致",
  "delivery queue item is no longer eligible": "队列任务状态已变化，请刷新后重试",
  "delivery outcome unknown; refusing to resend": "投递结果未知，为避免重复投递，服务器已拒绝重发",
  "failed to list folders": "无法读取文件夹，请稍后重试",
  "failed to load remote messages": "无法读取远端邮件，请稍后重试",
  "failed to load remote message": "无法读取远端邮件，请稍后重试",
  "failed to update remote message": "无法更新远端邮件，请稍后重试",
}

// ApiError 构造时已经翻译过，界面再次调用时保留内置操作提示中的公开路径。
const knownMessages = new Set(Object.values(knownErrors))

export function errorMessage(error: unknown, status?: number): string {
  const message = error instanceof Error ? error.message : typeof error === "string" ? error : ""
  if (Object.prototype.hasOwnProperty.call(knownErrors, message)) return knownErrors[message]
  if (knownMessages.has(message)) return message
  // 已经是中文的界面文案（例如服务端直接回的中文字符串）原样展示，
  // 不要再盖成「操作未完成」。以前靠词条表判断，词条表随语言锁定一起删了。
  // 但含汉字不等于面向用户：服务端会把底层错误拼在中文前缀后返回，
  // 例如「连接失败：dial tcp 10.0.0.8:993: i/o timeout」。这类串里混着地址、
  // 证书、协议应答甚至 SQL 细节，不能原样展示给用户。
  if (isUserFacingCJK(message)) return message
  if (status === 401) return "登录会话已失效，请重新登录"
  if (status === 403) return "无权执行此操作"
  if (status === 404) return "请求的内容不存在或无权访问"
  if (status === 409) return "数据已变化，请刷新后重试"
  if (status === 429) return "请求过于频繁，请稍后重试"
  if (status === 414 || status === 431) return "搜索内容过长，请缩短后重试"
  if (status === 400 || status === 422) return "请检查输入内容后重试"
  return "操作未完成，请稍后重试"
}

// 投递失败原因不能套用通用 errorMessage：队列/定时发送里最常见的是对方 MTA 的
// 4xx/5xx 应答（550 收件人不存在、邮箱已满、对方拒收），这正是用户唯一能据此
// 改地址或联系对方的信息，被盖成「操作未完成」等于状态对用户说谎。
// 内部原因逐条翻译；协议层/网络层错误不给原始文本。
const deliveryErrorText: Record<string, string> = {
  "send attempt interrupted": "发送过程被中断，稍后会自动重试",
  "stored message payload is missing": "原始报文已被清理，请重新发送",
  "stored message payload is corrupt": "原始报文已损坏，请重新发送",
  "smtp: no recipient accepted": "所有收件人地址都被邮件服务器拒收",
  "smtp server does not support STARTTLS": "邮件服务器不支持 STARTTLS 加密",
  "invalid scheduled payload": "定时内容已损坏，请重新发送",
  "mailbox not found": "邮箱不存在或已停用",
  "mail send permission revoked": "发信权限已被收回",
  "draft state unavailable": "草稿状态异常，定时发送已跳过",
  "mailbox ownership changed": "邮箱归属已变化，定时发送已取消",
}

export function deliveryErrorMessage(error: unknown): string {
  const raw = (
    error instanceof Error ? error.message : typeof error === "string" ? error : ""
  ).trim()
  if (!raw) return ""
  if (Object.prototype.hasOwnProperty.call(deliveryErrorText, raw)) return deliveryErrorText[raw]
  // 与后端 sendQueueFailureOutcomeUnknown 保持一致。最后一次尝试中断也可能已投递。
  const lower = raw.toLowerCase()
  if (
    lower.includes("delivery outcome unknown") ||
    lower.includes("send attempt interrupted after the last allowed attempt")
  ) {
    return "投递结果未知：服务器可能已经收下，为避免重复投递不会自动重试"
  }
  // 部分投递回执包含地址及远端原始应答，不能退回到通用中文或网络错误分支。
  if (lower.startsWith("recipients deferred:")) {
    return "部分收件人暂未接收，其他收件人可能已收到邮件"
  }
  const firstLine = raw.split(/[\r\n\u2028\u2029]/, 1)[0].trim()
  if (/^[45]\d\d(?:[ -]|$)/.test(firstLine)) {
    if (hasTechnicalDetails(firstLine)) return "邮件服务器返回错误 " + firstLine.slice(0, 3)
    return firstLine.length > 200 ? firstLine.slice(0, 200) + "…" : firstLine
  }
  if (isUserFacingCJK(raw)) return raw
  // 只展示 SMTP 应答本身。多行协议文本、TLS/网络内部错误（dial tcp、EOF）
  // 对用户没有可操作信息，仍回通用提示；但 TLS 证书校验失败单独说明，避免误报成「连不上服务器」。
  if (lower.includes("x509") || lower.includes("tls:")) {
    return "邮件服务器 TLS 证书校验失败，请联系管理员检查本机邮件服务证书"
  }
  return "无法连接邮件服务器，请稍后重试"
}

export class ApiError extends Error {
  // 响应格式不符或请求本身无效时，重试只会让旧的占位列表多停留几秒。
  get retryableQuery() {
    return !(this.status === 0 || (this.status >= 400 && this.status < 500))
  }

  constructor(
    readonly status: number,
    message: unknown,
    readonly retryAfterSeconds?: number
  ) {
    super(errorMessage(message, status))
    this.name = "ApiError"
  }
}

export const REQUEST_TIMEOUT_MESSAGE = "请求超时，请检查后端服务是否正常"

// 超时是请求层面的状态，不是文案：调用方按类型判断，避免改文案/I18N 后静默失效，
// 也避免服务端返回恰好含「超时」字样的业务错误被误判成后端不可达。
export class TimeoutError extends Error {
  constructor(message = REQUEST_TIMEOUT_MESSAGE, options?: ErrorOptions) {
    super(message, options)
    this.name = "TimeoutError"
  }
}

function containsCJK(value: string): boolean {
  for (const char of value) {
    const code = char.codePointAt(0) ?? 0
    if (code >= 0x4e00 && code <= 0x9fff) return true
    if (code >= 0x3400 && code <= 0x4dbf) return true
  }
  return false
}

// 底层错误常见的形态：URL、主机/端口、IP、文件路径，以及协议栈与数据库的
// 固定措辞。命中任意一种就说明不是写给用户看的文案。
const technicalDetailPatterns = [
  /:\/\//,
  /(?:^|[\s（(：,，])\/(?:[^\s/]+\/)+/,
  /\b[A-Za-z]:\\/,
  /\b(?:\d{1,3}\.){3}\d{1,3}\b/,
  /::|\b(?:[\da-f]{1,4}:){7}[\da-f]{1,4}\b/i,
  /[\w.-]:\d{1,5}\b/,
  /\b(?:authorization|cookie|(?:access|refresh)[_-]?token|password|api[_-]?key|client[_-]?secret)\s*[:=]|\bbearer\s+\S/i,
  /[\p{Bidi_Control}\u2028\u2029]/u,
  /\b(?:dial tcp|i\/o timeout|x509|certificate|handshake|connection refused|no such host|context deadline exceeded|syntax error|permission denied|no such file|sqlstate|EOF)\b/i,
]

function hasTechnicalDetails(value: string): boolean {
  for (const char of value) {
    const code = char.codePointAt(0) ?? 0
    if (code < 0x20 || (code >= 0x7f && code <= 0x9f)) return true
  }
  return technicalDetailPatterns.some((pattern) => pattern.test(value))
}

function isUserFacingCJK(value: string): boolean {
  if (!containsCJK(value) || hasTechnicalDetails(value)) return false
  // 冒号后只跟非中文内容，通常是拼接进来的原始错误；界面文案的冒号后面
  // 仍会有中文（例如「……使用：a@b、c@d。请先修改」），不受影响。
  const lastColon = Math.max(value.lastIndexOf("："), value.lastIndexOf(":"))
  if (lastColon >= 0) {
    const tail = value.slice(lastColon + 1).trim()
    if (tail && !containsCJK(tail)) return false
  }
  return true
}
