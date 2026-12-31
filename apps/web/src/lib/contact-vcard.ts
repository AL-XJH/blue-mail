import type { Contact } from "@/lib/api-types"

const lineBreaks = /\r\n?|[\n\u2028\u2029]/g

// 姓名是单行字段。旧版名片把 Unicode 行、段落分隔符也编码成了换行。
export function singleLineContactName(value: string) {
  return value.replace(lineBreaks, " ")
}

// RFC 6350 §3.2：每行最多 75 个 UTF-8 字节，续行首空格也算一个字节。
function property(key: string, value: string) {
  const escaped = value
    .replace(/[\\,;]/g, "\\$&")
    .replace(lineBreaks, "\\n")
    .replace(/(?!\t)\p{Cc}/gu, "")
  let line = key + ":"
  let bytes = line.length
  for (const char of escaped) {
    const code = char.codePointAt(0)!
    const width = code < 128 ? 1 : code < 2048 ? 2 : code < 65536 ? 3 : 4
    if (bytes + width > 75) {
      line += "\r\n "
      bytes = 1
    }
    line += char
    bytes += width
  }
  return line + "\r\n"
}

export function contactsToVCard(
  contacts: readonly Pick<Contact, "email" | "name" | "note">[],
  includeNotes = false
) {
  return contacts
    .map(
      ({ email, name, note }) =>
        "BEGIN:VCARD\r\nVERSION:4.0\r\n" +
        property("FN", singleLineContactName(name || email)) +
        property("EMAIL", email) +
        (includeNotes && note ? property("NOTE", note) : "") +
        "END:VCARD\r\n"
    )
    .join("")
}
