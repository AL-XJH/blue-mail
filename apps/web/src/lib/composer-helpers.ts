import type { Editor } from "@tiptap/core"

import {
  htmlContainsMeaningfulContent,
  plainTextToHtml,
  sanitizeComposerHtml,
  type ComposerValue,
} from "@/components/mail-content"
import type { InsertDialogState } from "@/components/mail-composer-parts"
import type { ComposeDraft } from "./compose-types"
import { quotedHtmlText } from "./mail-html-text"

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
  ["#293bc7", "群青"],
  ["#16a34a", "绿色"],
  ["#9333ea", "紫色"],
] as const
export const composerHighlightColors = [
  ["transparent", "无高亮"],
  ["#fef3c7", "黄色"],
  ["#dcfce7", "绿色"],
  ["#e0e4ff", "群青"],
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

const fontAliases: Record<string, string> = {
  helvetica: "Arial",
  "helvetica neue": "Arial",
  times: "Times New Roman",
  courier: "Courier New",
  msyh: "Microsoft YaHei",
}

export function normalizeFontName(value: string) {
  const cleaned = value.replace(/["']/g, "").split(",")[0]?.trim() || ""
  if (!cleaned || cleaned === "默认字体") return ""
  if (/microsoft yahei/i.test(cleaned) || cleaned.includes("微软雅黑")) return "Microsoft YaHei"
  const lower = cleaned.toLowerCase()
  const exact = composerFontOptions.find((font) => font.toLowerCase() === lower)
  if (exact) return exact
  // 只接受完整别名，粘贴或草稿中的 Constructor 等字体名不能命中原型属性。
  return Object.hasOwn(fontAliases, lower) ? fontAliases[lower] : ""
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
 * 正文一旦放进编辑器就会被压成单列、颜色和列宽全丢。文末原信单独用
 * 只读 iframe 渲染，发信时再把原始 HTML 拼回去。
 */
function isQuotedMailHeader(text: string | null | undefined) {
  return QUOTED_MAIL_HEADER_RE.test(text || "")
}

// 抬头最多向前合并几个同级节点，以及单个节点可视为抬头的最大文本长度。
const QUOTED_HEADER_MAX_SIBLINGS = 4
const QUOTED_HEADER_MAX_TEXT_LENGTH = 200

// 只跳过排版空白和注释。previousElementSibling 会越过没有段落标签的答复。
function previousContent(node: ChildNode | null) {
  while (
    node &&
    (node.nodeType === Node.COMMENT_NODE ||
      (node.nodeType === Node.TEXT_NODE && !node.textContent?.trim()))
  )
    node = node.previousSibling
  return node
}

/**
 * Outlook 等客户端把「原始邮件」抬头放在 blockquote 前面的同级节点里，
 * 这里向前找抬头，找到后把抬头到引用块之间的节点一并算作引用。
 */
export function quotedHeaderSiblings(quote: Element) {
  if (isQuotedMailHeader(quote.textContent)) return []
  const siblings: Element[] = []
  let sibling = previousContent(quote.previousSibling)
  while (sibling instanceof Element && siblings.length < QUOTED_HEADER_MAX_SIBLINGS) {
    // 前一个引用块说明这里已经是另一段引用，不能再往前吞并。
    if (sibling.tagName === "BLOCKQUOTE" || sibling.querySelector("blockquote")) return []
    siblings.unshift(sibling)
    const text = sibling.textContent || ""
    if (isQuotedMailHeader(text)) return siblings
    // 抬头通常只有几行 From/Sent 信息，大段文字视为正常正文。
    if (text.trim().length > QUOTED_HEADER_MAX_TEXT_LENGTH) return []
    sibling = previousContent(sibling.previousSibling)
  }
  return []
}

// 只读区会在保存时拼到正文末尾。沿最末层容器找到连续的引用和抬头，
// 遇到答复就停止，穿插在答复中的引用由编辑器按原顺序保留。
function trailingQuotedNodes(body: HTMLElement) {
  let node = previousContent(body.lastChild)
  while (node instanceof Element && node.tagName !== "BLOCKQUOTE") {
    node = previousContent(node.lastChild)
  }
  const nodes: Element[] = []
  while (node instanceof Element && node.tagName === "BLOCKQUOTE") {
    nodes.push(node, ...quotedHeaderSiblings(node).reverse())
    node = previousContent(nodes[nodes.length - 1].previousSibling)
  }
  return nodes.reverse()
}

// 重开时服务器只返回完整正文。仅复用本应用生成的单个尾部引用，
// 要求两种格式的抬头一致，且后面每一行都带引用标记。
function savedQuoteText(nodes: Element[], text?: string) {
  if (!text || nodes.length !== 1) return
  const quote = nodes[0]
  if (quote.tagName !== "BLOCKQUOTE" || quote !== quote.ownerDocument.body.lastChild) return
  const heading = quote.firstElementChild
  if (heading?.tagName !== "P" || !isQuotedMailHeader(heading.textContent)) return
  const header = Array.from(heading.childNodes, (node) =>
    node.nodeName === "BR" ? "\n" : node.textContent
  ).join("")
  const plain = text.replace(/\r\n/g, "\n")
  const start = plain.lastIndexOf(`${header}\n\n> `)
  if (start < 0 || (start > 0 && plain.slice(start - 2, start) !== "\n\n")) return
  if (/\n(?!> )/.test(plain.slice(start + header.length + 2))) return
  return plain.slice(start)
}

export function splitQuotedComposerHtml(
  html: string,
  source?: Pick<ComposeDraft, "text" | "quotedText">
): {
  html: string
  quotedHtml: string
  quotedText: string
} {
  const raw = html || ""
  if (!raw.trim() || typeof window === "undefined") {
    return { html: raw, quotedHtml: "", quotedText: "" }
  }
  const doc = new DOMParser().parseFromString(`<body>${raw}</body>`, "text/html")
  const quotedNodes = trailingQuotedNodes(doc.body)
  if (!quotedNodes.length) return { html: raw, quotedHtml: "", quotedText: "" }
  const quotedHtml = quotedNodes.map((node) => node.outerHTML).join("")
  const quotedText =
    source?.quotedText ??
    savedQuoteText(quotedNodes, source?.text) ??
    quotedNodes.map(quotedHtmlText).filter(Boolean).join("\n\n")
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
