import type { ContactDraft } from "./profile-contact-input"

// 表格软件可能把引号内的文本也当作公式。单引号本身也要转义，避免往返时丢失。
const needsPrefix = /^[\s\p{Cc}\p{Cf}]*['=+@＝＋－＠-]/u
function cell(value: string) {
  const text = value.replace(/\r\n?|\n/g, "\r\n").replace(/"/g, '""')
  return '"' + (needsPrefix.test(text) ? "'" : "") + text + '"'
}

export function contactCsvHeader(includeNotes: boolean) {
  return includeNotes ? "姓名,邮箱,备注" : "姓名,邮箱"
}

export function readContactCell(value: string) {
  return value.startsWith("'") && needsPrefix.test(value.slice(1)) ? value.slice(1) : value
}

export function contactsToCsv(contacts: readonly ContactDraft[], includeNotes = false) {
  const rows = contacts.map(({ name, email, note }) => {
    const fields = [name || email, email]
    if (includeNotes) fields.push(note || "")
    return fields.map(cell).join(",")
  })
  return "\ufeff" + contactCsvHeader(includeNotes) + "\r\n" + rows.join("\r\n") + "\r\n"
}
