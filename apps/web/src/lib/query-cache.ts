import type { MailMessage } from "./api-types"
import { extractVerificationCode } from "./verification-code"
import {
  dehydrate,
  hashKey,
  hydrate,
  matchQuery,
  notifyManager,
  QueryCache,
  type DefaultError,
  type QueryFilters,
  type Query,
  type QueryClient,
  type QueryKey,
  type WithRequired,
} from "@tanstack/react-query"

// 入口只需识别异常的重试策略，无需在页面分块之前加载整份接口错误文案。
export function shouldRetryQuery(failureCount: number, error: Error) {
  return (
    failureCount < 3 &&
    !(error instanceof Error && "retryableQuery" in error && error.retryableQuery === false)
  )
}

// 按前缀查询过的组才索引后续字段。后台的备份任务和邮件列表还按第三段
// 区分用户或邮箱，详情查询则通常按完整哈希读取，无需为每封邮件预建索引。
class QueryGroup {
  readonly all = new Set<Query>()
  private scopes?: Map<string, QueryGroup>
  private readonly depth: number

  constructor(depth = 1) {
    this.depth = depth
  }

  private index(query: Query) {
    if (!this.scopes) return
    const scope = query.queryKey[this.depth]
    if (typeof scope !== "string") return
    let entries = this.scopes.get(scope)
    if (!entries) {
      entries = new QueryGroup(this.depth + 1)
      this.scopes.set(scope, entries)
    }
    entries.add(query)
  }

  add(query: Query) {
    this.all.add(query)
    this.index(query)
  }

  delete(query: Query) {
    this.all.delete(query)
    if (!this.scopes) return
    const scope = query.queryKey[this.depth]
    if (typeof scope !== "string") return
    const entries = this.scopes.get(scope)
    if (!entries) return
    entries.delete(query)
    if (!entries.all.size) this.scopes.delete(scope)
  }

  candidates(key: QueryKey): QueryGroup | undefined {
    const scope = key[this.depth]
    if (this.depth > 2 || typeof scope !== "string" || this.all.size < 2) return this
    if (!this.scopes) {
      this.scopes = new Map()
      for (const query of this.all) this.index(query)
    }
    return this.scopes.get(scope)?.candidates(key)
  }

  // 只有逐段命中整个字符串前缀，才可以省略原生键匹配。单条候选提前停止、
  // 混合键或更深的前缀仍需完整匹配，其他过滤条件始终交给 React Query。
  matcher(filters: QueryFilters) {
    const { queryKey, ...rest } = filters
    const remaining = queryKey?.length === this.depth ? rest : filters
    return (query: Query) => matchQuery(remaining, query)
  }
}

// 写入后的取消、失效和重新拉取都会按前缀查找。只缩小候选集，
// 嵌套对象、活跃状态和谓词等匹配规则仍交给 React Query。
export class IndexedQueryCache extends QueryCache {
  private readonly groups = new Map<string, QueryGroup>()
  // 自定义哈希可能让同一个过滤条件匹配多个查询，交还原生实现保留插入顺序。
  private readonly customHashes = new Set<Query>()

  constructor() {
    super()
    this.subscribe(({ type, query }) => {
      if (type === "removed") this.customHashes.delete(query)
      else if (query.options.queryKeyHashFn && this.get(query.queryHash) === query)
        this.customHashes.add(query)
      if (type !== "added" && type !== "removed") return
      const key = query.queryKey[0]
      if (typeof key !== "string") return
      let group = this.groups.get(key)
      if (type === "added") {
        if (!group) {
          group = new QueryGroup()
          this.groups.set(key, group)
        }
        group.add(query)
      } else if (group) {
        group.delete(query)
        if (!group.all.size) this.groups.delete(key)
      }
    })
  }

