import DOMPurify from "dompurify"
import { editableQuoteClass } from "./compose-draft-body"
import { quotedHeaderSiblings } from "./composer-helpers"
import { readBodyText } from "./mail-html-text"

const textOptions = { WHOLE_DOCUMENT: false, RETURN_DOM: true } as const

// 模板只插入纯文本。沿用草稿的自写引用标记，过滤所有原信引用，不把
// 净化后的惰性 DOM 重新序列化、解析或挂到页面中。
export function templateText(html?: string, plain?: string | null) {
  const text = plain ?? ""
  if (!html) return text
  const clean: unknown = DOMPurify.sanitize(html, textOptions)
  const body =
    typeof clean === "string" ? new DOMParser().parseFromString(clean, "text/html").body : clean
  if (!(body instanceof Element)) return ""
  const quotes = body.querySelectorAll("blockquote")
  // 只在 HTML 是空壳时回退。先判断再移除隐藏内容，不能从备用正文带回隐藏文字或原信。
  if (!quotes.length && text.trim() && !body.textContent?.trim() && !body.querySelector("img, hr"))
    return text
  const originals = new Set<Element>()
  for (const quote of quotes) {
    if (quote.classList.contains(editableQuoteClass) || quote.parentElement?.closest("blockquote"))
      continue
    for (const header of quotedHeaderSiblings(quote)) originals.add(header)
    originals.add(quote)
  }
  originals.forEach((node) => node.remove())
  body.querySelectorAll("style, title, template, [hidden]").forEach((node) => node.remove())
  body.querySelectorAll<HTMLElement>("[style]").forEach((node) => {
    // CSS 关键字不区分大小写，CSSOM 可能仍保留原拼写。只读内联声明，
    // 不把草稿挂到页面上计算样式。
    const style = node.style
    if (!style) return
    const visibility = style.visibility.toLowerCase()
    if (
      style.display.toLowerCase() === "none" ||
      visibility === "hidden" ||
      visibility === "collapse" ||
      style.getPropertyValue("content-visibility").toLowerCase() === "hidden"
    )
      node.remove()
  })
  return readBodyText(body)
}
