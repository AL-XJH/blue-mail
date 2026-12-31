import type { QueryClient } from "@tanstack/react-query"
import { requireMailMutationReceipt } from "./mail-mutation-revisions"
import type { ListResponse, MailFolder, MailLabel } from "./api-types"

// 拖拽期间同步进来的新标签不在提交顺序里。按 ID 取走已排序的项，
// 剩下的按原顺序追加，避免逐个在整个排序数组里查找。
export function reorderMailLabels(items: readonly MailLabel[], labelIds: readonly string[]) {
  const remaining = new Map(items.map((item) => [item.id, item]))
  const ordered: MailLabel[] = []
  labelIds.forEach((id, index) => {
    const item = remaining.get(id)
    if (!item) return
    remaining.delete(id)
    const sortOrder = index + 1
    ordered.push(item.sortOrder === sortOrder ? item : { ...item, sortOrder })
  })
  return [...ordered, ...remaining.values()]
}

// 侧栏的 ID 直接用于打开、排序和删除。创建接口也可能返回同名的已有标签。
export function confirmMailLabel(
  client: QueryClient,
  mailboxId: string,
  label: MailLabel,
  expectedId?: string
) {
  if (
    !mailboxId ||
    label?.mailboxId !== mailboxId ||
    typeof label.id !== "string" ||
    !label.id.trim() ||
    (expectedId !== undefined && label.id !== expectedId) ||
    typeof label.name !== "string" ||
    !label.name.trim()
  )
    throw new Error("无法确认标签操作结果，请刷新后核对。")
  const key = ["labels", mailboxId] as const
  void client.cancelQueries({ queryKey: key, exact: true })
  patchMailSidebar<MailLabel>(client, key, (items) => {
    const index = items.findIndex((item) => item.id === label.id)
    if (index < 0) return [...items, label]
    const next = items.slice()
    next[index] = { ...next[index], ...label }
    return next
  })
}

// 回滚只恢复本次写入的数据。目录刷新期间的请求状态变化不影响回滚，
// 但新数据、其他编辑和重新创建的缓存必须保留。
export function patchMailSidebar<T>(
  client: QueryClient,
  key: readonly ["folders" | "labels", string] | readonly ["mail-external-accounts"],
  update: (items: T[]) => T[]
) {
  const cache = client.getQueryCache()
  const query = cache.find<ListResponse<T>>({ queryKey: key, exact: true })
  if (!query) return
  const before = query.state
  if (before.status !== "success" || !before.data?.items) return
  const original = before.data
  client.setQueryData(
    key,
    { ...original, items: update(original.items) },
    {
      updatedAt: before.dataUpdatedAt,
    }
  )
  const patched = query.state
  return () => {
    const current = query.state
    if (
      cache.get(query.queryHash) !== query ||
      current.dataUpdateCount !== patched.dataUpdateCount ||
      current.data !== patched.data
    )
      return
    client.setQueryData(key, original, { updatedAt: before.dataUpdatedAt })
  }
}

// 新建/重命名后立即切换目录时，导航校验必须已能在原邮箱中找到新名称。
// 同一 ID 的行可能已被同步事件提前写入，不能再追加一份。
export function confirmMailFolder(
  client: QueryClient,
  mailboxId: string,
  folder: MailFolder,
  expectedId?: string
) {
  if (
    !mailboxId ||
    typeof folder?.id !== "string" ||
    !folder.id.trim() ||
    (expectedId !== undefined && folder.id !== expectedId) ||
    typeof folder.name !== "string" ||
    !folder.name.trim()
  )
    throw new Error("无法确认文件夹操作结果，请刷新后核对。")
  const key = ["folders", mailboxId] as const
  void client.cancelQueries({ queryKey: key, exact: true })
  patchMailSidebar<MailFolder>(client, key, (items) => {
    const index = items.findIndex((item) => item.id === folder.id)
    if (index < 0) return [...items, folder]
    const next = items.slice()
    next[index] = folder
    return next
  })
  return folder
}

// 服务端会剔除已失效的账号。只有完整回显本次顺序才算本地排序已确认。
export function requireExternalOrderReceipt(
  receipt: { ok: boolean; accountIds: string[] } | null | undefined,
  requested: string[]
) {
  requireMailMutationReceipt(receipt)
  const ids = receipt?.accountIds
  if (
    !Array.isArray(ids) ||
    ids.length !== requested.length ||
    requested.some((id, i) => ids[i] !== id)
  )
    throw new Error("无法确认外部邮箱排序，请刷新后核对。")
}