  override find<TQueryFnData = unknown, TError = DefaultError, TData = TQueryFnData>(
    filters: WithRequired<QueryFilters, "queryKey">
  ) {
    const { queryKey, ...rest } = { exact: true, ...filters }
    if (!rest.exact && typeof queryKey?.[0] === "string") {
      const candidates = this.groups.get(queryKey[0])?.candidates(queryKey)
      return (
        candidates &&
        ([...candidates.all].find(candidates.matcher(filters)) as
          Query<TQueryFnData, TError, TData> | undefined)
      )
    }
    if (!rest.exact || !queryKey || this.customHashes.size)
      return super.find<TQueryFnData, TError, TData>(filters)
    // 直接复用 QueryCache 的哈希表，剩余的活跃状态、过期和谓词只需检查一次。
    const query = this.get<TQueryFnData, TError, TData>(hashKey(queryKey))
    return query && matchQuery(rest, query) ? query : undefined
  }

  override findAll(filters: QueryFilters = {}) {
    if (filters.exact && filters.queryKey && !this.customHashes.size) {
      const query = this.find({ ...filters, queryKey: filters.queryKey })
      return query ? [query] : []
    }
    const { queryKey } = filters
    if (filters.exact || typeof queryKey?.[0] !== "string") return super.findAll(filters)
    const candidates = this.groups.get(queryKey[0])?.candidates(queryKey)
    return candidates ? [...candidates.all].filter(candidates.matcher(filters)) : []
  }
}

// 刷新页面时，React Query 的内存缓存会清空，于是一瞬间全是骨架屏：
// 侧栏的文件夹/标签变成灰条、邮件列表变成灰行，等接口回来才填上。
// 这里把成功过的查询存进 sessionStorage，下次启动先 hydrate 回内存，
// 页面立刻有内容，接口回来再静默替换。
//
// 只能用 sessionStorage：快照里有文件夹、标签和邮件列表（含主题与摘要），
// 都是账号数据。写进 localStorage 会跨浏览器会话长期留存，崩溃或硬关页面时
// 来不及清理，同一浏览器的下一位使用者打开 devtools 就能读到上一个账号的邮箱。
const QUERY_CACHE_KEY = "blue-mail:query-cache"
const MAX_AGE_MS = 24 * 60 * 60 * 1000

export const PENDING_REGISTRATION_KEY = "linuxdo-pending-registration"

// 邮件正文查询的 key 前缀。查询定义与持久化过滤共用这份清单，
// 避免正文查询改名或新增后绕过 sessionStorage 的明文排除。
export const MESSAGE_DETAIL_QUERY_KEY = "message"
export const MESSAGE_THREAD_QUERY_KEY = "message-thread"
const MESSAGE_BODY_QUERY_KEY_PREFIXES = new Set<string>([
  MESSAGE_DETAIL_QUERY_KEY,
  MESSAGE_THREAD_QUERY_KEY,
])

function shouldPersistQueryKey(queryKey: readonly unknown[]) {
  // 应用查询均以字符串标识模块。不要强制转换未知对象，损坏的单条键不能中止整批读写。
  const prefix = queryKey[0]
  if (typeof prefix !== "string" || !prefix.trim()) return false
  return (
    // 补全注册的身份由短期 Cookie 决定，旧快照不能代表本次授权。
    prefix !== PENDING_REGISTRATION_KEY &&
    !MESSAGE_BODY_QUERY_KEY_PREFIXES.has(prefix) &&
    // 邀请码可直接用于注册并授予指定的权限组，不能把明文随查询快照落盘。
    !(prefix === "admin" && (queryKey[1] === "message" || queryKey[1] === "registration-invites"))
  )
}

type Snapshot = { at: number; state: ReturnType<typeof dehydrate> }

