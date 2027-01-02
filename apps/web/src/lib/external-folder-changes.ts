import type { ExternalImapFolder } from "./api-types"

export const externalFolderLimit = 500

export function isExternalInbox(item: ExternalImapFolder) {
  const name = item.name.trim().toLowerCase()
  return item.role?.toLowerCase() === "inbox" || name === "inbox" || name === "收件箱"
}

// 排序和隐藏分别覆盖整份设置。移动隐藏项不改变隐藏集合，取消最后一个隐藏项则必须传 []。
export function externalFolderChanges(original: ExternalImapFolder[], items: ExternalImapFolder[]) {
  const hidden = items.filter((item) => item.hidden).map((item) => item.name)
  const previous = new Set(original.filter((item) => item.hidden).map((item) => item.name))
  const reordered = items.some((item, index) => original[index]?.name !== item.name)
  const visibilityChanged =
    hidden.length !== previous.size || hidden.some((name) => !previous.has(name))
  return {
    hiddenCount: hidden.length,
    order: reordered ? items.map((item) => item.name) : undefined,
    hidden: visibilityChanged ? hidden : undefined,
  }
}

// 回读可能只确认了两步保存中的一步，只把用户实际修改的顺序/开关带到新基线。
export function rebaseExternalFolderDraft(
  original: ExternalImapFolder[],
  draft: ExternalImapFolder[],
  latest: ExternalImapFolder[]
) {
  const changes = externalFolderChanges(original, draft)
  if (!changes.order && !changes.hidden) return null
  const previous = new Map(original.map((item) => [item.name, item]))
  const edited = new Map(draft.map((item) => [item.name, item]))
  const available = new Map(latest.map((item) => [item.name, item]))
  const ordered = changes.order
    ? [
        ...draft.flatMap((item) => {
          const current = available.get(item.name)
          return current ? [current] : []
        }),
        ...latest.filter((item) => !edited.has(item.name)),
      ]
    : latest
  const next = ordered.map((item) => {
    const before = previous.get(item.name)
    const change = edited.get(item.name)
    return before && change && !!before.hidden !== !!change.hidden
      ? { ...item, hidden: change.hidden }
      : item
  })
  const remaining = externalFolderChanges(latest, next)
  return remaining.order || remaining.hidden ? next : null
}

export function sameFolderNames(actual: unknown, expected: string[]) {
  return (
    Array.isArray(actual) &&
    actual.length === expected.length &&
    expected.every((name, i) => actual[i] === name)
  )
}
