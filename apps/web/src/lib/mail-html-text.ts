import DOMPurify from "dompurify"
import { mailSearchPattern } from "./mail-search"

// 项目的精简类型声明只覆盖字符串返回值。在此核对实际返回类型，兼容字符串实现。
const textOptions = { WHOLE_DOCUMENT: false, RETURN_DOM: true } as const

function normalizeNonbreakingSpaces(text: string) {
  return text.replace(/[\u00a0\u202f]/g, " ")
}

// 仅供按需加载的阅读器和写信组件使用，避免普通列表格式化引入 HTML 解析依赖。
export function stripHtml(html: string, forSearch = false) {
  // 直接读取 DOMPurify 净化后的惰性文档，避免序列化整封信再解析一次。
  // 不把节点插入当前页面或游离 div，以免图片、视频封面等触发外部请求。
  const clean: unknown = DOMPurify.sanitize(html, textOptions)
  const body =
    typeof clean === "string" ? new DOMParser().parseFromString(clean, "text/html").body : clean
  return body instanceof Element ? elementPlainText(body, forSearch) : ""
}

// 翻译、纯文本引用和阅读器折叠引用共用换行规则。只读遍历净化后的节点，
// 避免逐个替换 br、给每个块插入文本节点，或为长邮件反复运行选择器。
const textBlocks = new Set([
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
const skipText = new Set(["style", "script", "title", "template"])

export function elementPlainText(root: Element, forSearch = false) {
  const parts: string[] = []
  const walker = root.ownerDocument.createTreeWalker(
    root,
    NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT
  )
  function readChildren() {
    if (!walker.firstChild()) return
    do {
      const node = walker.currentNode
      if (node.nodeType === Node.TEXT_NODE) {
        parts.push(node.nodeValue || "")
        continue
      }
      const tag = (node as Element).localName
      if (skipText.has(tag) || (forSearch && (node as Element).matches("[hidden],noscript,textarea"))) continue
      if (forSearch && (tag === "td" || tag === "th") && (node as Element).previousElementSibling?.matches("td,th")) parts.push("	")
      readChildren()
      if (tag === "br" || textBlocks.has(tag)) parts.push("\n")
    } while (walker.nextSibling())
    walker.parentNode()
  }
  readChildren()
  return parts.join("").trim()
}

// 只索引阅读器里已经净化的可见文本。跨行内样式匹配，不跨段落、表格单元或折叠的引用。
// 保留每段在 Text 节点中的位置，查找和切换命中都不改动邮件 DOM、链接或图片。
export function createMailBodyFinder(doc: Document) {
  type Run = {
    text: string
    trailingSpace?: boolean
    nodes: { node: Text; start: number; offset: number }[]
  }
  const runs: Run[] = []
  let run: Run | undefined
  function append(run: Run, node: Text, whiteSpace: string) {
    const raw = node.data
    const start = run.text.length
    run.nodes.push({ node, start, offset: 0 })
    if (["pre", "pre-wrap", "break-spaces"].includes(whiteSpace)) {
      run.trailingSpace = false
      run.text += normalizeNonbreakingSpaces(raw)
      return
    }
    // HTML 缩进和跨行内标签的连续空白只显示成一个空格。仅在折叠改变
    // 偏移量时添加一条映射，让后续命中仍能定位到原始 Text 节点。
    const whitespace = whiteSpace === "pre-line" ? /[ \t]+/g : /[ \t\r\n]+/g
    let removed = 0
    const text = raw.replace(whitespace, (spaces, index: number) => {
      const rendered = index === 0 && run.trailingSpace ? "" : " "
      if (spaces.length !== rendered.length) {
        const offset = index + spaces.length
        removed += spaces.length - rendered.length
        run.nodes.push({ node, start: start + offset - removed, offset })
      }
      return rendered
    })
    if (text) run.trailingSpace = text.endsWith(" ")
    // 不换行空格单独占位。普通空白折叠后再做等长替换，保留 DOM 偏移和实际间距。
    run.text += normalizeNonbreakingSpaces(text)
  }
  function visit(element: Element, inherited = "normal") {
    if (element.matches("style,script,noscript,template,title,textarea,[hidden]")) return
    const style = doc.defaultView?.getComputedStyle(element)
    if (style?.display === "none") return
    // 折叠后仍显示第一个直接子 summary。即便没有标题，也不能把两侧正文拼成命中。
    const collapsed = element.localName === "details" && !element.hasAttribute("open")
    if (
      style?.opacity === "0" ||
      style?.visibility === "hidden" ||
      style?.visibility === "collapse"
    ) {
      run = undefined
      return
    }
    const whiteSpace = style?.whiteSpace || inherited
    if (collapsed) {
      run = undefined
      const summary = element.querySelector(":scope > summary")
      if (summary) visit(summary, whiteSpace)
      run = undefined
      return
    }
    const boundary =
      element.localName === "br" ||
      (style?.display && !["inline", "contents"].includes(style.display))
    if (boundary) run = undefined
    for (const child of element.childNodes) {
      if (child.nodeType === Node.ELEMENT_NODE) visit(child as Element, whiteSpace)
      if (child.nodeType !== Node.TEXT_NODE || !child.nodeValue) continue
      if (!run) {
        run = { text: "", nodes: [] }
        runs.push(run)
      }
      append(run, child as Text, whiteSpace)
    }
    if (boundary) run = undefined
  }
  if (doc.body) visit(doc.body)
  return (query: string) => {
    const ranges: Range[] = []
    const pattern = mailSearchPattern(normalizeNonbreakingSpaces(query))
    if (pattern) {
      for (const { text, nodes } of runs) {
        let index = 0
        for (const hit of text.matchAll(pattern)) {
          // 高频单字只保留前 500 个 Range，不让大邮件占满高亮注册表。
          if (ranges.length === 500) return { ranges, truncated: true }
          const end = hit.index + hit[0].length
          while (nodes[index + 1]?.start <= hit.index) index++
          const range = doc.createRange()
          range.setStart(nodes[index].node, nodes[index].offset + hit.index - nodes[index].start)
          while (nodes[index + 1]?.start < end) index++
          range.setEnd(nodes[index].node, nodes[index].offset + end - nodes[index].start)
          ranges.push(range)
        }
      }
    }
    return { ranges, truncated: false }
  }
}