// 历史摘要可以缺字段，但列表和后台会直接对已有值调用 trim、join 和 map。
function validPreviewFields(row: Partial<MailMessage>) {
  for (const field of [row.fromName, row.recipientAddress, row.mailboxAddress]) {
    if (field != null && typeof field !== "string") return false
  }
  for (const addresses of [row.to, row.cc, row.bcc]) {
    if (addresses == null) continue
    if (!Array.isArray(addresses) || addresses.some((address) => typeof address !== "string"))
      return false
  }
  const { labels } = row
  if (labels == null) return true
  return (
    Array.isArray(labels) &&
    labels.every(
      (label) =>
        typeof label?.id === "string" &&
        !!label.id.trim() &&
        typeof label.name === "string" &&
        (label.color == null || typeof label.color === "string")
    )
  )
}

// 列表有时携带从正文提取的验证码。整条查询跳过持久化，避免删行后游标、
// 未读统计或分页位置错位，也避免仅去掉字段却留下同一邮件的含码摘要。
function safeMessageList(key: QueryKey, data: unknown) {
  // 发件队列复用邮箱顶部搜索框，但把搜索词放在请求对象中。定时发送还带有
  // 草稿摘要。两者都是单页响应，不能按收件箱的无限分页结构检查。
  if (key[0] === "send-queue" || key[0] === "scheduled-sends") {
    let mailboxId = key[1]
    if (key[0] === "send-queue") {
      const params = key[1]
      if (!params || typeof params !== "object" || !("mailboxId" in params)) return false
      if ("q" in params && params.q !== undefined && !safeMailSearch(params.q)) return false
      mailboxId = params.mailboxId
    }
    return (
      typeof mailboxId === "string" &&
      !!mailboxId.trim() &&
      !!data &&
      typeof data === "object" &&
      "items" in data &&
      Array.isArray(data.items) &&
      data.items.every(
        (row: Partial<MailMessage>) =>
          row?.mailboxId === mailboxId &&
          typeof row.subject === "string" &&
          safePreview(row, row.subject)
      )
    )
  }
  if (
    key[0] !== "messages" &&
    key[0] !== "external-messages" &&
    key[0] !== "mail-notifications" &&
    !(key[0] === "admin" && key[1] === "messages")
  )
    return true
  if (!data || typeof data !== "object") return false
  const ids = new Set<string>()
  if (key[0] === "mail-notifications") return safeMessagePage(data, key, ids)
  // 即使没有命中任何邮件，搜索词仍会同时出现在 queryKey 与 queryHash 中。
  // 本地、直连和后台列表的搜索词分别位于第六、四、五项。
  const search = key[key[0] === "messages" ? 5 : key[0] === "external-messages" ? 3 : 4]
  if (search !== undefined && !safeMailSearch(search)) return false
  // useInfiniteQuery 和可见页探测按同一下标读取 pages 与 pageParams。
  // 旧的单页格式、断链或循环游标均需从首页重新加载。
  if (!("pages" in data) || !("pageParams" in data) || "items" in data) return false
  const { pages, pageParams } = data
  if (
    !Array.isArray(pages) ||
    !Array.isArray(pageParams) ||
    !pages.length ||
    pages.length !== pageParams.length
  )
    return false
  const seen = new Set<string>()
  let cursor = ""
  for (const [index, page] of pages.entries()) {
    if (pageParams[index] !== cursor || !safeMessagePage(page, key, ids)) return false
    if (cursor) seen.add(cursor)
    cursor = page.nextCursor ?? ""
    if (cursor ? seen.has(cursor) : index < pages.length - 1) return false
  }
  return true
}

// 目录或统计更新也会重写整个快照。只复用同一行、同一对文本的无验证码结果，
// 行离开内存后即可回收。正文、显式验证码、归属和分页仍逐次检查。
const checkedPreviews = new WeakMap<Partial<MailMessage>, { subject: string; snippet: string }>()

// 仅用于判断是否含码，不改写邮件。提取器匹配 ASCII 数字，其他十进制数字用占位符，
// 同时兼容输入框接受的空格和排版连字符分组。
function previewForCodeCheck(text: string) {
  return text.replace(/(?!\d)\p{Nd}/gu, "0").replace(/(\d)[\p{Zs}\t‐‑-]+(?=\d)/gu, "$1")
}

