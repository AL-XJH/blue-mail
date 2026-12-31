import { singleLineContactName } from "./contact-vcard"
import { contactProblems, type ContactDraft } from "./profile-contact-input"

// 读取 Blue Mail 导出的 UTF-8 文本名片。未知字段（包括照片和外部 URL）不参与导入。
export async function readContactFile(file: File) {
  if (file.size > 2 * 1024 * 1024) throw new Error("文件不能超过 2 MB")
  let text: string
  try {
    text = new TextDecoder("utf-8", { fatal: true }).decode(await file.arrayBuffer())
  } catch {
    throw new Error("文件读取失败，请选择 UTF-8 编码的 vCard 文件")
  }
  const unique = new Map<string, ContactDraft | null>()
  let card: Map<string, string> | undefined
  let invalid = false
  let skipped = 0
  let count = 0
  const malformed = "无法识别完整名片，请检查 vCard 文件"
  // 先拼接折行，再解析转义。备注中的换行和 BEGIN:VCARD 不能生成额外联系人。
  const lines = text
    .replace(/\r\n?/g, "\n")
    .replace(/\n[ \t]/g, "")
    .split("\n")
  for (const line of lines) {
    if (!line) continue
    if (/^BEGIN:VCARD$/i.test(line)) {
      if (card) throw new Error(malformed)
      if (++count > 500) throw new Error("每个文件最多支持 500 张名片")
      card = new Map()
      invalid = false
      continue
    }
    if (!card) throw new Error(malformed)
    if (/^END:VCARD$/i.test(line)) {
      const email = (card.get("EMAIL") ?? "").trim().toLowerCase()
      const draft = {
        email,
        name: singleLineContactName(card.get("FN") ?? "").trim() || email,
        note: card.get("NOTE")?.trim() ?? "",
      }
      if (
        invalid ||
        !["3.0", "4.0"].includes(card.get("VERSION") ?? "") ||
        Object.values(contactProblems(draft)).some(Boolean)
      ) {
        skipped++
      } else if (unique.has(email)) {
        const earlier = unique.get(email)
        // 同邮箱的两张名片内容不同，无法决定保留哪一份，均跳过。
        if (earlier && (draft.name !== earlier.name || draft.note !== earlier.note)) {
          unique.set(email, null)
          skipped++
        }
        skipped++
      } else {
        unique.set(email, draft)
      }
      card = undefined
      continue
    }
    const colon = line.indexOf(":")
    if (colon <= 0) {
      invalid = true
      continue
    }
    const [property, ...parameters] = line.slice(0, colon).toUpperCase().split(";")
    const key = property.split(".").at(-1)!
    if (!["EMAIL", "NOTE", "FN", "VERSION"].includes(key)) continue
    if (
      card.has(key) ||
      parameters.some(
        (parameter) => !/^(TYPE=.+|CHARSET=UTF-8|VALUE=TEXT|PREF=\d+)$/.test(parameter)
      )
    ) {
      invalid = true
      continue
    }
    const value = line
      .slice(colon + 1)
      .replace(/\\([nN\\,;])/g, (_, char) => (char === "n" || char === "N" ? "\n" : char))
    card.set(key, value)
  }
  if (card || !count) throw new Error(malformed)
  return { items: Array.from(unique.values()).filter((item) => item !== null), skipped }
}
