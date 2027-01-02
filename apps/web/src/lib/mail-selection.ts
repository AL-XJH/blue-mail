import type { ExternalImapAccount, MailMessage } from "./api-types"
import type { MailFilter } from "./mail-pagination"

import { isMailRouteId } from "./mail-validation"
export { isMailRouteId } from "./mail-validation"

// 外部账号可独立于侧栏邮箱选择，但深链必须属于指定邮箱。undefined 表示
// 还在加载账号，null 表示不可用。未核对之前不切换视图、不发起详情请求。
export function mailDeepLinkStatus(
  mailboxId: string,
  messageId: string,
  externalId: string,
  accounts: readonly Pick<ExternalImapAccount, "id" | "mailboxId">[] | null | undefined
) {
  if (!isMailRouteId(messageId)) return "invalid"
  if (!externalId) return "ready"
  if (!isMailRouteId(externalId)) return "invalid"
  if (accounts === undefined) return "pending"
  return accounts?.some((item) => item.id === externalId && item.mailboxId === mailboxId)
    ? "ready"
    : "invalid"
}

export type MailSelection = {
  ids: string[]
  anchor?: string
  marks?: ReadonlyMap<string, symbol>
}
export type MailReaderSelection = { id: string }

// 持续勾选沿用标识，取消时移除；同一 ID 再次勾选属于新一次选择。
export function trackMailSelection(next: MailSelection, previous?: MailSelection): MailSelection {
  if (next === previous) return next
  const marks = new Map<string, symbol>()
  for (const id of next.ids) marks.set(id, previous?.marks?.get(id) ?? Symbol())
  return { ...next, marks }
}

// 只对当前页可见行做集合运算。预设会替换原选择，同时清除旧的 Shift 起点。
export function mailPageSelections(
  rows: readonly Pick<MailMessage, "id" | "isRead" | "isStarred" | "hasAttachments">[],
  selectedIds: readonly string[]
) {
  const selected = new Set(selectedIds)
  const all = new Set<string>()
  const read: string[] = []
  const unread: string[] = []
  const starred: string[] = []
  const attachments: string[] = []
  const inverse: string[] = []
  for (const row of rows) {
    if (all.has(row.id)) continue
    all.add(row.id)
    if (row.isRead) read.push(row.id)
    else unread.push(row.id)
    if (row.isStarred) starred.push(row.id)
    if (row.hasAttachments) attachments.push(row.id)
    if (!selected.has(row.id)) inverse.push(row.id)
  }
  return { all: [...all], unread, read, starred, attachments, inverse }
}

// 批量请求只结算提交过的 ID。失败项可以重试，missing 项已不存在。
export function finishBulkSelection(
  submitted: MailSelection,
  ids: readonly string[],
  { failed, missing }: Pick<BulkReceipt, "failed" | "missing">,
  change: "read" | "star" | "bulk"
) {
  const failures = new Set(failed)
  const completed = new Set(ids.filter((id) => !failures.has(id)))
  return {
    completed,
    reader: (current: MailReaderSelection | null, started: MailReaderSelection | null) => {
      if (!current || current !== started) return current
      // 改标记时即使当前邮件不再匹配筛选，也保留正文。移走或缺失时才关闭。
      const removed = change === "bulk" ? completed.has(current.id) : missing.includes(current.id)
      return removed ? null : current
    },
    // 调用方已核对页面作用域。同页内保留用户的新选择和取消勾选，只移除已结算项。
    selection: (current: MailSelection): MailSelection => {
      if (current === submitted) {
        const next = { ids: ids.filter((id) => failures.has(id)) }
        return current.marks ? trackMailSelection(next, current) : next
      }
      const settled = (id: string) => {
        const mark = current.marks?.get(id)
        return (
          completed.has(id) &&
          (current.marks || submitted.marks
            ? mark !== undefined && mark === submitted.marks?.get(id)
            : true)
        )
      }
      const remaining = current.ids.filter((id) => !settled(id))
      const resetAnchor = !!current.anchor && settled(current.anchor)
      if (!resetAnchor && remaining.length === current.ids.length) return current
      const next = resetAnchor ? { ids: remaining } : { ...current, ids: remaining }
      return current.marks ? trackMailSelection(next, current) : next
    },
  }
}

// 行上的组合点击与键盘勾选共用现有复选框的区间语义。普通空格仍打开邮件，
// Ctrl/Cmd+X 等系统快捷键不参与勾选。
export function mailRowSelectionAction(
  event: Pick<MouseEvent, "shiftKey" | "ctrlKey" | "metaKey" | "altKey"> & { key?: string }
) {
  if (event.altKey) return
  if (event.key === undefined) {
    if (event.shiftKey) return "range"
    if (event.ctrlKey || event.metaKey) return "toggle"
  } else if (!event.ctrlKey && !event.metaKey) {
    if (event.shiftKey && (event.key === " " || event.key.toLowerCase() === "x")) return "range"
    if (!event.shiftKey && event.key.toLowerCase() === "x") return "toggle"
  }
}

