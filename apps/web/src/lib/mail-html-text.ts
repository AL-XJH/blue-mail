import DOMPurify from "dompurify"

// 项目的精简类型声明只覆盖字符串返回值。在此核对实际返回类型，兼容字符串实现。
const textOptions = { WHOLE_DOCUMENT: false, RETURN_DOM: true } as const
const nonText = "style, script, title, template, noscript"

function sanitizedBody(html: string) {
  // 直接读取 DOMPurify 净化后的惰性文档，避免序列化整封信再解析一次。
  // 不把节点插入当前页面或游离 div，以免图片、视频封面等触发外部请求。
  const clean: unknown = DOMPurify.sanitize(html, textOptions)
  const body =
    typeof clean === "string" ? new DOMParser().parseFromString(clean, "text/html").body : clean
  return body instanceof Element ? body : null
}

function removeNonText(body: Element) {
  // DOMPurify 允许正文内的样式。翻译判断和引用的纯文本部分都不应包含 CSS。
  body.querySelectorAll(nonText).forEach((node) => node.remove())
}

export function htmlTextSource(html: string) {
  const body = sanitizedBody(html)
  if (body) removeNonText(body)
  return body
}

// 从已净化并按用途过滤的正文读取文字。草稿与模板共用行列边界，
// 避免 textContent 将相邻单元格中的两个数拼成一个。
export function readBodyText(root: Element | null): string {
  if (!root) return ""
  const inCell = root.matches("td, th")
  let result = ""
  let text = ""
  // 只修剪正文或单元格两端的普通空白。整行拼好后再 trim 会吞掉首尾空列，
  // 单元格中的显式换行也要与段落末尾补的换行分开保留。
  function append(value: string) {
    result += (result ? text : text.trimStart()) + value
    text = ""
  }
  function visit(node: Element) {
    if (node.localName === "tr") {
      const cells = Array.from((node as HTMLTableRowElement).cells, readBodyText)
      append(cells.join("\t"))
      text = "\n"
      return
    }
    if (node.localName === "br") {
      if (inCell) append("\n")
      else text += "\n"
      return
    }
    // 表格行之间的 HTML 缩进不属于正文。
    const rowGroup = node.matches("table, thead, tbody, tfoot")
    for (const child of node.childNodes) {
      if (child instanceof Element) visit(child)
      else if (!rowGroup && child.nodeType === Node.TEXT_NODE) text += child.nodeValue
    }
    if (node.matches("p, div, blockquote, pre, li, h1, h2, h3, h4, h5, h6")) text += "\n"
  }
  visit(root)
  return result ? result + text.trimEnd() : text.trim()
}

// 仅供按需加载的阅读器和写信组件使用，避免普通列表格式化引入 HTML 解析依赖。
export function stripHtml(html: string) {
  const text = readBodyText(htmlTextSource(html))
  return text.trim() ? text : ""
}

// 只在没有原信纯文本时补全链接。草稿的引用已经在惰性文档里，
// 处理副本，保留预览和发送所需的原始样式与链接。
export function quotedHtmlText(html: string | Element) {
  const body = typeof html === "string" ? sanitizedBody(html) : (html.cloneNode(true) as Element)
  if (!body || body.matches(nonText) || body.hasAttribute("hidden")) return ""
  removeNonText(body)
  body.querySelectorAll("br").forEach((node) => node.replaceWith("\n"))
  body.querySelectorAll("[hidden]").forEach((node) => node.remove())
  body.querySelectorAll("a[href], area[href]").forEach((link) => {
    const href = link.getAttribute("href")?.trim()
    if (!href || !/^(?:https?:\/\/|mailto:|tel:)/i.test(href) || /[\s\p{Cc}<>]/u.test(href)) return
    const label = link.textContent?.trim()
    if (label === href || label === href.replace(/^(?:mailto|tel):/i, "")) return
    link.append(label ? ` <${href}>` : `<${href}>`)
  })
  body
    .querySelectorAll("p, div, li, pre, tr, td, th, table, blockquote, h1, h2, h3, h4, h5, h6")
    .forEach((block) => block.append("\n"))
  return (body.textContent || "")
    .replace(/[ \t]+\n/g, "\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim()
}
