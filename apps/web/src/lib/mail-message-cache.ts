import {
  isCancelledError,
  notifyManager,
  type InfiniteData,
  type Query,
  type QueryClient,
} from "@tanstack/react-query"
import { confirmMailProbeFlag } from "./mail-pagination"
import { isMailRouteId } from "./mail-selection"
import { MESSAGE_DETAIL_QUERY_KEY, MESSAGE_THREAD_QUERY_KEY } from "./query-cache"
import type {
  ExternalImapAccount,
  ListResponse,
  Mailbox,
  MailLabel,
  MailMessage,
} from "./api-types"

// React Query 复用未变的页。按不可变的行数组建索引，翻页和刷新后只重建
// 变动的页，旧数组回收时索引也会释放。同一封信仍可能出现在多个缓存页。
const pageRows = new WeakMap<MailMessage[], Map<string, MailMessage>>()

function pageContains(items: MailMessage[] | undefined, id: string) {
  return pageMessage(items, id) !== undefined
}

function pageMessage(items: MailMessage[] | undefined, id: string) {
  if (!items?.length) return undefined
  let rows = pageRows.get(items)
  if (!rows) {
    rows = new Map()
    for (const row of items) if (row && !rows.has(row.id)) rows.set(row.id, row)
    pageRows.set(items, rows)
  }
  return rows.get(id)
}

// 回滚快照查找复用缓存补丁建立的不可变页索引。
export function cachedMailMessage(client: QueryClient, id: string, accountId?: string) {
  // findAll 对每个前缀都会复制完整缓存并递归匹配键。一次取出查询，先查详情，
  // 未命中再按本地、外部的顺序查页，避免详情命中时也为列表建立行索引。
  const queries = client.getQueryCache().getAll()
  for (const { queryKey, state } of queries) {
    if (queryKey[0] !== MESSAGE_DETAIL_QUERY_KEY || queryKey[1] !== id) continue
    if (!matchesMailAccount(queryKey, accountId)) continue
    const message = state.data as MailMessage | undefined
    if (message?.id === id) return message
  }
  for (const prefix of ["messages", "external-messages"] as const) {
    if (accountId && prefix === "messages") continue
    for (const query of queries) {
      if (query.queryKey[0] !== prefix || !matchesMailAccount(query.queryKey, accountId)) continue
      const data = query.state.data as InfiniteData<ListResponse<MailMessage>> | undefined
      for (const page of data?.pages || []) {
        const message = pageMessage(page.items, id)
        if (message) return message
      }
    }
  }
  return undefined
}

type MailIdentity = Pick<MailMessage, "id" | "mailboxId" | "externalAccountId">
type ThreadMember = MailIdentity & Pick<MailMessage, "threadId">

