import {
  replaceEqualDeep,
  type InfiniteData,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query"

export const MAX_SEARCH_QUERY_LENGTH = 256
export type MailPageSize = 20 | 30 | 50

// 直连 IMAP 无法按附件筛选，只有本地副本提供此条件。
const remoteFilters = ["all", "unread", "starred"] as const
export const mailFilterValues = [...remoteFilters, "attachments"] as const
export type MailFilter = (typeof mailFilterValues)[number]

export function availableMailFilters(attachmentsStoredLocally: boolean): readonly MailFilter[] {
  return attachmentsStoredLocally ? mailFilterValues : remoteFilters
}

// 导航恢复时账号可能还在加载，也可能已从本地同步切换为直连。直连摘要没有
// 附件标记，继续用本地的筛选值会把每一页都过滤为空。
export function externalMailFilter(filter: MailFilter, mode: "local" | "remote" | undefined) {
  return mode === "remote" && filter === "attachments" ? "all" : filter
}

// The notification probe only produces useful updates while automatic mail refresh is enabled.
export function shouldProbeInboxNotifications(
  mailboxId: string,
  canReadMail: boolean,
  isPlainInboxView: boolean,
  refreshInterval: number | false,
  inboxAvailable = true
) {
  return (
    !!mailboxId && canReadMail && !isPlainInboxView && refreshInterval !== false && inboxAvailable
  )
}

// 搜索防抖和占位数据期间，页面上的总数可能仍属于上一份查询。
// 单独翻下一页失败不影响当前有效页。
export function mailPageActionsReady(
  query: string | undefined,
  debouncedQuery: string,
  page: unknown,
  list: { isPlaceholderData: boolean; isError: boolean; isFetchNextPageError: boolean }
) {
  return (
    query === debouncedQuery &&
    !!page &&
    !list.isPlaceholderData &&
    (!list.isError || list.isFetchNextPageError)
  )
}

// 分页索引必须跟着实际页数收缩。末页批量删除/归档后（或另一端删信后自动刷新），
// infinite query 的 pages 变短，而索引还留在旧值：列表会回退去渲染 pages[0]，
// 页脚却按旧索引算，出现「31–30 / 30」「2 / 1」，第 2 页起重复第 1 页内容，
// 「下一页」永远可点但没有新内容。
//
// pageCount <= 0 表示数据还没到（key 刚切换/首屏加载），此时不能把索引归零，
// 否则切筛选或刷新会把用户所在的页码重置掉。
export function clampPageIndex(pageIndex: number, pageCount: number): number {
  if (!Number.isFinite(pageIndex) || pageIndex <= 0) return 0
  if (!Number.isFinite(pageCount) || pageCount <= 0) return pageIndex
  return Math.min(Math.trunc(pageIndex), Math.trunc(pageCount) - 1)
}

// 游标翻页时新请求尚无 total，不能把加载中的空列表当成真实的零条结果。
export function taskPageIndex(page: number, pageSize: number, total: number | undefined) {
  if (total === undefined) return page
  return clampPageIndex(page, Math.max(1, Math.ceil(total / pageSize)))
}

type MessagePage = {
  items?: { id: string; receivedAt: string }[]
  totalCount?: number
  nextCursor?: string
}

// 翻页前最后一封可能已被另一端移走。空末页会留在游标缓存里，不能再按
// 上一页的旧游标反复前进和回退。尚未加载的下一页仍按游标判断。
export function mailPagePosition(pages: readonly MessagePage[], requested: number) {
  let index = clampPageIndex(requested, pages.length)
  while (index > 0 && pages[index] && !pages[index].items?.length) index--
  const next = pages[index + 1]
  return { index, hasNext: next ? !!next.items?.length : !!pages[index]?.nextCursor }
}

// 游标按 receivedAt 和 id 排序。总数变化也可能来自未加载的后续页。
export function samePageBoundaries(previous: MessagePage, next: MessagePage): boolean {
  if (previous === next) return true
  if (previous.totalCount !== next.totalCount || previous.nextCursor !== next.nextCursor)
    return false
  const before = previous.items || []
  const after = next.items || []
  return (
    before.length === after.length &&
    before.every(
      (item, index) => item.id === after[index].id && item.receivedAt === after[index].receivedAt
    )
  )
}

// 探测期间若已翻页、切换查询或有乐观更新，旧响应不能盖过新状态。
export async function probeMailPages(
  client: QueryClient,
  {
    queryKey,
    loadPage,
    signal,
    pageIndex,
    onStart,
  }: {
    queryKey: QueryKey
    loadPage: (cursor: string, signal: AbortSignal) => Promise<MessagePage>
    signal: AbortSignal
    pageIndex: number
    onStart: () => void
  }
) {
  const before = client.getQueryState<InfiniteData<MessagePage>>(queryKey)
  const current = before?.data
  if (signal.aborted || before?.fetchStatus !== "idle") return
  // 刷新失败时仍可能保留旧分页。只探测首页再 setQueryData 会清除错误和失效
  // 标记，连未重新验证的后续页也会恢复显示。交由原查询重建完整游标链。
  if (before.status === "error" || before.isInvalidated) {
    onStart()
    await client.invalidateQueries({ queryKey, exact: true })
    return
  }
  if (!current?.pages[0]) return
  onStart()
  const next = await loadPage("", signal)
  if (signal.aborted || client.getQueryState(queryKey) !== before) return
  const first = replaceEqualDeep(current.pages[0], next)
  const cursor = current.pageParams[pageIndex]
  const previous = current.pages[pageIndex]
  let visible = previous
  let rebuild = current.pages.length > 1 && !samePageBoundaries(current.pages[0], first)
  if (!rebuild && pageIndex > 0 && previous && typeof cursor === "string" && cursor) {
    const response = await loadPage(cursor, signal)
    if (signal.aborted || client.getQueryState(queryKey) !== before) return
    visible = replaceEqualDeep(previous, response)
    rebuild = !samePageBoundaries(previous, visible)
  }
  if (rebuild) {
    // 首页已经拿到。沿新游标只补到可见页，整条链就绪后再一次性发布。
    const pages = [first]
    const pageParams = [""]
    const last = clampPageIndex(pageIndex, current.pages.length)
    const query = client.getQueryCache().find({ queryKey, exact: true })
    for (let index = 1; index < current.pages.length; index++) {
      // 另一个阅读器可能在补页期间订阅同一列表。此时保留整条链，
      // 直接沿当前游标继续，避免从首页重新请求已补过的页。
      if (index > last && (query?.getObserversCount() ?? 0) <= 1) break
      const param = pages[index - 1].nextCursor
      if (!param) break
      // 可见页也已探测过时，只有新链仍指向相同游标才能复用这次响应。
      const reuse = visible !== previous && index === pageIndex && param === cursor
      const page = reuse ? visible : await loadPage(param, signal)
      if (signal.aborted || client.getQueryState(queryKey) !== before) return
      pages.push(page)
      pageParams.push(param)
    }
    client.setQueryData(queryKey, { pages, pageParams })
    return
  }
  if (first === current.pages[0] && visible === previous) return
  const pages = current.pages.slice()
  pages[0] = first
  if (visible !== previous) pages[pageIndex] = visible
  client.setQueryData(queryKey, { ...current, pages })
}
