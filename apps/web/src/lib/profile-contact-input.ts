import type { Contact } from "./api-types"

export type ContactDraft = Pick<Contact, "name" | "email" | "note">

// 与服务端 TrimSpace、validateDisplayText 一致，按 Unicode 码点计数。
function trimField(value: string) {
  let start = 0
  let end = value.length
  while (start < end && /\p{White_Space}/u.test(value[start])) start++
  while (end > start && /\p{White_Space}/u.test(value[end - 1])) end--
  return value.slice(start, end)
}

function textProblem(value: string, multiline: boolean) {
  const text = multiline ? value.replace(/[\r\n\t]/g, "") : value
  if (/[\p{Cc}\u061c\u200b-\u200f\u202a-\u202e\u2060\u2066-\u2069\ufeff\ufffd]/u.test(text))
    return "含有不支持的控制符或不可见字符"
  const limit = multiline ? 2000 : 120
  let count = 0
  for (const _char of value) {
    if (++count > limit) return multiline ? "备注最多 2000 个字符" : "姓名最多 120 个字符"
  }
}

function emailProblem(value: string) {
  const [local, domain, ...extra] = value.split("@")
  if (
    value.length > 320 ||
    extra.length ||
    !local ||
    !domain ||
    !/^[a-z0-9_%+-]+(?:\.[a-z0-9_%+-]+)*$/.test(local) ||
    domain.length > 253 ||
    domain.split(".").some((part) => !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(part))
  )
    return "请输入有效的邮箱地址"
}

export function contactProblems(draft: ContactDraft) {
  const email = trimField(draft.email).toLowerCase()
  return {
    name: textProblem(trimField(draft.name) || email, false),
    email: emailProblem(email),
    note: textProblem(trimField(draft.note), true),
  }
}
