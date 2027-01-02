import { plainTextComposerValue, sanitizeComposerHtml } from "@/components/mail-content"
import type { ComposeDraft } from "./compose-types"
import { splitQuotedComposerHtml } from "./composer-helpers"
import { htmlTextSource, readBodyText } from "./mail-html-text"

export const editableQuoteClass = "blue-mail-compose-quote"

// 只移除已确认的完整文末引用和保存时添加的两个换行，答复沿用原始纯文本。
function draftTextWithoutQuote(text: string | undefined, quotedText: string) {
  if (text === undefined || !quotedText) return
  if (text === quotedText) return ""
  const suffix = `\n\n${quotedText}`
  if (text.endsWith(suffix)) return text.slice(0, -suffix.length)
  // 引用识别会规范化 CRLF。映射回原串边界，保留答复原本的换行形式。
  const plain = text.replace(/\r\n/g, "\n")
  const quote = quotedText.replace(/\r\n/g, "\n")
  if (plain === quote) return ""
  const normalizedSuffix = `\n\n${quote}`
  if (!plain.endsWith(normalizedSuffix)) return
  const length = plain.length - normalizedSuffix.length
  let end = 0
  for (let offset = 0; offset < length; offset++) {
    end += text[end] === "\r" && text[end + 1] === "\n" ? 2 : 1
  }
  return text.slice(0, end)
}

// 编辑器生成的引用属于正文。原邮件始终拼在正文之后，只拆分最后一个
// 自写引用之后的部分。原邮件内部也可能含有相同标记，不能把它移进编辑器。
export function splitDraftQuotes(html: string, source?: Pick<ComposeDraft, "text" | "quotedText">) {
  if (!/<blockquote/i.test(html)) return
  if (!html.includes(editableQuoteClass)) return splitQuotedComposerHtml(html, source)
  const { body } = new DOMParser().parseFromString(html, "text/html")
  let last: Element | undefined
  for (const quote of body.querySelectorAll("blockquote." + editableQuoteClass)) {
    if (quote.parentElement?.closest("blockquote")) continue
    last = quote
  }
  if (!last) return splitQuotedComposerHtml(html, source)
  // 引用也可以位于列表项中，保留整个顶层块及其前面的内容。
  while (last.parentElement && last.parentElement !== body) last = last.parentElement
  const tail = body.ownerDocument.createElement("div")
  while (last.nextSibling) tail.append(last.nextSibling)
  if (!tail.querySelector("blockquote")) return
  const split = splitQuotedComposerHtml(tail.innerHTML, source)
  return { ...split, html: body.innerHTML + split.html }
}

// 没有引用标签时不必构造整份文档查找 blockquote。这里只决定是否拆分，
// 所有进入编辑器的 HTML 仍走同一净化器。
export function prepareDraftBody(
  html?: string,
  text?: string,
  quotedText?: string,
  isDraft = false
) {
  const plain = () => ({
    body: plainTextComposerValue(text ?? ""),
    usePlainText: true,
    quotedHtml: "",
    quotedText: "",
  })
  if (!html) return plain()
  const split = splitDraftQuotes(html, { text, quotedText })
  const clean = sanitizeComposerHtml(split?.html ?? html)
  const source = clean ? htmlTextSource(clean) : null
  // 已拆出的文末引用会在保存时单独拼回，此时不能复用含引用的完整纯文本。
  const original = !split?.quotedHtml && text?.trim() ? text : undefined
  // 导入的草稿可能仅有空 HTML 外壳。仅有图片或分隔线的富文本也应保留。
  if (original && !/<(?:img|hr)[\s>]/i.test(clean) && !source?.textContent?.trim()) return plain()
  const originalBody =
    isDraft && split?.quotedHtml ? draftTextWithoutQuote(text, split.quotedText) : original
  return {
    // 重开草稿时保留原始换行、缩进和列分隔，实际编辑正文后由编辑器重新导出。
    body: {
      html: clean,
      text: isDraft && originalBody !== undefined ? originalBody : readBodyText(source),
    },
    usePlainText: false,
    quotedHtml: split?.quotedHtml ?? "",
    quotedText: split?.quotedText ?? "",
  }
}
