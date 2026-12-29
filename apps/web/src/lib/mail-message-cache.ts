import {
  isCancelledError,
  notifyManager,
  type InfiniteData,
  type Query,
  type QueryClient,
} from "@tanstack/react-query"
import { MESSAGE_DETAIL_QUERY_KEY, MESSAGE_THREAD_QUERY_KEY } from "./query-cache"
import { isMailRouteId } from "./mail-selection"
import { mailSearchFlags } from "./mail-search"
import { indexedMailQuery, supersedeMailProbes } from "./mail-pagination"
import { ApiError } from "./ui-errors"
import type {
  ExternalImapAccount,
  ListResponse,
  Mailbox,
  MailLabel,
  MailMessage,
  ScheduledSend,
  SendQueueItem,
} from "./api-types"

// React Query 复用未变的页。按不可变的行数组建索引，翻页和刷新后只重建
// 变动的页，旧数组回收时索引也会释放。同一封信仍可能出现在多个缓存页。
type MailRowIndex = {
  positions: Map<string, number>
  // 只有通过完整会话校验的数组才有此字段，普通列表索引不能证明会话归属。
  thread?: { mailboxId: string; threadId: string }
}
const pageRows = new WeakMap<MailMessage[], MailRowIndex>()

function pageContains(items: MailMessage[] | undefined, id: string) {
  return pageMessage(items, id) !== undefined
}

function rowPositions(items: MailMessage[]) {
  const index = pageRows.get(items)
  if (index) return index.positions
  const positions = new Map<string, number>()
  items.forEach((row, i) => {
    if (patchableMailRow(row) && !positions.has(row.id)) positions.set(row.id, i)
  })
  pageRows.set(items, { positions })
  return positions
}

function pageMessage(items: MailMessage[] | undefined, id: string) {
  if (!Array.isArray(items) || !items.length) return undefined
  const index = rowPositions(items).get(id)
  return index === undefined ? undefined : items[index]
}

// 整个账号的失效/移除按 ID 处理。直连写入还要匹配提交时的连接，
// 不让旧请求的回执影响更换连接后复用相同 UID 的邮件。
export type RemoteMailTarget = { id: string; scope: string }
type MailAccount = string | RemoteMailTarget

// 回滚快照查找复用缓存补丁建立的不可变页索引。
export function cachedMailMessage(client: QueryClient, id: string, accountId?: MailAccount) {
  // findAll 对每个前缀都会复制完整缓存并递归匹配键。一次取出查询，先查详情，
  // 未命中再按本地、外部的顺序查页，避免详情命中时也为列表建立行索引。
  const queries = client.getQueryCache().getAll()
  for (const { queryKey, state } of queries) {
    if (queryKey[0] !== MESSAGE_DETAIL_QUERY_KEY || queryKey[1] !== id) continue
    if (!matchesMailAccount(queryKey, accountId)) continue
    const message = state.data as MailMessage | undefined
    if (message?.id === id && patchableMailRow(message)) return message
  }
  for (const prefix of ["messages", "external-messages"] as const) {
    if (accountId && prefix === "messages") continue
    for (const query of queries) {
      if (query.queryKey[0] !== prefix || !matchesMailAccount(query.queryKey, accountId)) continue
      const data = query.state.data as InfiniteData<ListResponse<MailMessage>> | undefined
      if (!Array.isArray(data?.pages)) continue
      for (const page of data.pages) {
        const message = pageMessage(page?.items, id)
        if (message) return message
      }
    }
  }
  return undefined
}

type MailIdentity = Pick<MailMessage, "id" | "mailboxId" | "externalAccountId">
type ThreadMember = MailIdentity & Pick<MailMessage, "threadId">

// select 拒绝整条游标链时，React Query 仍可能带着上一次成功选择的结果，
// 并沿用 forward 元数据。不能当作普通的下一页网络错误继续显示旧列表。
class InvalidMailPagesError extends ApiError {}

// 禁用查询不会清掉缓存，迟到的首载也可能仍然成功。权限收回后，旧结果
// 不能继续驱动右键菜单或通知。邮件列表接口也会用 404 隐藏不可访问的邮箱、文件夹或标签。
export function readableMailData<T>(
  enabled: boolean,
  result: { data?: T; isError: boolean; isFetchNextPageError?: boolean; error?: unknown }
) {
  const { error } = result
  if (
    !enabled ||
    (result.isError &&
      (!result.isFetchNextPageError ||
        error instanceof InvalidMailPagesError ||
        (error instanceof ApiError &&
          (error.status === 401 || error.status === 403 || error.status === 404))))
  )
    return undefined
  return result.data
}

// 共享邮箱关闭附件权限时，后端通过 omitempty 省略 false。只有明确授权才可使用附件。
export function sharedAttachmentsAllowed(
  mailbox: Pick<Mailbox, "access" | "shareAllowsAttachments"> | undefined
) {
  return mailbox?.access !== "read" || mailbox.shareAllowsAttachments === true
}

type ReaderMailbox = Pick<
  Mailbox,
  | "id"
  | "userId"
  | "access"
  | "status"
  | "shareScope"
  | "shareIncludesStarred"
  | "shareAllowsAttachments"
>

