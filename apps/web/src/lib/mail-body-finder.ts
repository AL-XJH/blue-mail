import { mailSearchPattern } from "./mail-search"

function normalizeNonbreakingSpaces(text: string) {
  return text.replace(/[\u00a0\u202f]/g, " ")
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
    const visibility = style?.visibility
    if (style?.opacity === "0" || visibility === "collapse") {
      run = undefined
      return
    }
    const whiteSpace = style?.whiteSpace || inherited
    // 折叠后仍显示第一个直接子 summary。即便没有标题，也不能把两侧正文拼成命中。
    if (element.localName === "details" && !element.hasAttribute("open")) {
      run = undefined
      const summary = element.querySelector(":scope > summary")
      if (summary) visit(summary, whiteSpace)
      run = undefined
      return
    }
    // 行内块仍能延续词语；图片占据独立位置，不能拼接其两侧的文字。
    const boundary =
      element.localName === "br" ||
      element.localName === "img" ||
      (style?.display &&
        !["inline", "contents", "inline-block", "inline flow-root"].includes(style.display))
    if (boundary) run = undefined
    for (const child of element.childNodes) {
      if (child.nodeType === Node.ELEMENT_NODE) visit(child as Element, whiteSpace)
      if (child.nodeType !== Node.TEXT_NODE || !child.nodeValue) continue
      // 子元素可以恢复 visibility: visible。隐藏的直属文字仍占位，不能拼接两侧的命中。
      if (visibility === "hidden") {
        run = undefined
        continue
      }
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
