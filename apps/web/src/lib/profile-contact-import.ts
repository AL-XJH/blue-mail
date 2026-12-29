import { contactCsvHeader, readContactCell } from "./profile-contact-csv"
import { contactProblems, type ContactDraft } from "./profile-contact-input"

export async function readContactFile(file: File) {
  if (file.size > 2 * 1024 * 1024) throw new Error("文件不能超过 2 MB")
  let text: string
  try {
    text = new TextDecoder("utf-8", { fatal: true }).decode(await file.arrayBuffer())
  } catch {
    throw new Error("文件读取失败，请选择 UTF-8 编码的 vCard 或 CSV 文件")
  }
  const unique = new Map<string, ContactDraft | null>()
  let skipped = 0
  const collect = (draft: ContactDraft | null) => {
    if (!draft || Object.values(contactProblems(draft)).some(Boolean)) {
      skipped++
      return
    }
    const earlier = unique.get(draft.email)
    if (earlier === undefined) {
      unique.set(draft.email, draft)
      return
    }
    // 同一邮箱有冲突时连第一条也不导入，后续重复不能恢复该地址。
    if (earlier && (draft.name !== earlier.name || draft.note !== earlier.note)) {
      unique.set(draft.email, null)
      skipped++
    }
    skipped++
  }
  if (/\.csv$/i.test(file.name)) readCsv(text, collect)
  else readCards(text, collect)
  return { items: Array.from(unique.values()).filter((item) => item !== null), skipped }
}

function readCards(text: string, collect: (draft: ContactDraft | null) => void) {
  let card: Map<string, string> | undefined
  let invalid = false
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
        name: card.get("FN")?.trim() || email,
        note: card.get("NOTE")?.trim() ?? "",
      }
      collect(invalid || !["3.0", "4.0"].includes(card.get("VERSION") ?? "") ? null : draft)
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
}

// 按逻辑记录解析。带引号的字段允许换行和双写引号，不猜测损坏记录的边界。
function* csvRecords(source: string) {
  const text = source.replace(/\r\n?/g, "\n")
  let pos = 0
  let record = 0
  while (pos < text.length) {
    if (text[pos] === "\n") {
      pos++
      continue
    }
    const row: string[] = []
    record++
    if (record > 501) throw new Error("CSV 文件最多支持 500 条联系人记录")
    const invalid = () => new Error("CSV 第 " + record + " 条记录的引号格式错误（含表头）")
    while (true) {
      if (row.length >= 128) throw new Error("CSV 文件最多支持 128 列")
      if (text[pos] === '"') {
        const start = ++pos
        while (true) {
          pos = text.indexOf('"', pos)
          if (pos === -1) throw invalid()
          if (text[pos + 1] !== '"') break
          pos += 2
        }
        row.push(text.slice(start, pos).replace(/""/g, '"'))
        pos++
      } else {
        const start = pos
        while (pos < text.length && text[pos] !== "," && text[pos] !== "\n") {
          if (text[pos] === '"') throw invalid()
          pos++
        }
        row.push(text.slice(start, pos))
      }
      if (pos === text.length || text[pos] === "\n") break
      if (text[pos++] !== ",") throw invalid()
    }
    pos++
    yield row
  }
}

function readCsv(text: string, collect: (draft: ContactDraft) => void) {
  const rows = csvRecords(text)
  const header = rows.next().value
  if (!header) throw new Error("CSV 文件缺少表头")
  const keys = header.map((value) => value.trim().toLowerCase())
  function column(...names: string[]) {
    const index = keys.findIndex((key) => names.includes(key))
    if (keys.slice(index + 1).some((key) => names.includes(key))) {
      throw new Error("CSV 文件含有多个“" + names[0] + "”列，请只保留一列")
    }
    return index
  }
  const emailIndex = column(
    "邮箱",
    "邮箱地址",
    "电子邮件地址",
    "email",
    "e-mail",
    "email address",
    "e-mail address",
    "e-mail 1 - value",
    "email 1 - value"
  )
  if (emailIndex < 0) throw new Error("CSV 表头必须包含邮箱或 Email 列")
  const nameIndex = column("姓名", "名称", "name", "full name", "display name")
  const firstIndex = column("first name", "given name")
  const lastIndex = column("last name", "family name")
  const noteIndex = column("备注", "note", "notes")
  // 仅在导出格式的表头下还原表格文本前缀，第三方列不做猜测。
  const fromExport =
    header.length === (noteIndex < 0 ? 2 : 3) &&
    header.join(",") === contactCsvHeader(noteIndex >= 0)
  let count = 0
  for (const record of rows) {
    const row = fromExport ? record.map(readContactCell) : record
    count++
    if (row.length !== header.length) throw new Error("CSV 第 " + count + " 条数据的列数与表头不符")
    const email = row[emailIndex].trim().toLowerCase()
    const name =
      row[nameIndex]?.trim() || [row[firstIndex], row[lastIndex]].filter(Boolean).join(" ").trim()
    collect({ email, name: name || email, note: row[noteIndex]?.trim() ?? "" })
  }
  if (!count) throw new Error("CSV 文件没有联系人记录")
}
