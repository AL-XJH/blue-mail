import DOMPurify from "dompurify"
import { editableQuoteClass } from "./compose-draft-body"
import { quotedHeaderSiblings } from "./composer-helpers"
import { readBodyText } from "./mail-html-text"

const textOptions = { WHOLE_DOCUMENT: false, RETURN_DOM: true } as const

function retainVisibleText(node: Element, inheritedHidden = false): boolean {
  const style = node.hasAttribute("style") ? (node as HTMLElement).style : undefined
  if (
    style?.display.toLowerCase() === "none" ||
    style?.getPropertyValue("content-visibility").toLowerCase() === "hidden"
  ) {
    node.remove()
    return false
  }
  const visibility = style?.visibility.toLowerCase()
  const hidden =
    visibility === "hidden" || visibility === "collapse"
      ? true
      : visibility === "visible" || visibility === "initial"
        ? false
        : inheritedHidden
  // visibility 可由子元素恢复。仅移除隐藏层的直属文字，保留可见后代和行列结构。
  for (let child = node.firstChild; child;) {
    const next = child.nextSibling
    if (child instanceof Element) retainVisibleText(child, hidden)
    else if (hidden && child.nodeType === Node.TEXT_NODE) child.remove()
    child = next
  }
  return true
}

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
  return retainVisibleText(body) ? readBodyText(body) : ""
}
