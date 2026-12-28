import DOMPurify from "dompurify"
import { splitDraftQuotes } from "./compose-draft-body"

const textOptions = { WHOLE_DOCUMENT: false, RETURN_DOM: true } as const

// 模板只插入纯文本。复用草稿的引用拆分规则，不生成编辑器 HTML，也不把
// 净化后的惰性 DOM 重新序列化、解析或挂到页面中。
export function templateText(html?: string, plain?: string | null) {
  const text = plain ?? ""
  if (!html) return text
  const split = splitDraftQuotes(html)
  const clean: unknown = DOMPurify.sanitize(split?.html ?? html, textOptions)
  const body =
    typeof clean === "string" ? new DOMParser().parseFromString(clean, "text/html").body : clean
  if (!(body instanceof Element)) return ""
  // 只在 HTML 是空壳时回退。先判断再移除隐藏内容，不能从备用正文带回隐藏文字或原信。
  if (
    !split?.quotedHtml &&
    text.trim() &&
    !body.textContent?.trim() &&
    !body.querySelector("img, hr")
  )
    return text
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
  body.querySelectorAll("td, th").forEach((cell) => {
    if (cell.nextElementSibling) cell.append("\t")
  })
  body.querySelectorAll("br").forEach((node) => node.replaceWith("\n"))
  body
    .querySelectorAll("p, div, blockquote, pre, li, tr, h1, h2, h3, h4, h5, h6")
    .forEach((node) => node.append("\n"))
  return (body.textContent || "").trim()
}