// 共享范围收紧后不能沿用旧列表、会话或通知。保留自有邮箱原有的键和失效前缀。
export function mailShareScope(mailbox: ReaderMailbox | undefined, userId: string | undefined) {
  if (mailbox?.access !== "read") return undefined
  return JSON.stringify([
    userId,
    mailbox.id,
    mailbox.shareScope,
    !!mailbox.shareIncludesStarred,
    sharedAttachmentsAllowed(mailbox),
  ])
}

// 本地详情接口与列表视图无关。仅对已确认归属的自有邮箱跨视图复用，保留
// [message, id] 前缀用于失效和排除持久化，外部 UID 仍按账号隔离。
export function mailDetailKey(
  id: string | null,
  view: string,
  externalAccountId: string,
  mailbox: ReaderMailbox | undefined,
  userId: string | undefined,
  externalScope?: string,
  mode?: ExternalImapAccount["storageMode"]
) {
  if (view === "external")
    return [MESSAGE_DETAIL_QUERY_KEY, id, view, externalAccountId, externalScope, mode]
  const scope = mailShareScope(mailbox, userId)
  if (scope) return [MESSAGE_DETAIL_QUERY_KEY, id, view, mailbox?.id, userId, scope]
  const owned = userId && mailbox?.id && mailbox.status === "active" && mailbox.userId === userId
  return [MESSAGE_DETAIL_QUERY_KEY, id, owned ? "owned" : view, mailbox?.id, userId]
}

// 同一个自有邮箱里，后端按 mailbox_id + thread_id 返回整组邮件。
// 共享邮箱仍逐封查询，让服务端重新检查可见文件夹和标签。两种键都保留
// 正文查询前缀，避免进入 sessionStorage，并沿用同步、删除等操作的失效逻辑。
export function mailThreadKey(
  message: ThreadMember | undefined,
  owned: boolean,
  shareScope?: string
) {
  if (shareScope) return [MESSAGE_THREAD_QUERY_KEY, message?.id ?? null, shareScope]
  if (!owned || !message?.mailboxId || !message.threadId || message.externalAccountId) {
    return [MESSAGE_THREAD_QUERY_KEY, message?.id ?? null]
  }
  return [MESSAGE_THREAD_QUERY_KEY, "owned", message.mailboxId, message.threadId]
}

// 会话请求期间可能已切换到同会话的另一封。点击成员会直接触发已读或打开草稿，
// 显示前应核对整组归属、请求来源和当前所读邮件。只在来源变化时允许补查一次。
export function mailThreadForReader<T extends MailMessage>(
  selected: ThreadMember,
  result: { sourceId: string; items: T[] }
) {
  const { sourceId, items } = result
  const hidden = { items: [] as T[], refetch: sourceId !== selected.id }
  if (
    !selected.mailboxId ||
    !selected.threadId ||
    selected.externalAccountId ||
    !Array.isArray(items)
  ) {
    return hidden
  }
  const cached = pageRows.get(items)
  if (cached?.thread) {
    if (
      cached.thread.mailboxId !== selected.mailboxId ||
      cached.thread.threadId !== selected.threadId ||
      !cached.positions.has(sourceId) ||
      !cached.positions.has(selected.id)
    )
      return hidden
    return { items, refetch: false }
  }
  const positions = new Map<string, number>()
  for (const item of items) {
    if (
      !validMailRow(item) ||
      positions.has(item.id) ||
      item.mailboxId !== selected.mailboxId ||
      item.threadId !== selected.threadId ||
      item.externalAccountId
    )
      return hidden
    positions.set(item.id, positions.size)
  }
  if (!positions.has(sourceId) || !positions.has(selected.id)) return hidden
  pageRows.set(items, {
    positions,
    thread: { mailboxId: selected.mailboxId, threadId: selected.threadId },
  })
  return { items, refetch: false }
}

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
function optionalText(value: unknown) {
  return value == null || typeof value === "string"
}

function validAddresses(value: unknown) {
  return value == null || (Array.isArray(value) && value.every((item) => typeof item === "string"))
}