function safeMailSearch(search: unknown) {
  if (typeof search !== "string" || search.length > 2048) return false
  if (!/\p{Nd}/u.test(search)) return true
  const normalized = previewForCodeCheck(search.trim())
  if (/^\d{4,8}$/.test(normalized) || extractVerificationCode(search, "")) return false
  return normalized === search || !extractVerificationCode(normalized, "")
}

function safePreview(row: Partial<MailMessage>, subject: string) {
  if (row.verificationCode || row.bodyText || row.bodyHtml) return false
  const snippet = row.snippet ?? ""
  // 长文本不能截断后再检查，否则可能漏掉后面的码。
  if (typeof snippet !== "string" || subject.length + snippet.length > 2048) return false
  if (!/\p{Nd}/u.test(subject) && !/\p{Nd}/u.test(snippet)) return true
  const checked = checkedPreviews.get(row)
  if (checked?.subject === subject && checked.snippet === snippet) return true
  if (extractVerificationCode(subject, snippet)) return false
  const title = previewForCodeCheck(subject)
  const preview = previewForCodeCheck(snippet)
  if ((title !== subject || preview !== snippet) && extractVerificationCode(title, preview))
    return false
  // 提取器默认将正文排在主题前。摘要有含数字的独立词时也按阅读顺序检查，
  // 由提取器统一判断混合码、分组和装饰字符，普通多词摘要无需重复扫描。
  if (/^\s*\S*\d\S*\s*$/m.test(preview) && extractVerificationCode(preview, title)) return false
  checkedPreviews.set(row, { subject, snippet })
  return true
}

function safeMessagePage(
  page: unknown,
  key: QueryKey,
  ids: Set<string>
): page is { nextCursor?: string } {
  if (
    !page ||
    typeof page !== "object" ||
    "pages" in page ||
    "pageParams" in page ||
    ("nextCursor" in page &&
      page.nextCursor !== undefined &&
      typeof page.nextCursor !== "string") ||
    !("items" in page) ||
    !Array.isArray(page.items)
  )
    return false

  // 水合不会经过 checkedMailPage。按查询键重新确认行归属，避免旧快照把另一
  // 邮箱的行交给当前视图的已读、星标和删除操作。聚合页允许不同邮箱共存。
  const scope = key[0] === "admin" ? key[2] : key[1]
  if (typeof scope !== "string" || !scope.trim()) return false
  const external = key[0] === "external-messages"
  const aggregate =
    (key[0] === "admin" && scope === "all") ||
    (key[0] === "messages" && scope === "__all_mailboxes__")
  for (const row of page.items as Partial<MailMessage>[]) {
    if (
      !row ||
      typeof row.id !== "string" ||
      !/^[A-Za-z0-9_-]+$/.test(row.id) ||
      ids.has(row.id) ||
      typeof row.mailboxId !== "string" ||
      !row.mailboxId.trim() ||
      !validPreviewFields(row) ||
      (!aggregate && !external && row.mailboxId !== scope) ||
      (row.externalAccountId ?? "") !== (external ? scope : "") ||
      typeof row.folder !== "string" ||
      !row.folder.trim() ||
      typeof row.from !== "string" ||
      typeof row.subject !== "string" ||
      typeof row.isRead !== "boolean" ||
      typeof row.isStarred !== "boolean" ||
      !safePreview(row, row.subject)
    )
      return false
    ids.add(row.id)
  }
  return true
}

// 新查询会刷新整个快照的时间，但不能给未更新的旧查询续期。
function withinRetention(at: number, now: number) {
  return Number.isFinite(at) && at > 0 && at <= now && now - at <= MAX_AGE_MS
}

