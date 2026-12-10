import type { Editor } from "@tiptap/core"

import {
  htmlContainsMeaningfulContent,
  plainTextToHtml,
  sanitizeComposerHtml,
  type ComposerValue,
} from "@/components/mail-content"
import type { InsertDialogState } from "@/components/mail-composer-parts"

export const composerFontOptions = [
  "Arial",
  "Georgia",
  "Times New Roman",
  "Courier New",
  "Microsoft YaHei",
]
const composerFontSizes = [
  { key: "2", label: "小号", px: 13 },
  { key: "3", label: "正文", px: 16 },
  { key: "4", label: "中号", px: 20 },
  { key: "5", label: "大号", px: 24 },
] as const
export const composerFontSizeOptions = composerFontSizes.map(
  ({ key, label }) => [key, label] as const
)
export const composerFontSizeValueByKey: Record<string, string> = Object.fromEntries(
  composerFontSizes.map(({ key, px }) => [key, `${px}px`] as const)
)
export const composerTextColors = [
  ["#111827", "默认"],
  ["#dc2626", "红色"],
  ["#2563eb", "蓝色"],
  ["#16a34a", "绿色"],
  ["#9333ea", "紫色"],
] as const
export const composerHighlightColors = [
  ["transparent", "无高亮"],
  ["#fef3c7", "黄色"],
  ["#dcfce7", "绿色"],
  ["#dbeafe", "蓝色"],
  ["#fce7f3", "粉色"],
] as const
export const composerEmojiOptions = [
  "😀",
  "😄",
  "😊",
  "🙂",
  "😉",
  "😍",
  "😘",
  "😎",
  "🤔",
  "👍",
  "👏",
  "🙏",
  "💪",
  "🎉",
  "🔥",
  "✨",
  "❤️",
  "✅",
  "📌",
  "📅",
  "☕",
  "💡",
  "🚀",
  "⭐",
]
export const composerMenuItemClass =
  "min-h-9 rounded-lg px-3 text-sm transition-colors data-[highlighted]:bg-primary/10 data-[highlighted]:font-semibold data-[highlighted]:text-foreground hover:bg-primary/10 hover:font-semibold hover:text-foreground"

