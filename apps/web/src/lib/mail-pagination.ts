import type { MailMessage } from "./api-types"
import {
  isCancelledError,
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

// React Query 在刷新失败后仍保留旧数据。仅在关键词（第 6 项）变化时复用
// 同一列表的成功快照，不能让搜索把已被拒绝的结果重新显示为成功。
export function mailSearchPlaceholder<T>(
  previous: T | undefined,
  source: { queryKey: QueryKey; state: { status: string; isInvalidated: boolean } } | undefined,
  target: QueryKey
) {
  if (!source || source.state.status !== "success" || source.state.isInvalidated) return
  const key = source.queryKey
  if (key[0] !== "messages" || key.length !== target.length) return
  return key.every((part, index) => index === 5 || part === target[index]) ? previous : undefined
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
  items?: ({ id: string; receivedAt: string } & ProbeFlags)[]
  totalCount?: number
  nextCursor?: string
}

// fetchNextPage 用请求发出时的旧页拼接新页。等待期间发生的乐观更新、回滚
// 或其它行补丁必须保留。只在原查询提交追加结果时合并，整链刷新、占位数据
// 和观察者 select 仍按 React Query 的默认规则处理。
export function mailPageSharing(client: QueryClient, queryKey: QueryKey) {
  return (previous: unknown, incoming: unknown) => {
    const state = client.getQueryState<InfiniteData<MessagePage>>(queryKey)
    const current = state?.data
    const next = incoming as InfiniteData<MessagePage> | undefined
    if (
      state?.fetchStatus === "fetching" &&
      state.fetchMeta?.fetchMore?.direction === "forward" &&
      current &&
      current === previous &&
      next?.pages.length === current.pages.length + 1 &&
      current.pageParams.every((param, index) => param === next.pageParams[index]) &&
      current.pages.at(-1)?.nextCursor === next.pageParams.at(-1)
    ) {
      return { ...next, pages: [...current.pages, next.pages.at(-1)!] }
    }
    return replaceEqualDeep(previous, incoming)
  }
}

export function isNavigableMailPage(page: MessagePage, allowEmptyWithCursor: boolean) {
  return !!(page.items?.length || (allowEmptyWithCursor && page.nextCursor))
}

// 翻页前最后一封可能已被另一端移走。空末页会留在游标缓存里，不能再按
// 上一页的旧游标反复前进和回退。尚未加载的下一页仍按游标判断。
export function mailPagePosition(
  pages: readonly MessagePage[],
  requested: number,
  allowEmptyWithCursor = false
) {
  let index = clampPageIndex(requested, pages.length)
  while (index > 0 && pages[index] && !isNavigableMailPage(pages[index], allowEmptyWithCursor))
    index--
  const next = pages[index + 1]
  return {
    index,
    hasNext: next ? isNavigableMailPage(next, allowEmptyWithCursor) : !!pages[index]?.nextCursor,
  }
}

// fetchNextPage 默认会中止重查并沿旧游标追加；单用 cancelRefetch: false
// 又会只等到重查结果。先等当前请求发布，再按最新页数决定是否需要补页。
export async function loadNextMailPage(
  client: QueryClient,
  queryKey: QueryKey,
  nextIndex: number,
  current: () => boolean,
  fetchNext: (options: { throwOnError: true; cancelRefetch: false }) => Promise<{
    data?: InfiniteData<MessagePage>
  }>
) {
  const cache = client.getQueryCache()
  const query = cache.find<InfiniteData<MessagePage>>({ queryKey, exact: true })
  if (!query) return
  const active = () => current() && cache.get(query.queryHash) === query
  if (query.state.fetchStatus !== "idle") {
    try {
      await query.promise
    } catch (error) {
      if (isCancelledError(error) || !active()) return
      throw error
    }
  }
  if (!active()) return
  const { data, fetchStatus, status, fetchMeta, isInvalidated } = query.state
  if (!data || fetchStatus !== "idle") return
  const retryPage = status === "error" && fetchMeta?.fetchMore?.direction === "forward"
  if (!retryPage && (status !== "success" || isInvalidated)) return
  if (data.pages[nextIndex]) return data.pages[nextIndex]
  if (data.pages.length !== nextIndex || !data.pages[nextIndex - 1]?.nextCursor) return
  const result = await fetchNext({ throwOnError: true, cancelRefetch: false })
  if (active()) return result.data?.pages[nextIndex]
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

// 轮询跳过 Query.fetch。若探测开始时缓存已经是乐观值，成功回执不会再改变
// 查询引用。只给当时在途的探测记下确认值，保留新邮件和其他字段的变化。
type ProbeFlags = Partial<Pick<MailMessage, "isRead" | "isStarred">>
type ActiveProbe = { queryKey: QueryKey; flags: Map<string, ProbeFlags> }
const probes = new WeakMap<QueryClient, Set<ActiveProbe>>()

export function confirmMailProbeFlag(
  client: QueryClient,
  matches: (key: QueryKey) => boolean,
  id: string,
  field: keyof ProbeFlags,
  value: boolean
) {
  for (const probe of probes.get(client) ?? []) {
    if (matches(probe.queryKey)) probe.flags.set(id, { ...probe.flags.get(id), [field]: value })
  }
}

type PendingProbeFlag = (id: string, field: keyof ProbeFlags) => boolean | undefined

function applyProbeFlags(
  pages: MessagePage[],
  flags: Map<string, ProbeFlags>,
  pendingFlags?: () => PendingProbeFlag | undefined
) {
  const pendingFlag = pendingFlags?.()
  if (!flags.size && !pendingFlag) return pages
  return pages.map((page) => {
    const original = page.items
    if (!original) return page
    let items: MessagePage["items"]
    original.forEach((row, index) => {
      const confirmed = flags.get(row.id)
      const isRead = pendingFlag?.(row.id, "isRead") ?? confirmed?.isRead ?? row.isRead
      const isStarred = pendingFlag?.(row.id, "isStarred") ?? confirmed?.isStarred ?? row.isStarred
      if (isRead === row.isRead && isStarred === row.isStarred) return
      items ??= original.slice()
      items[index] = { ...row, isRead, isStarred }
    })
    return items ? { ...page, items } : page
  })
}

// 探测期间若已翻页、切换查询或有乐观更新，旧响应不能盖过新状态。
export async function probeMailPages(
  client: QueryClient,
  {
    queryKey,
    loadPage,
    signal,
    pageIndex,
    parallel = false,
    onStart,
    pendingFlags,
  }: {
    queryKey: QueryKey
    loadPage: (cursor: string, signal: AbortSignal) => Promise<MessagePage>
    signal: AbortSignal
    pageIndex: number
    parallel?: boolean
    onStart: () => void
    pendingFlags?: () => PendingProbeFlag | undefined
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
  const cursor = current.pageParams[pageIndex]
  const previous = current.pages[pageIndex]
  const visibleCursor = pageIndex > 0 && previous && typeof cursor === "string" ? cursor : ""
  const stillCurrent = () =>
    !signal.aborted && active.has(probe) && client.getQueryState(queryKey) === before
  const active = probes.get(client) ?? new Set<ActiveProbe>()
  const probe: ActiveProbe = { queryKey, flags: new Map() }
  active.add(probe)
  probes.set(client, active)

  const speculative = parallel && visibleCursor ? new AbortController() : undefined
  try {
    const firstRequest = loadPage("", signal)
    // Local pages can be read independently. If the head moves, use the second
    // response only if the rebuilt chain reaches the same cursor.
    const visibleRequest =
      speculative && visibleCursor
        ? loadPage(visibleCursor, AbortSignal.any([signal, speculative.signal])).then(
            (page) => ({ page, ok: true as const }),
            (error: unknown) => ({ error, ok: false as const })
          )
        : undefined
    const next = await firstRequest
    if (!stillCurrent()) return
    const first = replaceEqualDeep(current.pages[0], next)
    let visible = previous
    let rebuild = current.pages.length > 1 && !samePageBoundaries(current.pages[0], first)
    if (!rebuild && visibleCursor) {
      const response = visibleRequest
        ? await visibleRequest
        : { ok: true as const, page: await loadPage(visibleCursor, signal) }
      if (!stillCurrent()) return
      if (!response.ok) throw response.error
      visible = replaceEqualDeep(previous, response.page)
      rebuild = !samePageBoundaries(previous, visible)
    }
    if (rebuild) {
      // 首页已经拿到。沿新游标只补到可见页，整条链就绪后再一次性发布。
      const pages = [first]
      const pageParams = [""]
      const seen = new Set(pageParams)
      const last = clampPageIndex(pageIndex, current.pages.length)
      const query = client.getQueryCache().find({ queryKey, exact: true })
      for (let index = 1; index < current.pages.length; index++) {
        // 另一个阅读器可能在补页期间订阅同一列表。此时保留整条链，
        // 直接沿当前游标继续，避免从首页重新请求已补过的页。
        if (index > last && (query?.getObserversCount() ?? 0) <= 1) break
        const param = pages[index - 1].nextCursor
        if (!param) break
        // 可见页也已探测过时，只有新链仍指向相同游标才能复用这次响应。
        const sameCursor = index === pageIndex && param === visibleCursor
        let page = sameCursor && visible !== previous ? visible : undefined
        if (!page && sameCursor && visibleRequest) {
          const result = await visibleRequest
          if (!stillCurrent()) return
          if (result.ok) page = result.page
        }
        page ??= await loadPage(param, signal)
        if (!stillCurrent()) return
        // loadPage 只认识本次请求的游标。整链发布前拦住跨页循环，
        // 包括可见末页刚好指回前页的情况，保留上一次可用的列表。
        seen.add(param)
        if (page.nextCursor && seen.has(page.nextCursor)) return
        pages.push(page)
        pageParams.push(param)
      }
      client.setQueryData(queryKey, {
        pages: applyProbeFlags(pages, probe.flags, pendingFlags),
        pageParams,
      })
      return
    }
    if (first === current.pages[0] && visible === previous) return
    const pages = current.pages.slice()
    pages[0] = first
    if (visible !== previous) pages[pageIndex] = visible
    client.setQueryData(queryKey, {
      ...current,
      pages: applyProbeFlags(pages, probe.flags, pendingFlags),
    })
  } catch (error) {
    // Failed probes from a superseded cache snapshot must not trigger a retry
    // against newer data or interrupt an in-progress page load.
    if (stillCurrent()) throw error
  } finally {
    // A failed head or a changed cursor can leave the speculative read unused.
    active.delete(probe)
    speculative?.abort()
  }
}