// 以邮件 ID 定位起点。刷新插入新邮件后，旧行号可能已经指向另一封邮件。
export function toggleMailSelection(
  selection: MailSelection,
  visible: ReadonlySet<string>,
  id: string,
  checked: boolean,
  extend: boolean
): MailSelection {
  if (!visible.has(id)) return selection
  const ids = new Set(selection.ids.filter((key) => visible.has(key)))
  const anchor = extend && selection.anchor && visible.has(selection.anchor) ? selection.anchor : id
  const order = [...visible]
  const start = order.indexOf(anchor)
  const end = order.indexOf(id)
  for (let i = Math.min(start, end); i <= Math.max(start, end); i++) {
    if (checked) ids.add(order[i])
    else ids.delete(order[i])
  }
  return { ids: [...ids], anchor }
}

type BulkReceipt = { ok: boolean; updated: number; failed: string[]; missing: string[] }

// 批量接口可能部分成功。只有失败、缺失及成功数量恰好覆盖提交集合时才能结算选择。
export function matchesBulkReceipt(ids: readonly string[], result: BulkReceipt | undefined) {
  if (!result || !Array.isArray(result.failed) || !Array.isArray(result.missing)) return false
  const pending = new Set(ids)
  for (const id of [...result.failed, ...result.missing]) {
    if (!pending.delete(id)) return false
  }
  return result.ok === (result.failed.length === 0) && result.updated === pending.size
}

// delete 会按服务器收到请求时的文件夹决定是否永久删除。确认时还在收件箱的
// 行只能提交 trash，即使另一端刚把它移入回收站也不能升级为永久删除。
export async function submitMailDeletion(
  plan: { permanent: string[]; move: string[] },
  request: (ids: string[], action: "trash" | "delete") => Promise<BulkReceipt & { error?: string }>
) {
  const parts = [
    { ids: plan.move, action: "trash" },
    { ids: plan.permanent, action: "delete" },
  ] as const
  // 一组超时也要等另一组结束再刷新。分别校验，不能用另一组的 ID 抵消缺失项。
  const results = await Promise.allSettled(
    parts
      .filter(({ ids }) => ids.length)
      .map(async ({ ids, action }) => {
        const result = await request(ids, action)
        if (!matchesBulkReceipt(ids, result))
          throw new Error("无法确认批量操作结果，请刷新列表后核对。")
        return result
      })
  )
  const receipts = results.map((result) => {
    if (result.status === "rejected") throw result.reason
    return result.value
  })
  return {
    ok: receipts.every((item) => item.ok),
    updated: receipts.reduce((sum, item) => sum + item.updated, 0),
    failed: receipts.flatMap((item) => item.failed),
    missing: receipts.flatMap((item) => item.missing),
    error: receipts
      .map((item) => item.error)
      .filter(Boolean)
      .join("；"),
  }
}

export type MailReadAction =
  | { mailboxId: string; folder: string }
  | { ids: string[]; externalAccountId?: string; mailboxId?: string }

// read-all 只接受具体邮箱和文件夹。搜索、星标、附件和聚合视图必须固定当前页的 ID。
// 只有未读筛选与整文件夹已读等价，沿用原来的跨页确认。
export function planMailRead({
  view,
  mailboxId,
  aggregate,
  folder,
  query,
  filter,
  externalAccountId,
  rows,
}: {
  view: string
  mailboxId: string
  aggregate: boolean
  folder: string
  query: string | undefined
  filter: MailFilter
  externalAccountId?: string
  rows: readonly Pick<MailMessage, "id" | "isRead">[]
}): MailReadAction | undefined {
  if (query === undefined) return
  if (view === "external") {
    if (!externalAccountId) return
  } else {
    if (!aggregate && !mailboxId) return
    if (view === "folder") {
      if (!folder) return
      if (!aggregate && query === "" && (filter === "all" || filter === "unread")) {
        return { mailboxId, folder }
      }
    } else if (view !== "label" && view !== "starred") return
  }
  const ids = [
    ...new Set(rows.filter((row) => row.isRead === false && row.id).map((row) => row.id)),
  ]
  if (!ids.length) return
  return view === "external" ? { ids, externalAccountId } : aggregate ? { ids } : { ids, mailboxId }
}

// 当前页至多 50 封，低于批量接口的 200 封上限。missing 未实际写入，不能计入成功。
export async function markMailPageRead(
  ids: string[],
  request: (ids: string[], action: "read", externalAccountId?: string) => Promise<BulkReceipt>,
  externalAccountId?: string
) {
  if (!ids.length) return { count: 0, remaining: 0, missing: 0 }
  const result = await request(ids, "read", externalAccountId)
  if (!matchesBulkReceipt(ids, result)) {
    throw new Error("无法确认批量操作结果，请刷新列表后核对。")
  }
  return { count: result.updated, remaining: result.failed.length, missing: result.missing.length }
}

