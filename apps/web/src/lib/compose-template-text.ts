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
  // 只在 HTML 是空壳时回退。先判断再跳过隐藏内容，不能从备用正文带回隐藏文字或原信。
  if (
    !split?.quotedHtml &&
    text.trim() &&
    !body.textContent?.trim() &&
    !body.querySelector("img, hr")
  )
    return text
  return visibleText(body)
}

function hidden(node: Element) {
  const tag = node.localName
  if (tag === "style" || tag === "title" || tag === "template" || node.hasAttribute("hidden"))
    return true
  // CSSOM 可能保留关键字原拼写。只读内联声明，不把草稿挂到页面上计算样式。
  if (!node.hasAttribute("style")) return false
  const style = (node as HTMLElement).style
  if (!style) return false
  const visibility = style.visibility.toLowerCase()
  return (
    style.display.toLowerCase() === "none" ||
    visibility === "hidden" ||
    visibility === "collapse" ||
    style.getPropertyValue("content-visibility").toLowerCase() === "hidden"
  )
}

function hasVisibleSibling(cell: Element) {
  for (let next = cell.nextElementSibling; next; next = next.nextElementSibling) {
    if (!hidden(next)) return true
  }
  return false
}

const blockElements = new Set([
  "p",
  "div",
  "blockquote",
  "pre",
  "li",
  "tr",
  "h1",
  "h2",
  "h3",
  "h4",
  "h5",
  "h6",
])

// 按阅读顺序遍历，避免给每个分隔符创建 DOM 文本节点。借助父节点回溯，
// 深层嵌套也无需递归。
function visibleText(body: Element) {
  const parts: string[] = []
  let lineHasText = false
  function separate(separator: string) {
    parts.push(separator)
    lineHasText = false
  }
  function appendSeparator(element: Element) {
    const tag = element.localName
    if (tag === "br" || blockElements.has(tag)) separate("\n")
    else if ((tag === "td" || tag === "th") && hasVisibleSibling(element)) separate("\t")
  }
  let node: Node | null = body.firstChild
  while (node) {
    if (node.nodeType === Node.TEXT_NODE) {
      const text = node.nodeValue ?? ""
      parts.push(text)
      const lastBreak = Math.max(text.lastIndexOf("\n"), text.lastIndexOf("\r"))
      lineHasText = (lastBreak < 0 && lineHasText) || !!text.slice(lastBreak + 1).trim()
    } else if (node instanceof Element && !hidden(node)) {
      // 处理块之前的内联文本。刚换行或进入新单元格时无需再换行。
      if (lineHasText && (blockElements.has(node.localName) || node.localName === "table")) {
        separate("\n")
      }
      if (node.firstChild) {
        node = node.firstChild
        continue
      }
      appendSeparator(node)
    }
    while (!node.nextSibling) {
      const parent: Element | null = node.parentElement
      if (!parent || parent === body) return parts.join("").trim()
      appendSeparator(parent)
      node = parent
    }
    node = node.nextSibling
  }
  return parts.join("").trim()
}