export function restoreQueryCache(client: QueryClient) {
  try {
    // 旧版本把快照写进 localStorage，明文跨会话残留：升级后首次启动顺手清掉。
    try {
      window.localStorage.removeItem(QUERY_CACHE_KEY)
    } catch {
      /* ignore */
    }
    const raw = window.sessionStorage.getItem(QUERY_CACHE_KEY)
    if (!raw) return
    const snapshot = JSON.parse(raw) as Snapshot
    const now = Date.now()
    if (!withinRetention(snapshot?.at, now)) {
      window.sessionStorage.removeItem(QUERY_CACHE_KEY)
      return
    }
    // 老快照可能带有未完成的请求、旧管理页正文或含表单数据的暂停写入。
    const { queries, mutations } = snapshot.state
    const safeQueries = queries.filter(
      (query) =>
        query?.state?.status === "success" &&
        !query.state.isInvalidated &&
        query.state.data !== undefined &&
        withinRetention(query.state.dataUpdatedAt, now) &&
        query.promise === undefined &&
        Array.isArray(query.queryKey) &&
        shouldPersistQueryKey(query.queryKey) &&
        safeMessageList(query.queryKey, query.state.data) &&
        // hydrate 按 queryHash 定位查询，不能将损坏的记录恢复到其它键下。
        query.queryHash === hashKey(query.queryKey)
    )
    if (safeQueries.length !== queries.length || mutations.length) clearQueryCacheSnapshot()
    // hydrate 会把 fetchStatus 重置为 idle。保留被刷新打断的列表供首帧使用，
    // 同时要求 observer 重新读取，即使上次成功还在 staleTime 之内。
    for (const { state } of safeQueries) {
      if (state.fetchStatus !== "idle") state.isInvalidated = true
      clearFetchProgress(state)
    }
    hydrate(client, { queries: safeQueries, mutations: [] })
  } catch {
    // 缓存坏了就当没有，别让启动挂掉
    try {
      window.sessionStorage.removeItem(QUERY_CACHE_KEY)
    } catch {
      /* ignore */
    }
  }
}

// 重试原因和翻页方向仅属于当前请求，不能随数据快照跨页面保留。
function clearFetchProgress(state: Snapshot["state"]["queries"][number]["state"]) {
  state.fetchFailureCount = 0
  state.fetchFailureReason = null
  state.fetchMeta = null
}

// 大目录或多页列表可能挤满 sessionStorage。仅在超额时重试一次，优先保留
// 身份比对所需的旧账号和侧栏。直接筛选已通过安全、时效和乐观写入检查的记录。
const startupQueries = new Set([
  "me",
  "public-settings",
  "mailboxes",
  "folders",
  "labels",
  "folders-all",
  "labels-all",
])

function saveSnapshot({ at, state }: Snapshot) {
  try {
    window.sessionStorage.setItem(QUERY_CACHE_KEY, JSON.stringify({ at, state }))
  } catch (error) {
    if (
      !error ||
      typeof error !== "object" ||
      !("name" in error) ||
      error.name !== "QuotaExceededError"
    )
      throw error
    const queries = state.queries.filter(
      ({ queryKey: [key] }) => typeof key === "string" && startupQueries.has(key)
    )
    if (!queries.length || queries.length === state.queries.length) throw error
    window.sessionStorage.setItem(
      QUERY_CACHE_KEY,
      JSON.stringify({ at, state: { queries, mutations: [] } })
    )
  }
}