export type MailReaderAnchor = { scope: object; id: string; order: string[] }

// 未读筛选下自动已读会让当前行消失，星标筛选下取消星标也是如此。
// 仅用打开时的 ID 顺序定位方向，跳过已移除的邻居，始终返回当前页的新数据。
export function mailReaderNeighbors<T extends { id: string }>(
  rows: readonly T[],
  id: string | null,
  scope: object,
  anchor?: MailReaderAnchor
): { previousMessage?: T; nextMessage?: T } {
  if (!id || !rows.length) return {}
  const index = rows.findIndex((row) => row.id === id)
  if (index >= 0) return { previousMessage: rows[index - 1], nextMessage: rows[index + 1] }
  if (anchor?.scope !== scope || anchor.id !== id) return {}
  const { order } = anchor
  const original = order.indexOf(id)
  if (original < 0) return {}
  const current = new Map(rows.map((row) => [row.id, row]))
  function neighbor(step: number) {
    for (let i = original + step; i >= 0 && i < order.length; i += step) {
      const row = current.get(order[i])
      if (row) return row
    }
  }
  return { previousMessage: neighbor(-1), nextMessage: neighbor(1) }
}

type MenuRow = { id: string; mailboxId?: string; externalAccountId?: string; folder: string }

// 右键会同时打开阅读器。自动已读、标签编辑和列表刷新都可能发生在菜单打开后。
// 只使用当前页同一位置的最新行，切页、换账号或移入回收站后旧菜单即失效。
export function currentMailMenuRow<T extends MenuRow>(
  menu: { scope: object; message: MenuRow } | null,
  scope: object,
  rows: readonly T[],
  readDetail?: T
) {
  if (!menu || menu.scope !== scope) return
  const original = menu.message
  const row = rows.find((item) => item.id === original.id) ?? readDetail
  if (
    row?.id === original.id &&
    row.mailboxId === original.mailboxId &&
    row.externalAccountId === original.externalAccountId &&
    row.folder === original.folder
  )
    return row
}

// “下一封未读”只在本页循环。自动已读移除当前行后，先沿打开时的顺序继续，
// 再从新列表顶部查找（包括新到邮件）。手动标未读不能跳回自身。
export function nextUnreadOnPage<T extends Pick<MailMessage, "id" | "isRead" | "folder">>(
  rows: readonly T[],
  id: string | null,
  scope: object,
  anchor?: MailReaderAnchor
) {
  if (!id) return
  const unread = (row: T) => row.id !== id && row.isRead === false && row.folder !== "Drafts"
  const index = rows.findIndex((row) => row.id === id)
  if (index >= 0) return rows.find((row, i) => i > index && unread(row)) ?? rows.find(unread)
  if (anchor?.scope !== scope || anchor.id !== id) return
  const original = anchor.order.indexOf(id)
  if (original < 0) return
  const candidates = new Map(rows.filter(unread).map((row) => [row.id, row]))
  for (let i = original + 1; i < anchor.order.length; i++) {
    const row = candidates.get(anchor.order[i])
    if (row) return row
  }
  return rows.find(unread)
}

// 会话由服务端按时间升序排列。先展示正在读的邮件附近的几封，靠近首尾时
// 由另一侧补足。直接保留原行，跨页打开草稿时仍需它的 folder 和 mailboxId。
export function readerThreadWindow<T extends { id: string }>(
  items: readonly T[],
  selectedId: string,
  limit: number
) {
  const index = items.findIndex((item) => item.id === selectedId)
  if (index < 0 || items.length < 2) return { rows: [], remaining: 0 }
  const count = Math.min(limit, items.length - 1)
  const start = Math.max(0, Math.min(index - Math.ceil(count / 2), items.length - count - 1))
  const rows = items.slice(start, index).concat(items.slice(index + 1, start + count + 1))
  return { rows, remaining: items.length - 1 - count }
}

// 会话与当前页的排序和范围不同。只统计其他未读来信，跳过草稿，
// 优先从当前邮件往后阅读，末尾再回到最早的未读项。
export function threadUnread<T extends Pick<MailMessage, "id" | "folder" | "isRead">>(
  rows: readonly T[],
  selectedId: string
) {
  let first: T | undefined
  let next: T | undefined
  let count = 0
  let found = false
  for (const row of rows) {
    if (row.id === selectedId) {
      found = true
      continue
    }
    if (row.isRead !== false || row.folder === "Drafts") continue
    count++
    first ??= row
    if (found) next ??= row
  }
  return found ? { count, next: next ?? first } : { count: 0, next: undefined }
}
