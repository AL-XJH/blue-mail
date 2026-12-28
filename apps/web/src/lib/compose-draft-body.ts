import { plainTextComposerValue, sanitizeComposerHtml } from "@/components/mail-content"
import { splitQuotedComposerHtml } from "./composer-helpers"
import { stripHtml } from "./mail-html-text"

export const editableQuoteClass = "blue-mail-compose-quote"

// 编辑器生成的引用属于正文。原邮件始终拼在正文之后，只拆分最后一个
// 自写引用之后的部分。原邮件内部也可能含有相同标记，不能把它移进编辑器。
export function splitDraftQuotes(html: string) {
  if (!/<blockquote/i.test(html)) return
  if (!html.includes(editableQuoteClass)) return splitQuotedComposerHtml(html)
  const { body } = new DOMParser().parseFromString(html, "text/html")
  let last: Element | undefined
  for (const quote of body.querySelectorAll("blockquote." + editableQuoteClass)) {
    if (quote.parentElement?.closest("blockquote")) continue
    last = quote
  }
  if (!last) return splitQuotedComposerHtml(html)
  // 引用也可以位于列表项中，保留整个顶层块及其前面的内容。
  while (last.parentElement && last.parentElement !== body) last = last.parentElement
  const tail = body.ownerDocument.createElement("div")
  while (last.nextSibling) tail.append(last.nextSibling)
  if (!tail.querySelector("blockquote")) return
  const split = splitQuotedComposerHtml(tail.innerHTML)
  return { ...split, html: body.innerHTML + split.html }
}

// 没有引用标签时不必构造整份文档查找 blockquote。这里只决定是否拆分，
// 所有进入编辑器的 HTML 仍走同一净化器。纯文本从净化后的惰性 DOM 读取。
export function prepareDraftBody(html?: string, text?: string) {
  const plain = () => ({
    body: plainTextComposerValue(text ?? ""),
    usePlainText: true,
    quotedHtml: "",
    quotedText: "",
  })
  if (!html) return plain()
  const split = splitDraftQuotes(html)
  const clean = sanitizeComposerHtml(split?.html ?? html)
  const visible = clean ? stripHtml(clean) : ""
  // 导入的草稿可能仅有空 HTML 外壳。引用已拆出时，纯文本通常也包含整段引用，
  // 不能重复填入正文。仅有图片或分隔线的富文本也应保留。
  if (!visible && !split?.quotedHtml && text?.trim() && !/<(?:img|hr)[\s>]/i.test(clean))
    return plain()
  return {
    body: { html: clean, text: visible },
    usePlainText: false,
    quotedHtml: split?.quotedHtml ?? "",
    quotedText: split?.quotedText ?? "",
  }
}