export function persistQueryCache(client: QueryClient) {
  let pendingRefresh = false
  let refreshing = new WeakMap<Query, unknown>()
  const mutations = client.getMutationCache()
  const pending = new Set(mutations.getAll().filter((item) => item.state.status === "pending"))
  const patched = new Set<Query>()
  let restorePhase: "frozen" | "waiting" | "verifying" | undefined
  let timer: number | undefined
  const write = () => {
    // visibilitychange、pagehide 和定时器可能连续触发，同一批变更只写一次。
    if (timer === undefined && !pendingRefresh) return
    pendingRefresh = false
    // 快照可能已记录在途请求，之后即使结果相同，也要及时清除其中的刷新标记。
    refreshing = new WeakMap()
    if (timer !== undefined) window.clearTimeout(timer)
    timer = undefined
    // 同一标签的下一份文档可能已换号并写入新快照。旧文档冻结后到身份
    // 复核成功前，既不能写回旧账号数据，也不能清掉新文档留下的快照。
    if (restorePhase) return
    try {
      const at = Date.now()
      const state = dehydrate(client, {
        // 自定义过滤会覆盖 React Query 默认的成功状态检查。
        shouldDehydrateQuery: (query) =>
          query.state.status === "success" &&
          !patched.has(query) &&
          !query.state.isInvalidated &&
          withinRetention(query.state.dataUpdatedAt, at) &&
          shouldPersistQueryKey(query.queryKey) &&
          safeMessageList(query.queryKey, query.state.data),
        shouldDehydrateMutation: () => false,
      })
      if (!state.queries.length) return clearQueryCacheSnapshot()
      for (const query of state.queries) clearFetchProgress(query.state)
      saveSnapshot({ at, state })
    } catch {
      // 写入失败会保留旧值，不能让刷新后的页面恢复已经删除的数据。
      clearQueryCacheSnapshot()
    }
  }
  // 乐观写入与确认回执都会用 setQueryData，二者在缓存中都显示为 success。
  // 并发写入可能修改同一行的不同字段，最后一次回滚或确认完成前跳过这些查询。
  const unsubscribeMutations = mutations.subscribe((event) => {
    if (event.type !== "added" && event.type !== "updated" && event.type !== "removed") return
    const { mutation } = event
    if (event.type !== "removed" && mutation.state.status === "pending") {
      pending.add(mutation)
    } else if (pending.delete(mutation) && !pending.size && patched.size) {
      patched.clear()
      // 成功回执可能无需再次修改数据，仍要补写离开页面时略过的查询。
      timer ??= window.setTimeout(write, 800)
    }
  })
  const unsubscribe = client.getQueryCache().subscribe((event) => {
    if (event.type === "removed") patched.delete(event.query)
    if (
      restorePhase &&
      restorePhase !== "frozen" &&
      event.type === "updated" &&
      event.query.queryKey.length === 1 &&
      event.query.queryKey[0] === "me" &&
      client.getQueryCache().get(event.query.queryHash) === event.query
    ) {
      // 冻结前的结果仍可能排在微任务队列中，资料回执也能写入 me。
      // 必须先看到恢复后发起的请求，再接受它的成功结果。
      if (event.action.type === "fetch") restorePhase = "verifying"
      if (restorePhase === "verifying" && event.action.type === "success" && !event.action.manual)
        restorePhase = undefined
    }
    if (
      pending.size &&
      event.type === "updated" &&
      event.action.type === "success" &&
      event.action.manual &&
      shouldPersistQueryKey(event.query.queryKey)
    ) {
      patched.add(event.query)
    }
    // 订阅者挂载、选项变化和请求进度不改变快照。连续更新共用一个定时器，
    // 保留失效和删除事件，避免刷新后重新使用过期数据。
    if (timer !== undefined || !shouldPersistQueryKey(event.query.queryKey)) return
    if (event.type === "updated") {
      const action = event.action.type
      const { query } = event
      if (action === "fetch" && query.state.status === "success") {
        pendingRefresh = true
        if (!query.state.isInvalidated) refreshing.set(query, query.state.data)
        return
      }
      // 轮询结果未变时 React Query 复用原对象。只更新了时间与计数，等下次实际
      // 变更、切到后台或离开时一并保存，避免每轮序列化整个邮箱。
      if (
        action === "success" &&
        !event.action.manual &&
        document.visibilityState !== "hidden" &&
        query.state.data !== undefined &&
        refreshing.get(query) === query.state.data
      ) {
        refreshing.delete(query)
        return
      }
      if (
        action !== "success" &&
        action !== "error" &&
        action !== "invalidate" &&
        action !== "setState"
      )
        return
    } else if (
      event.type !== "removed" &&
      !(event.type === "added" && event.query.state.status === "success")
    ) {
      return
    }
    timer = window.setTimeout(write, 800)
  })
  function onVisibilityChange() {
    if (document.visibilityState === "hidden") write()
  }
  function onPageHide(event: PageTransitionEvent) {
    write()
    if (event.persisted) restorePhase = "frozen"
  }
  function onPageShow(event: PageTransitionEvent) {
    // 从往返缓存恢复时 useMe 不会重新挂载，冻结前的验证也不能代表当前身份。
    // 保留旧身份供 fetchMe 比较换号和降权，仅重查活跃的身份查询。
    if (!event.persisted) return
    restorePhase = "waiting"
    void refreshAfterWrite(client, ["me"])
  }
  window.addEventListener("pagehide", onPageHide)
  window.addEventListener("pageshow", onPageShow)
  document.addEventListener("visibilitychange", onVisibilityChange)
  return () => {
    unsubscribe()
    unsubscribeMutations()
    window.removeEventListener("pagehide", onPageHide)
    window.removeEventListener("pageshow", onPageShow)
    document.removeEventListener("visibilitychange", onVisibilityChange)
    if (timer !== undefined) window.clearTimeout(timer)
  }
}

