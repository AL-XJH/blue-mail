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

export function sameFolderNames(actual: unknown, expected: string[]) {
  return (
    Array.isArray(actual) &&
    actual.length === expected.length &&
    expected.every((name, i) => actual[i] === name)
  )
}