export function normalizeFontName(value: string) {
  const cleaned = value.replace(/["']/g, "").split(",")[0]?.trim() || ""
  if (!cleaned || cleaned === "默认字体") return ""
  if (/microsoft yahei/i.test(cleaned) || cleaned.includes("微软雅黑")) return "Microsoft YaHei"
  const lower = cleaned.toLowerCase()
  const exact = composerFontOptions.find((font) => font.toLowerCase() === lower)
  if (exact) return exact
  // 只接受明确的别名，避免 Arial Black 被当成 Arial、"new" 被当成 Courier New。
  const aliases: Record<string, string> = {
    helvetica: "Arial",
    "helvetica neue": "Arial",
    times: "Times New Roman",
    courier: "Courier New",
    msyh: "Microsoft YaHei",
  }
  return aliases[lower] || ""
}

export function normalizeFontSize(value: string) {
  const cleaned = value.trim().toLowerCase()
  if (!cleaned) return ""
  if (composerFontSizeOptions.some(([size]) => size === cleaned)) return cleaned
  const px = fontSizeInPx(cleaned)
  if (px !== null) {
    // 归并到最接近的字号档位，避免下拉表、插入值和解析阈值各自维护。
    return composerFontSizes.reduce((closest, size) =>
      Math.abs(size.px - px) < Math.abs(closest.px - px) ? size : closest
    ).key
  }
  if (cleaned.includes("small")) return "2"
  if (cleaned.includes("large") || cleaned.includes("x-large")) return "5"
  if (cleaned.includes("medium") || cleaned.includes("normal")) return "3"
  return ""
}

const fontSizeUnitsInPx: Record<string, number> = {
  px: 1,
  pt: 96 / 72,
  em: 16,
  rem: 16,
  "%": 0.16,
}

/** 只解析「数字 + 可选单位」的完整值，避免裸 "px" 被 Number("") 当成 0。 */
function fontSizeInPx(value: string) {
  const match = /^(\d+(?:\.\d+)?|\.\d+)\s*(px|pt|em|rem|%)?$/.exec(value)
  if (!match) return null
  const amount = Number(match[1])
  const factor = fontSizeUnitsInPx[match[2] || "px"]
  if (!Number.isFinite(amount) || amount <= 0) return null
  return amount * factor
}

export function fontLabel(value: string) {
  const normalized = normalizeFontName(value)
  if (!normalized) return "默认字体"
  return normalized === "Microsoft YaHei" ? "微软雅黑" : normalized
}

export function fontSizeLabel(value: string) {
  const normalized = normalizeFontSize(value) || "3"
  return composerFontSizeOptions.find(([size]) => size === normalized)?.[1] || "正文"
}

export function normalizeInsertUrl(value: string, kind: InsertDialogState["kind"]) {
  const trimmed = value.trim()
  if (!trimmed) return ""
  const allowed =
    kind === "image"
      ? /^(https?:|cid:|data:image\/|\/(?![/\\]))/i
      : /^(https?:|mailto:|tel:|#|\/(?![/\\]))/i
  return allowed.test(trimmed) ? trimmed : `https://${trimmed}`
}

export function composerInitialHtml(defaultValue: string, defaultHtml?: string) {
  return (
    sanitizeComposerHtml(defaultHtml !== undefined ? defaultHtml : plainTextToHtml(defaultValue)) ||
    "<p></p>"
  )
}

export function composerValueFromEditor(editor: Editor): ComposerValue {
  const text = editor
    .getText({ blockSeparator: "\n" })
    .replace(/\u00a0/g, " ")
    .trimEnd()
  const html = sanitizeComposerHtml(editor.getHTML())
  if (!text.trim() && !htmlContainsMeaningfulContent(html)) return { text: "", html: "" }
  return { text, html: html || plainTextToHtml(text) }
}

const QUOTED_MAIL_HEADER_RE =
  /-{2,}\s*(?:原始邮件|原始郵件|转发邮件|轉寄郵件|Original Message|Forwarded Message)\s*-{2,}/i

/**
 * 把「原始邮件」引用块从正文 HTML 里拆出来。
 *
 * 富文本编辑器（tiptap）的 schema 里没有 table/style，newsletter 那种表格排版的
 * 正文一旦放进编辑器就会被压成单列、颜色和列宽全丢。所以引用块干脆不进编辑器：
 * 自己写的正文照常编辑，引用块用只读 iframe 原样渲染，发信时再把原始 HTML
 * 原封不动拼回去。
 */
function isQuotedMailHeader(text: string | null | undefined) {
  return QUOTED_MAIL_HEADER_RE.test(text || "")
}

// 抬头最多向前合并几个同级节点，以及单个节点可视为抬头的最大文本长度。
const QUOTED_HEADER_MAX_SIBLINGS = 4
const QUOTED_HEADER_MAX_TEXT_LENGTH = 200

/**
 * Outlook 等客户端把「原始邮件」抬头放在 blockquote 前面的同级节点里，
 * 这里向前找抬头，找到后把抬头到引用块之间的节点一并算作引用。
 */
function quotedHeaderSiblings(quote: Element) {
  const siblings: Element[] = []
  let sibling = quote.previousElementSibling
  for (let depth = 0; sibling && depth < QUOTED_HEADER_MAX_SIBLINGS; depth += 1) {
    // 前一个引用块说明这里已经是另一段引用，不能再往前吞并。
    if (sibling.tagName === "BLOCKQUOTE") return []
    siblings.unshift(sibling)
    const text = sibling.textContent || ""
    if (isQuotedMailHeader(text)) return siblings
    // 抬头通常只有几行 From/Sent 信息，大段文字视为正常正文。
    if (text.trim().length > QUOTED_HEADER_MAX_TEXT_LENGTH) return []
    sibling = sibling.previousElementSibling
  }
  return []
}

/** textContent 会把块级节点直接拼在一起，先补上换行再作为纯文本引用。 */
function quotedBlockText(root: Element) {
  const clone = root.cloneNode(true) as Element
  clone.querySelectorAll("br").forEach((br) => br.replaceWith("\n"))
  clone
    .querySelectorAll("p, div, li, tr, td, th, table, blockquote, h1, h2, h3, h4, h5, h6")
    .forEach((block) => block.append("\n"))
  return (clone.textContent || "")
    .replace(/[ \t]+\n/g, "\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim()
}

export function splitQuotedComposerHtml(html: string): {
  html: string
  quotedHtml: string
  quotedText: string
} {
  const raw = html || ""
  if (!raw.trim() || typeof window === "undefined") {
    return { html: raw, quotedHtml: "", quotedText: "" }
  }
  const doc = new DOMParser().parseFromString(`<body>${raw}</body>`, "text/html")
  // 应用自己只生成一个引用块，但导入的草稿可能有多个；全部拆出来，
  // 否则剩下的引用块会进入 tiptap 被重新解析变形。
  const quotedNodes: Element[] = []
  const seenNodes = new Set<Element>()
  const addQuotedNode = (node: Element) => {
    if (seenNodes.has(node)) return
    seenNodes.add(node)
    quotedNodes.push(node)
  }
  doc.body.querySelectorAll("blockquote").forEach((quote) => {
    if (quote.parentElement?.closest("blockquote")) return
    if (isQuotedMailHeader(quote.textContent)) {
      addQuotedNode(quote)
      return
    }
    const headerSiblings = quotedHeaderSiblings(quote)
    headerSiblings.forEach(addQuotedNode)
    // 找不到可确认的抬头时仍单独拆出引用块，避免它进入 tiptap 被静默降级。
    addQuotedNode(quote)
  })
  if (!quotedNodes.length) return { html: raw, quotedHtml: "", quotedText: "" }
  const quotedHtml = quotedNodes.map((node) => node.outerHTML).join("")
  const quotedText = quotedNodes.map(quotedBlockText).filter(Boolean).join("\n\n")
  quotedNodes.forEach((node) => node.remove())
  return { html: doc.body.innerHTML, quotedHtml, quotedText }
}

export function editorTextSelection(editor: Editor) {
  const { from, to, empty } = editor.state.selection
  if (empty) return ""
  return editor.state.doc.textBetween(from, to, " ").trim()
}

export function selectedImageAttributes(editor: Editor) {
  const attrs = editor.getAttributes("image") as { src?: string; alt?: string }
  return attrs.src ? attrs : null
}
