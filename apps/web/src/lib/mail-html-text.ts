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
  let rowSpans: WeakMap<Element, number[]> | undefined
  let result = ""
  let text = ""
  // 只修剪正文或单元格两端的普通空白。整行拼好后再 trim 会吞掉首尾空列，
  // 单元格中的显式换行也要与段落末尾补的换行分开保留。
  function append(value: string) {
    result += (result ? text : text.trimStart()) + value
    text = ""
  }
  function lineBreak() {
    for (let i = text.length - 1; i >= 0; i--) {
      const char = text[i]
      if (char === "\n") return
      if (char !== " " && char !== "\t" && char !== "\r" && char !== "\f") {
        text += "\n"
        return
      }
    }
  }
  function visit(node: Element) {
    if (node.localName === "table") {
      for (const child of node.children) {
        if (child.localName === "caption") visit(child)
      }
      // rows 按表头、表体、表尾排列，tfoot 在源码中的位置不改变显示行序。
      // 它只包含当前表格的行，嵌套表格仍由各单元格独立读取。
      for (const row of (node as HTMLTableElement).rows) visit(row)
      return
    }
    if (node.localName === "tr") {
      // 跨行只在同一个行组内延续；嵌套表格由单元格的独立读取处理。
      const group = node.parentElement ?? node
      rowSpans ??= new WeakMap()
      let spans = rowSpans.get(group)
      if (!spans) {
        spans = []
        rowSpans.set(group, spans)
      }
      const cells: string[] = []
      let column = 0
      for (const cell of (node as HTMLTableRowElement).cells) {
        while (spans[column]) {
          cells.push("")
          column++
        }
        cells.push(readBodyText(cell))
        for (let offset = 1; offset < cell.colSpan; offset++) cells.push("")
        const remaining = cell.rowSpan === 0 ? Infinity : cell.rowSpan
        if (remaining > 1) {
          for (let offset = 0; offset < cell.colSpan; offset++) spans[column + offset] = remaining
        }
        column += cell.colSpan
      }
      for (let index = 0; index < spans.length; index++) {
        if (!spans[index]) continue
        while (cells.length <= index) cells.push("")
        spans[index]--
      }
      while (spans.length && !spans[spans.length - 1]) spans.pop()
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
    const block = node.matches(
      "address, article, aside, blockquote, dd, details, div, dl, dt, fieldset, figcaption, figure, footer, form, h1, h2, h3, h4, h5, h6, header, hgroup, hr, li, main, nav, ol, p, pre, section, summary, ul"
    )
    const caption = node.localName === "caption"
    if (block || caption) lineBreak()
    for (const child of node.childNodes) {
      if (child instanceof Element) visit(child)
      else if (!rowGroup && child.nodeType === Node.TEXT_NODE) text += child.nodeValue
    }
    if (block) text += "\n"
    else if (caption) lineBreak()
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
  body.querySelectorAll("[hidden]").forEach((node) => node.remove())
  const hasTable = body.localName === "table" || Boolean(body.querySelector("table"))
  if (!hasTable) body.querySelectorAll("br").forEach((node) => node.replaceWith("\n"))
  body.querySelectorAll("a[href], area[href]").forEach((link) => {
    const href = link.getAttribute("href")?.trim()
    if (!href || !/^(?:https?:\/\/|mailto:|tel:)/i.test(href) || /[\s\p{Cc}<>]/u.test(href)) return
    const label = link.textContent?.trim()
    if (label === href || label === href.replace(/^(?:mailto|tel):/i, "")) return
    link.append(label ? ` <${href}>` : `<${href}>`)
  })
  // 单元格按行拼接，保留首尾空列；段落包装与显式换行沿用正文提取规则。
  if (hasTable) return readBodyText(body)
  body
    .querySelectorAll("p, div, li, pre, tr, td, th, table, blockquote, h1, h2, h3, h4, h5, h6")
    .forEach((block) => block.append("\n"))
  return (body.textContent || "")
    .replace(/[ \t]+\n/g, "\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim()
}