export function clearQueryCacheSnapshot() {
  try {
    window.sessionStorage.removeItem(QUERY_CACHE_KEY)
  } catch {
    /* ignore */
  }
}

// invalidateQueries 会复用没有数据的首次请求，而且不会重拉已离开的页面。
// 先同步取消写入前的读取，再让活跃列表重查，其他列表保持失效直到下次打开。
export function refreshAfterWrite(client: QueryClient, queryKey: QueryKey) {
  const cache = client.getQueryCache()
  return notifyManager.batch(() => {
    const settling = new Map<Query, Query["state"]>()
    const busy = cache.findAll({ queryKey, predicate: (q) => q.state.fetchStatus !== "idle" })
    for (const query of busy) {
      const { state, promise } = query
      void query.cancel({ revert: true })
      // 通常取消会同步回到 idle。但请求已完成、结果还在微任务队列中时，
      // 取消已无效，立即重拉会复用旧请求或被旧回执重置为 idle。
      if (query.state.fetchStatus !== "idle" && query.promise === promise) {
        settling.set(query, state)
        query.invalidate()
      }
    }
    if (!settling.size) return client.invalidateQueries({ queryKey })
    // 等待旧结果发布的这一轮中，后续写入仍可同步调用 setQueryData。
    // 与正常取消一样，回退到最后一次本地写入，不能撤销已确认的修改。
    const stop = cache.subscribe((event) => {
      if (
        event.type === "updated" &&
        event.action.type === "success" &&
        event.action.manual &&
        settling.has(event.query)
      )
        settling.set(event.query, event.query.state)
    })
    const deferred = Promise.resolve().then(() => {
      stop()
      for (const [query, state] of settling) {
        // 换号、重新挂载或另一次写入可能已经替换查询或发起新请求。
        if (cache.get(query.queryHash) !== query || query.state.fetchStatus !== "idle") {
          settling.delete(query)
          continue
        }
        if (
          query.state.dataUpdateCount === state.dataUpdateCount + 1 ||
          query.state.errorUpdateCount === state.errorUpdateCount + 1
        ) {
          query.setState({ ...state, fetchStatus: "idle", isInvalidated: true })
        }
      }
      if (settling.size)
        return client.invalidateQueries({ queryKey, predicate: (q) => settling.has(q) })
    })
    const immediate = client.invalidateQueries({ queryKey, predicate: (q) => !settling.has(q) })
    return Promise.all([immediate, deferred]).then(() => {})
  })
}