// 未挂载的缓存还没经过 select。建立索引和跨查询写回时，只访问 ID、标签和
// 标志，跳过损坏的行，避免一份旧快照中断其它邮箱的写入或回滚。
function patchableMailRow(row: MailMessage) {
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

// 重试、取消和时间线都按任务 ID 操作，不再传邮箱。包括会话恢复在内，
// 必须在显示任务之前核对归属，避免同一 ID 被多行选中并重复提交。
function checkTaskRows<T extends ScheduledSend | SendQueueItem>(
  page: ListResponse<T>,
  mailboxId: string,
  valid: (row: T) => boolean
) {
  if (!Array.isArray(page?.items)) throw new ApiError(0, "响应内容格式错误")
  const ids = new Set<string>()
  for (const row of page.items) {
    if (
      !mailboxId ||
      row?.mailboxId !== mailboxId ||
      typeof row.id !== "string" ||
      !isMailRouteId(row.id) ||
      ids.has(row.id) ||
      !optionalText(row.subject) ||
      !optionalText(row.error) ||
      !valid(row)
    )
      throw new ApiError(0, "响应内容格式错误")
    ids.add(row.id)
  }
}

export function checkedScheduledSends(page: ListResponse<ScheduledSend>, mailboxId: string) {
  checkTaskRows(
    page,
    mailboxId,
    (row) =>
      ["pending", "sending", "sent", "failed", "canceled", "cancelled"].includes(row.status) &&
      validAddresses(row.to) &&
      optionalText(row.snippet) &&
      optionalText(row.draftId)
  )
  return page
}

export function checkedSendQueue(
  page: ListResponse<SendQueueItem> & { total?: number; activeCount?: number },
  mailboxId: string,
  cursors: readonly string[]
) {
  checkTaskRows(
    page,
    mailboxId,
    (row) =>
      ["queued", "sending", "failed", "delivered", "canceled"].includes(row.status) &&
      typeof row.source === "string" &&
      validAddresses(row.recipients) &&
      optionalText(row.mailFrom) &&
      optionalText(row.headerFrom) &&
      optionalText(row.messageId) &&
      optionalText(row.failureReason) &&
      optionalText(row.lastError) &&
      (row.retryable === undefined || typeof row.retryable === "boolean") &&
      (row.rejectedRecipients == null ||
        (Array.isArray(row.rejectedRecipients) &&
          row.rejectedRecipients.every(
            (rejection) =>
              typeof rejection?.recipient === "string" && optionalText(rejection.reason)
          )))
  )
  if (
    (page.nextCursor !== undefined &&
      (typeof page.nextCursor !== "string" || cursors.includes(page.nextCursor))) ||
    [page.total, page.activeCount].some(
      (count) => count !== undefined && (!Number.isSafeInteger(count) || count < 0)
    )
  )
    throw new ApiError(0, "响应内容格式错误")
  return page
}

function validateMailPage(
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
  pageRows.set(page.items, { positions })
}

export function checkedMailPage(
  page: ListResponse<MailMessage>,
  cursor: string,
  mailbox?: string | ReadonlySet<string>,
  externalAccountId?: string
) {
  if (page?.nextCursor && page.nextCursor === cursor) throw new ApiError(0, "响应内容格式错误")
  validateMailPage(page, mailbox, externalAccountId)
  return page
}

// 列表行可以直接触发已读、星标和批量操作，不能等打开详情后才检查归属。
// 首载、翻页和自动探测共用 loadPage。select 也要检查从会话快照恢复的旧页。
export function checkedMailPages(
  request: (cursor: string, signal: AbortSignal) => Promise<ListResponse<MailMessage>>,
  mailbox?: string | ReadonlySet<string>,
  externalAccountId?: string
) {
  const checked = new WeakSet<ListResponse<MailMessage>>()
  function validate(page: ListResponse<MailMessage>, cursor: unknown, FormatError = ApiError) {
    if (page?.nextCursor && page.nextCursor === cursor) throw new FormatError(0, "响应内容格式错误")
    if (checked.has(page)) return
    validateMailPage(page, mailbox, externalAccountId, FormatError)
    checked.add(page)
  }
  return {
    async loadPage(cursor: string, signal: AbortSignal) {
      const page = await request(cursor, signal)
      validate(page, cursor)
      return page
    },
    nextPageParam(
      last: ListResponse<MailMessage>,
      _pages: unknown,
      _cursor: unknown,
      params: unknown[]
    ) {
      const next = last?.nextCursor
      return next && Array.isArray(params) && !params.includes(next) ? next : undefined
    },
    select(data: InfiniteData<ListResponse<MailMessage>>) {
      const { pages, pageParams } = data
      if (
        !Array.isArray(pages) ||
        !Array.isArray(pageParams) ||
        pages.length !== pageParams.length ||
        !pages.length
      )
        throw new InvalidMailPagesError(0, "响应内容格式错误")
      // 单次 loadPage 只能拒绝自指。恢复缓存、追加和探测重建后还要排除断链与 A → B → A。
      const seen = new Set<string>()
      for (const [index, page] of pages.entries()) {
        const cursor = pageParams[index]
        if (
          typeof cursor !== "string" ||
          cursor !== (index ? pages[index - 1].nextCursor : "") ||
          seen.has(cursor)
        )
          throw new InvalidMailPagesError(0, "响应内容格式错误")
        seen.add(cursor)
        validate(page, cursor, InvalidMailPagesError)
        if (page.nextCursor && seen.has(page.nextCursor))
          throw new InvalidMailPagesError(0, "响应内容格式错误")
      }
      return data
    },
  }
}

// 空正文和纯附件邮件允许省略两个 body 字段，此时服务端返回空摘要。
// 若只拿到非空摘要，不能用它代替原文，也不能让草稿编辑器写回空正文。
export function usableComposeBody(message: Pick<MailMessage, "bodyText" | "bodyHtml" | "snippet">) {
  const { bodyText, bodyHtml, snippet } = message
  if (bodyText != null && typeof bodyText !== "string") return false
  if (bodyHtml != null && typeof bodyHtml !== "string") return false
  return !!bodyText?.trim() || !!bodyHtml?.trim() || snippet === ""
}

// 详细布局右键会同时打开阅读器。回复/转发只复用这个正在显示的详情，
// 不能从其他账号、旧会话或列表摘要拼出引用。刷新失败时也不能回退到旧正文。
export async function activeComposeDetail(
  client: QueryClient,
  readerKey: readonly unknown[],
  row: MailIdentity
) {
  if (readerKey[0] !== "message" || readerKey[1] !== row.id) return
  const account = readerKey[2] === "external" ? readerKey[3] : undefined
  if ((account || "") !== (row.externalAccountId || "")) return
  const query = indexedMailQuery<MailMessage>(client, readerKey)
  if (!query?.isActive()) return
  if (query.state.fetchStatus === "fetching") await query.promise
  const { data, status, fetchStatus, isInvalidated } = query.state
  if (
    status !== "success" ||
    fetchStatus !== "idle" ||
    isInvalidated ||
    !query.isActive() ||
    query.isStale() ||
    !data ||
    !matchesMailDetail(data, row) ||
    !validMailRow(data) ||
    !usableComposeBody(data)
  )
    return
  return data
}

// 直连 IMAP 的消息 ID 只编码文件夹和 UID，两个账号可以有完全相同的 ID。
export function mailMessageKey(id: string, accountId?: MailAccount) {
  if (!accountId) return id
  return typeof accountId === "string"
    ? JSON.stringify([accountId, id])
    : JSON.stringify([accountId.id, accountId.scope, id])
}

// 标签请求失败时只撤销本次变化，并保留并发编辑。
export function rollbackAddedMailLabel(
  labels: MailMessage["labels"] | undefined,
  label: Pick<MailLabel, "id" | "name">
) {
  return (labels || []).filter((item) => item.id !== label.id)
}

export function rollbackRemovedMailLabel(
  labels: MailMessage["labels"] | undefined,
  removed: NonNullable<MailMessage["labels"]>,
  index = labels?.length ?? 0
) {
  const next = [...(labels || [])]
  for (const label of removed) {
    if (
      !next.some(
        (item) =>
          item.id === label.id || item.name.trim().toLowerCase() === label.name.trim().toLowerCase()
      )
    ) {
      next.splice(index++, 0, label)
    }
  }
  return next
}

export function matchesMailAccount(key: readonly unknown[], accountId?: MailAccount) {
  const list = key[0] === "external-messages"
  const detail = key[0] === MESSAGE_DETAIL_QUERY_KEY && key[2] === "external"
  // 本地和导入副本共用消息 ID，直连 UID 属于独立的命名空间。
  if (!accountId) return !(list && key[6] === "remote") && !(detail && key[5] === "remote")
  if (!list && !detail) return false
  const id = list ? key[1] : key[3]
  if (typeof accountId === "string") return id === accountId
  return id === accountId.id && (list ? key[7] : key[4]) === accountId.scope
}

// 删除成功后即使列表重取失败，也不能从旧账号列表或迟到的正文请求恢复已删除的数据。
export function removeCachedExternalAccount(client: QueryClient, id: string) {
  if (!id) return
  notifyManager.batch(() => {
    for (const key of [["mail-external-accounts"], ["external-imap-accounts"]]) {
      void client.cancelQueries({ queryKey: key, exact: true })
      client.setQueryData<ListResponse<ExternalImapAccount>>(key, (current) => {
        if (!current?.items?.some((item) => item.id === id)) return undefined
        const items = current.items.filter((item) => item.id !== id)
        return { ...current, items }
      })
    }
    client.removeQueries({
      predicate: ({ queryKey: key }) =>
        matchesMailAccount(key, id) ||
        ((key[0] === "mail-external-folders" || key[0] === "external-imap-folder-settings") &&
          key[1] === id),
    })
  })
}

// updater 返回原引用表示不变。React Query 只有收到 undefined 才会跳过写入，
// 原样写回也会触发通知并把无关搜索结果的更新时间推到现在。
export function patchMailCache(
  client: QueryClient,
  update: (message: MailMessage, query: Query) => MailMessage,
  id?: string,
  onlyQuery?: Query,
  accountId?: MailAccount
) {
  const cache = client.getQueryCache()
  // 迟到响应只处理原来的查询。登出或缓存回收后不能把旧结果写入同名新查询。
  if (onlyQuery && cache.get(onlyQuery.queryHash) !== onlyQuery) return
  const queries = onlyQuery ? [onlyQuery] : cache.getAll()
  notifyManager.batch(() => {
    for (const query of queries) {
      const { queryKey, state } = query
      if (!matchesMailAccount(queryKey, accountId)) continue
      // 写回会把 error 重置成 success，不能让已被拒绝的旧正文重新显示。
      const nextPageFailed =
        (queryKey[0] === "messages" || queryKey[0] === "external-messages") &&
        state.status === "error" &&
        state.fetchMeta?.fetchMore?.direction === "forward"
      if (!state.data || (state.status !== "success" && !nextPageFailed)) continue
      // 局部补丁没有重新校验整封正文或整页成员。保留原更新时间及已有的失效标记，
      // 否则某次星标/已读操作会让刚失效的搜索、标签、文件夹缓存再次变成新鲜数据。
      const patch = (next: unknown) => {
        // 翻页失败时保留错误和游标。已失效的查询也只更新数据，因为
        // setQueryData 会保存一份清除了失效标记的取消快照，切走后可能恢复它。
        if (nextPageFailed || state.isInvalidated) {
          query.setState({ data: next, dataUpdateCount: state.dataUpdateCount + 1 })
          return
        }
        client.setQueryData(queryKey, next, { updatedAt: state.dataUpdatedAt })
      }
      if (queryKey[0] === "message") {
        const message = state.data as MailMessage
        if (id !== undefined && (queryKey[1] !== id || message.id !== id)) continue
        if (!patchableMailRow(message)) continue
        const next = update(message, query)
        if (next !== message) patch(next)
        continue
      }
      const patchItems = (rows: MailMessage[], thread = false) => {
        if (!Array.isArray(rows)) return
        if (id !== undefined) {
          const positions = rowPositions(rows)
          const index = positions.get(id)
          if (index === undefined) return
          // 只有完整且唯一的索引可以直接定位。损坏的缓存可能有重复 ID，仍逐行处理。
          if (positions.size === rows.length) {
            const next = update(rows[index], query)
            if (next === rows[index]) return
            const items = rows.slice()
            items[index] = next
            return items
          }
        }
        if (thread && rows.some((item) => !item?.id)) return
        let items: MailMessage[] | undefined
        rows.forEach((message, index) => {
          if ((id !== undefined && message?.id !== id) || !patchableMailRow(message)) return
          const next = update(message, query)
          if (message === next) return
          items ??= rows.slice()
          items[index] = next
        })
        return items
      }
      // 会话是单个已排序的摘要数组。保留来源 ID，供跨邮件复用时校验。
      if (queryKey[0] === MESSAGE_THREAD_QUERY_KEY) {
        const current = state.data as ListResponse<MailMessage>
        const items = patchItems(current.items, true)
        if (items) patch({ ...current, items })
        continue
      }
      if (queryKey[0] !== "messages" && queryKey[0] !== "external-messages") continue
      const current = state.data as InfiniteData<ListResponse<MailMessage>>
      let pages: typeof current.pages | undefined
      if (!Array.isArray(current.pages)) continue
      current.pages.forEach((page, pageIndex) => {
        const items = patchItems(page?.items)
        if (!items) return
        pages ??= current.pages.slice()
        pages[pageIndex] = { ...page, items }
      })
      if (pages) patch({ ...current, pages })
    }
  })
}

// 详情可能比列表更旧，且请求期间还会打开新详情。只撤销本轮改过的查询和字段，
// 不把某一份详情的旧值传播给其他缓存。确认过的写入由 reconcileMailFlag 统一校正。
export function applyOptimisticMailFlag(
  client: QueryClient,
  id: string,
  field: "isRead" | "isStarred",
  value: boolean,
  snapshots: WeakMap<object, boolean>,
  accountId?: MailAccount
) {
  patchMailCache(
    client,
    (row, query) => {
      if (row[field] === value) return row
      if (!snapshots.has(query)) snapshots.set(query, row[field])
      return { ...row, [field]: value }
    },
    id,
    undefined,
    accountId
  )
  return () => {
    patchMailCache(
      client,
      (row, query) => {
        const original = snapshots.get(query)
        if (original === undefined || row[field] !== value || original === value) return row
        return { ...row, [field]: original }
      },
      id,
      undefined,
      accountId
    )
  }
}

// 列表和详情可能处于不同的刷新阶段。失败时只回滚本次实际改动的查询，
// 保留原有标签、并发修改和登出后重建的同名查询。
export function addCachedMailLabel(client: QueryClient, id: string, label: MailLabel) {
  const name = label.name.trim().toLowerCase()
  const touched = new WeakSet<Query>()
  patchMailCache(
    client,
    (message, query) => {
      const labels = message.labels || []
      if (labels.some((item) => item.id === label.id || item.name.trim().toLowerCase() === name)) {
        return message
      }
      touched.add(query)
      return { ...message, labels: [...labels, label] }
    },
    id
  )
  return () => {
    patchMailCache(
      client,
      (message, query) => {
        if (!touched.has(query) || !message.labels?.includes(label)) return message
        return { ...message, labels: rollbackAddedMailLabel(message.labels, label) }
      },
      id
    )
  }
}

export function removeCachedMailLabel(client: QueryClient, labelId: string, messageId?: string) {
  const touched = new WeakMap<Query, Map<string, { label: MailLabel; index: number }>>()
  let changed = false
  patchMailCache(
    client,
    (message, query) => {
      const labels = message.labels
      if (!labels) return message
      const index = labels.findIndex((label) => label.id === labelId)
      if (index < 0) return message
      let rows = touched.get(query)
      if (!rows) {
        rows = new Map()
        touched.set(query, rows)
      }
      rows.set(message.id, { label: labels[index], index })
      changed = true
      return { ...message, labels: labels.filter((label) => label.id !== labelId) }
    },
    messageId
  )
  if (!changed) return
  return () => {
    patchMailCache(
      client,
      (message, query) => {
        const removed = touched.get(query)?.get(message.id)
        if (!removed) return message
        const labels = rollbackRemovedMailLabel(message.labels, [removed.label], removed.index)
        return labels.length === (message.labels?.length ?? 0) ? message : { ...message, labels }
      },
      messageId
    )
  }
}

// 取消首载会让没有缓存的观察者停在 pending/idle，点开未读信时尤其容易
// 与自动标记已读撞车。只中止会覆盖现有行的后台刷新，保留首载和翻页。
export function cancelMailRefreshes(client: QueryClient, id?: string, accountId?: MailAccount) {
  return client.cancelQueries({
    predicate: ({ queryKey, state }) => {
      if (!matchesMailAccount(queryKey, accountId)) return false
      // 失效后的重查可能正在校正另一封信的筛选归属或总数。取消后即使本次
      // 写入成功，也未必会重查同一筛选。保留请求，迟到的标志由确认逻辑校正。
      if (state.isInvalidated) return false
      if (state.fetchStatus === "idle" || !state.data || state.fetchMeta?.fetchMore) return false
      if (queryKey[0] === "message") return id === undefined || queryKey[1] === id
      if (queryKey[0] !== "messages" && queryKey[0] !== "external-messages") return false
      const data = state.data as InfiniteData<ListResponse<MailMessage>>
      return (
        id === undefined ||
        (Array.isArray(data.pages) && data.pages.some((page) => pageContains(page?.items, id)))
      )
    },
  })
}

// 首载和翻页会保留在途请求。每个旧响应抵达后只修正它自己的缓存，
// 避免等待慢列表期间正文回退，或慢列表完成时覆盖其他查询拿到的更新状态。
export async function reconcileMailFlag(
  client: QueryClient,
  id: string,
  field: "isRead" | "isStarred",
  value: boolean,
  isCurrent: () => boolean,
  accountId?: MailAccount
) {
  if (!isCurrent()) return
  supersedeMailProbes(client, (key) => matchesMailAccount(key, accountId))
  const update = (row: MailMessage) => (row[field] === value ? row : { ...row, [field]: value })
  patchMailCache(client, update, id, undefined, accountId)
  const pending = client.getQueryCache().findAll({
    fetchStatus: "fetching",
    predicate: ({ queryKey: key }) =>
      matchesMailAccount(key, accountId) &&
      ((key[0] === "message" && key[1] === id) ||
        key[0] === MESSAGE_THREAD_QUERY_KEY ||
        key[0] === "messages" ||
        key[0] === "external-messages"),
  })
  await Promise.all(
    pending.map((query) =>
      query.promise?.then(
        () => {
          if (isCurrent()) patchMailCache(client, update, id, query, accountId)
        },
        (error: unknown) => {
          // 中止重查时恢复的失效快照可能早于本次写入。只补已确认字段，
          // 保留失效标记，失败的查询和同名新查询仍由 patchMailCache 跳过。
          if (isCancelledError(error) && query.state.isInvalidated && isCurrent()) {
            patchMailCache(client, update, id, query, accountId)
          }
        }
      )
    )
  )
}

// 无限列表失效后会串行重查所有缓存页。只重建到可见页，后面的页按新游标取。
// 仅处理明确提供页码的列表。若有多个观察者，不能凭其中一个的页码裁掉其他人的页。
function trimMailPages(query: Query) {
  if (query.queryKey[0] !== "messages" && query.queryKey[0] !== "external-messages") return
  const index = query.meta?.mailPageIndex
  if (typeof index !== "number" || !Number.isSafeInteger(index) || index < 0) return
  const observers = query.getObserversCount()
  if (observers > 1 || query.state.fetchStatus !== "idle") return
  const keep = observers ? index + 1 : 1
  const data = query.state.data as InfiniteData<ListResponse<MailMessage>> | undefined
  if (!Array.isArray(data?.pages) || !Array.isArray(data.pageParams) || data.pages.length <= keep)
    return
  // setQueryData 会清除错误状态。重查成功之前仍须隐藏已被拒绝的列表。
  query.setState({
    data: { ...data, pages: data.pages.slice(0, keep), pageParams: data.pageParams.slice(0, keep) },
  })
}

// 空缓存首载时 invalidateQueries 会复用旧请求，旧页落地还会清除过期标记。
// 非活跃查询也可能正在刷新，必须先取消旧请求，再同批重启活跃查询。
export function invalidateMailQueries(
  client: QueryClient,
  matches: (key: readonly unknown[]) => boolean
) {
  const predicate = (query: Query) => matches(query.queryKey)
  return notifyManager.batch(() => {
    // 取消、裁页和标记失效共用一次筛选。取消会同步恢复旧页，必须先于裁页。
    const targets = client.getQueryCache().findAll({ predicate })
    for (const query of targets) {
      if (query.state.fetchStatus !== "idle") void query.cancel({ revert: true })
      trimMailPages(query)
      query.invalidate()
    }
    if (!targets.some((query) => query.getObserversCount())) return Promise.resolve()
    return client.refetchQueries({ type: "active", predicate })
  })
}

export const ALL_MAILBOXES_ID = "__all_mailboxes__"

// 标签操作会改变聚合标签和计数。首载时仅 invalidate 会复用写入前的旧请求，
// 使刚修改的标签在列表、详情或会话中又变回去。创建和排序只影响侧栏。
export function refreshMailLabels(
  client: QueryClient,
  change: { messageId: string; mailboxId?: string } | { mailboxId: string; sidebarOnly?: boolean }
) {
  return invalidateMailQueries(client, (key) => {
    if (key[0] === "labels-all") return true
    if (key[0] === "labels") return !change.mailboxId || key[1] === change.mailboxId
    if ("sidebarOnly" in change && change.sidebarOnly) return false
    if (!matchesMailAccount(key)) return false
    if (key[0] === MESSAGE_DETAIL_QUERY_KEY) {
      return !("messageId" in change) || key[1] === change.messageId
    }
    if (key[0] === MESSAGE_THREAD_QUERY_KEY) {
      // 会话可能从另一封成员邮件打开。逐封查询的键无法判断会话归属。
      return key[1] !== "owned" || !change.mailboxId || key[2] === change.mailboxId
    }
    if (key[0] === "external-messages") return true
    return (
      key[0] === "messages" &&
      (!change.mailboxId || key[1] === change.mailboxId || key[1] === ALL_MAILBOXES_ID)
    )
  })
}

// 草稿保存可能与草稿箱、侧栏首载并发。按提交时的邮箱刷新，切换发件人后也要
// 校正原邮箱和聚合视图。新建回复会增加原邮件的 threadCount，后续编辑只改变会话摘要。
export function refreshSavedDraft(
  client: QueryClient,
  mailboxId: string,
  draftId: string,
  thread?: { id?: string; newReply: boolean }
) {
  return invalidateMailQueries(client, (key) => {
    if (key[0] === "messages") {
      if (key[1] !== mailboxId && key[1] !== ALL_MAILBOXES_ID) return false
      return (
        thread?.newReply || key[2] !== "folder" || String(key[3]).trim().toLowerCase() === "drafts"
      )
    }
    if (key[0] === MESSAGE_THREAD_QUERY_KEY) {
      if (key[1] !== "owned") return key[1] === draftId
      return key[2] === mailboxId && (!thread?.id || key[3] === thread.id)
    }
    if (key[0] === MESSAGE_DETAIL_QUERY_KEY) return key[1] === draftId
    if (key[0] === "folders-all") return true
    return (key[0] === "folders" || key[0] === "mail-stats") && key[1] === mailboxId
  })
}

// 分别发送部分成功、回执丢失时也可能已写入已发送邮件和投递队列。
// 本地收件人还可能属于另一个自有邮箱，聚合计数和会话也要一起更新。
const deliveryQueries = new Set([
  "messages",
  "folders",
  "folders-all",
  "mail-stats",
  "labels",
  "labels-all",
  "send-queue",
  MESSAGE_THREAD_QUERY_KEY,
])

export function refreshMailDelivery(client: QueryClient) {
  return invalidateMailQueries(client, (key) => deliveryQueries.has(String(key[0])))
}

const mailListQueries = new Set([
  "messages",
  "external-messages",
  "mail-external-folders",
  "folders",
  "folders-all",
  "mail-stats",
  "labels",
  "labels-all",
  MESSAGE_THREAD_QUERY_KEY,
])

function isMailSyncQuery(key: readonly unknown[]) {
  return (
    mailListQueries.has(String(key[0])) ||
    key[0] === MESSAGE_DETAIL_QUERY_KEY ||
    key[0] === "mail-notifications"
  )
}

// 首次握手时已经取得的数据和已发出的请求可能早于订阅，仍需补刷。
export function hasMailSyncSnapshot(client: QueryClient) {
  return client
    .getQueryCache()
    .getAll()
    .some(
      ({ queryKey, state }) =>
        isMailSyncQuery(queryKey) && (state.data !== undefined || state.fetchStatus !== "idle")
    )
}

// 同步事件和手动刷新都可能发生在列表、正文或聚合侧栏首载期间。
// 同步不影响账号配置与投递任务，这些只在显式刷新时重新加载。
export function refreshSyncedMail(client: QueryClient, manual = false) {
  return invalidateMailQueries(client, (key) => {
    if (isMailSyncQuery(key)) return true
    return (
      manual &&
      (key[0] === "mail-external-accounts" ||
        key[0] === "scheduled-sends" ||
        key[0] === "send-queue")
    )
  })
}

// 单封移动或删除只写本地邮件或导入副本。回执不确定时不传邮箱，保留完整核对。
export function refreshRemovedMail(client: QueryClient, id: string, mailboxId?: string) {
  return invalidateMailQueries(client, (key) => {
    if (!matchesMailAccount(key) || !matchesRefreshMailbox(key, mailboxId)) return false
    if (key[0] === MESSAGE_DETAIL_QUERY_KEY) return key[1] === id
    return mailListQueries.has(String(key[0])) || key[0] === "scheduled-sends"
  })
}

// 整箱处理没有逐封 ID，可能改变任一缓存页、会话或尚在首载的详情。
// 勾选操作和当前页已读只重取提交过的详情。超时或部分失败时也可能已有写入。
export function refreshMailBatch(
  client: QueryClient,
  action: "read" | "star" | "clear" | "bulk",
  ids?: ReadonlySet<string>,
  mailboxId?: string
) {
  return invalidateMailQueries(client, (key) => {
    if (!matchesMailAccount(key)) return false
    if (key[0] === MESSAGE_DETAIL_QUERY_KEY) {
      if (ids) return ids.has(String(key[1]))
      // 整箱已读没有逐封 ID。仅明确归属其他自有邮箱的详情可以跳过。
      if (action === "read" && mailboxId && key[2] === "owned" && key[3])
        return key[3] === mailboxId
      return true
    }
    // 标志不改变标签成员和投递任务。只有已读会影响文件夹未读数。
    if (action === "read" || action === "star") {
      if (!matchesRefreshMailbox(key, mailboxId)) return false
      return (
        key[0] === "messages" ||
        key[0] === "external-messages" ||
        key[0] === MESSAGE_THREAD_QUERY_KEY ||
        key[0] === "mail-stats" ||
        (action === "read" &&
          (key[0] === "folders" || key[0] === "folders-all" || key[0] === "mail-external-folders"))
      )
    }
    return (
      mailListQueries.has(String(key[0])) ||
      key[0] === "mail-external-accounts" ||
      key[0] === "scheduled-sends" ||
      key[0] === "send-queue"
    )
  })
}

// 导入模式与本地列表共用邮件 ID 和写队列，只有直连模式按账号隔离 UID。
// 账号元数据还没到时不要猜测存储模式或已读同步权限。
export function mailReadTarget(
  external: boolean,
  account?: Pick<ExternalImapAccount, "id" | "storageMode" | "syncReadState">
): { accountId?: string; folderAccountId?: string } | null {
  if (!external) return {}
  if (!account?.id) return null
  if (account.storageMode === "local") return { folderAccountId: account.id }
  return account.syncReadState ? { accountId: account.id, folderAccountId: account.id } : null
}

// 查询键不可变。一次分词同时记录两个标志，查询回收后不保留用户的搜索词。
const searchFlags = new WeakMap<readonly unknown[], ReturnType<typeof mailSearchFlags>>()

// 本地和导入副本支持结构化 q，直连 IMAP 只按普通文本搜索。
// 未命中的行也可能刚刚变成匹配项，必须根据查询条件判断是否重取。
export function mailListUsesFlag(key: readonly unknown[], flag: "read" | "starred") {
  const filter = flag === "read" ? "unread" : "starred"
  const local = key[0] === "messages"
  if (!local && key[0] !== "external-messages") return false
  if (key[local ? 7 : 5] === filter) return true
  if (local && flag === "starred" && key[2] === "starred") return true
  if (!local && key[6] === "remote") return false
  const term = key[local ? 5 : 3]
  if (typeof term !== "string" || !term.includes(":")) return false
  let flags = searchFlags.get(key)
  if (!flags) {
    flags = mailSearchFlags(term)
    searchFlags.set(key, flags)
  }
  return flags[flag]
}

// 本地写入只影响原邮箱及聚合视图。外部导入列表的键只有账号 ID，
// 仍按原来的命名空间处理；直连写入继续用账号和连接指纹隔离。
function matchesRefreshMailbox(key: readonly unknown[], mailboxId?: string) {
  if (!mailboxId) return true
  if (key[0] === "messages") return key[1] === mailboxId || key[1] === ALL_MAILBOXES_ID
  if (key[0] === MESSAGE_THREAD_QUERY_KEY && key[1] === "owned" && key.length === 4)
    return key[2] === mailboxId
  if (
    key[0] === "folders" ||
    key[0] === "mail-stats" ||
    key[0] === "labels" ||
    key[0] === "scheduled-sends"
  )
    return key[1] === mailboxId || !key[1]
  return true
}

// 标记已读后只改行标志会留下错误的总数和空页。只重取依赖已读状态的列表和计数。
export async function confirmMailRead(
  client: QueryClient,
  id: string,
  read: boolean,
  isCurrent: () => boolean,
  accountId?: MailAccount,
  folderAccountId = typeof accountId === "string" ? accountId : accountId?.id,
  mailboxId?: string
) {
  if (!isCurrent()) return
  // 保留本次写入版本，直到慢请求完成校正。
  const reconciliation = reconcileMailFlag(client, id, "isRead", read, isCurrent, accountId)
  const refresh = invalidateMailQueries(client, (key) => {
    if (key[0] === "mail-external-folders")
      return (
        !!folderAccountId &&
        key[1] === folderAccountId &&
        (typeof accountId !== "object" || key[2] === accountId.scope)
      )
    if (!matchesMailAccount(key, accountId)) return false
    if (!matchesRefreshMailbox(key, mailboxId)) return false
    if (mailListUsesFlag(key, "read")) return true
    return key[0] === "folders" || key[0] === "folders-all" || key[0] === "mail-stats"
  })
  await Promise.all([reconciliation, refresh])
}

// 星标列表、筛选和依赖星标的搜索都需要重算分页和总数。
export async function confirmMailStar(
  client: QueryClient,
  id: string,
  starred: boolean,
  isCurrent: () => boolean,
  accountId?: MailAccount,
  mailboxId?: string
) {
  if (!isCurrent()) return
  const reconciliation = reconcileMailFlag(client, id, "isStarred", starred, isCurrent, accountId)
  const refresh = invalidateMailQueries(client, (key) => {
    if (!matchesMailAccount(key, accountId)) return false
    if (!matchesRefreshMailbox(key, mailboxId)) return false
    return mailListUsesFlag(key, "starred") || key[0] === "mail-stats"
  })
  await Promise.all([reconciliation, refresh])
}