// 禁用查询不会清掉缓存，迟到的首载也可能仍然成功。权限收回后，旧结果
// 不能继续驱动阅读器自动已读、右键菜单或通知。翻页失败仍可使用已有页。
export function readableMailData<T>(
  enabled: boolean,
  result: { data?: T; isError: boolean; isFetchNextPageError?: boolean }
) {
  if (!enabled || (result.isError && !result.isFetchNextPageError)) return undefined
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
  userId: string | undefined
) {
  if (view === "external") return [MESSAGE_DETAIL_QUERY_KEY, id, view, externalAccountId]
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
export function mailThreadForReader<T extends ThreadMember>(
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
  const ids = new Set<string>()
  for (const item of items) {
    if (
      typeof item?.id !== "string" ||
      !isMailRouteId(item.id) ||
      ids.has(item.id) ||
      item.mailboxId !== selected.mailboxId ||
      item.threadId !== selected.threadId ||
      item.externalAccountId
    )
      return hidden
    ids.add(item.id)
  }
  if (!ids.has(sourceId) || !ids.has(selected.id)) return hidden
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

// 列表行可直接触发已读、删除和打开草稿。整页核对后再交给分页缓存，
// 不能跳过异常行后继续沿用原游标和勾选范围。聚合视图仍需每封邮件有归属。
type MailListRow = MailIdentity &
  Pick<MailMessage, "folder" | "from" | "subject" | "isRead" | "isStarred">

export function checkedMailPage<T extends ListResponse<MailListRow>>(
  page: T,
  cursor: string,
  mailboxId?: string,
  externalAccountId?: string
) {
  if (
    !Array.isArray(page?.items) ||
    (page.nextCursor !== undefined && typeof page.nextCursor !== "string") ||
    (cursor && page.nextCursor === cursor)
  ) {
    throw new Error("无法确认邮件分页，请刷新后重试。")
  }
  const ids = new Set<string>()
  for (const row of page.items) {
    if (
      !row ||
      !matchesMailDetail(row, { id: row.id, mailboxId, externalAccountId }) ||
      ids.has(row.id) ||
      typeof row.folder !== "string" ||
      !row.folder.trim() ||
      typeof row.from !== "string" ||
      typeof row.subject !== "string" ||
      typeof row.isRead !== "boolean" ||
      typeof row.isStarred !== "boolean"
    ) {
      throw new Error("无法确认邮件列表内容，请刷新后重试。")
    }
    ids.add(row.id)
  }
  return page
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
  const query = client.getQueryCache().find<MailMessage>({ queryKey: readerKey, exact: true })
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
    !usableComposeBody(data)
  )
    return
  return data
}

// 直连 IMAP 的消息 ID 只编码文件夹和 UID，两个账号可以有完全相同的 ID。
export function mailMessageKey(id: string, accountId?: string) {
  return accountId ? JSON.stringify([accountId, id]) : id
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

export function matchesMailAccount(key: readonly unknown[], accountId?: string) {
  if (!accountId) return true
  return key[0] === "external-messages"
    ? key[1] === accountId
    : key[0] === "message" && key[2] === "external" && key[3] === accountId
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
  accountId?: string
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
        // 翻页失败时已加载的页仍可操作。保留错误和游标，让重试和整链校验继续生效。
        // setQueryData 会把清除失效标记后的状态设为取消时的恢复点。切走视图
        // 中止重查时会漏刷成员和总数，故保留重查前的失效快照。
        if (nextPageFailed || (state.isInvalidated && state.fetchStatus !== "idle")) {
          query.setState({ data: next, dataUpdateCount: state.dataUpdateCount + 1 })
          return
        }
        client.setQueryData(queryKey, next, { updatedAt: state.dataUpdatedAt })
        if (state.isInvalidated) query.invalidate()
      }
      if (queryKey[0] === "message") {
        const message = state.data as MailMessage
        if (id !== undefined && (queryKey[1] !== id || message.id !== id)) continue
        const next = update(message, query)
        if (next !== message) patch(next)
        continue
      }
      // 会话缓存是单个可见成员数组，沿用每份查询独立的乐观更新和回滚。
      // 不取消进行中的会话查询：它可能正在为另一封邮件补查缺失的成员。
      if (queryKey[0] === MESSAGE_THREAD_QUERY_KEY && id !== undefined) {
        const thread = state.data as { sourceId: string; items: MailMessage[] }
        if (!thread.sourceId || !Array.isArray(thread.items)) continue
        const row = pageMessage(thread.items, id)
        if (!row || row.externalAccountId) continue
        const next = update(row, query)
        if (next !== row) {
          const items = thread.items.slice()
          items[items.indexOf(row)] = next
          patch({ ...thread, items })
        }
        continue
      }
      if (queryKey[0] !== "messages" && queryKey[0] !== "external-messages") continue
      const current = state.data as InfiniteData<ListResponse<MailMessage>>
      let pages: typeof current.pages | undefined
      current.pages?.forEach((page, pageIndex) => {
        if (id !== undefined && !pageContains(page.items, id)) return
        let items: MailMessage[] | undefined
        page.items?.forEach((message, index) => {
          if (id !== undefined && message.id !== id) return
          const next = update(message, query)
          if (message === next) return
          items ??= page.items.slice()
          items[index] = next
        })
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
  accountId?: string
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
export function cancelMailRefreshes(client: QueryClient, id?: string, accountId?: string) {
  return client.cancelQueries({
    predicate: ({ queryKey, state }) => {
      if (!matchesMailAccount(queryKey, accountId)) return false
      // 失效后重查还负责重建成员和总数。例如未读列表重查时给另一行加星，
      // 星标确认不会再刷新未读列表。保留该请求，回执由 reconcileMailFlag 校正。
      if (
        state.isInvalidated ||
        state.fetchStatus === "idle" ||
        !state.data ||
        state.fetchMeta?.fetchMore
      )
        return false
      if (queryKey[0] === "message") return id === undefined || queryKey[1] === id
      if (queryKey[0] !== "messages" && queryKey[0] !== "external-messages") return false
      const data = state.data as InfiniteData<ListResponse<MailMessage>>
      return id === undefined || data.pages.some((page) => pageContains(page.items, id))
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
  accountId?: string
) {
  if (!isCurrent()) return
  confirmMailProbeFlag(client, (key) => matchesMailAccount(key, accountId), id, field, value)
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
  if (!data?.pages || data.pages.length <= keep) return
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
    void client.cancelQueries({
      predicate: (query) => query.state.fetchStatus !== "idle" && predicate(query),
    })
    for (const query of client.getQueryCache().findAll({ predicate })) trimMailPages(query)
    return client.invalidateQueries({ predicate })
  })
}

export const ALL_MAILBOXES_ID = "__all_mailboxes__"

// 标签操作会改变聚合标签和计数。首载时仅 invalidate 会复用写入前的旧请求，
// 使刚修改的标签在列表或详情中又变回去。创建和排序只影响侧栏。
export function refreshMailLabels(
  client: QueryClient,
  change: { messageId: string } | { mailboxId: string; sidebarOnly?: boolean }
) {
  return invalidateMailQueries(client, (key) => {
    if (key[0] === "labels-all") return true
    if (key[0] === "labels") return !("mailboxId" in change) || key[1] === change.mailboxId
    if ("sidebarOnly" in change && change.sidebarOnly) return false
    if (key[0] === MESSAGE_DETAIL_QUERY_KEY) {
      return !("messageId" in change) || key[1] === change.messageId
    }
    if (key[0] === "external-messages") return true
    return (
      key[0] === "messages" &&
      (!("mailboxId" in change) || key[1] === change.mailboxId || key[1] === ALL_MAILBOXES_ID)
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

// 整箱处理没有逐封 ID，可能改变任一缓存页、会话或尚在首载的详情。
// 勾选操作和当前页已读只重取提交过的详情。超时或部分失败时也可能已有写入。
export function refreshMailBatch(
  client: QueryClient,
  action: "read" | "clear" | "bulk",
  ids?: ReadonlySet<string>
) {
  return invalidateMailQueries(client, (key) => {
    if (key[0] === MESSAGE_DETAIL_QUERY_KEY) return !ids || ids.has(String(key[1]))
    if (mailListQueries.has(String(key[0]))) return true
    return (
      action !== "read" &&
      (key[0] === "mail-external-accounts" ||
        key[0] === "scheduled-sends" ||
        key[0] === "send-queue")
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

// 标记已读后只改行标志会留下错误的总数和空页。只重取依赖已读状态的列表和计数。
export async function confirmMailRead(
  client: QueryClient,
  id: string,
  read: boolean,
  isCurrent: () => boolean,
  accountId?: string,
  folderAccountId = accountId
) {
  if (!isCurrent()) return
  // 保留本次写入版本，直到慢请求完成校正。
  const reconciliation = reconcileMailFlag(client, id, "isRead", read, isCurrent, accountId)
  const refresh = invalidateMailQueries(client, (key) => {
    if (key[0] === "mail-external-folders") return !!folderAccountId && key[1] === folderAccountId
    if (!matchesMailAccount(key, accountId)) return false
    if (key[0] === "messages") return key[7] === "unread"
    if (key[0] === "external-messages") return key[5] === "unread"
    return key[0] === "folders" || key[0] === "folders-all" || key[0] === "mail-stats"
  })
  await Promise.all([reconciliation, refresh])
}

// 星标不改变普通文件夹、搜索或标签的成员及顺序。只有星标列表需要重算
// 分页和总数，侧栏的星标数来自 summary。未激活的筛选缓存也要标为过期。
export async function confirmMailStar(
  client: QueryClient,
  id: string,
  starred: boolean,
  isCurrent: () => boolean,
  accountId?: string
) {
  if (!isCurrent()) return
  const reconciliation = reconcileMailFlag(client, id, "isStarred", starred, isCurrent, accountId)
  const refresh = invalidateMailQueries(client, (key) => {
    if (!matchesMailAccount(key, accountId)) return false
    if (key[0] === "messages") return key[2] === "starred" || key[7] === "starred"
    if (key[0] === "external-messages") return key[5] === "starred"
    return key[0] === "mail-stats"
  })
  await Promise.all([reconciliation, refresh])
}
