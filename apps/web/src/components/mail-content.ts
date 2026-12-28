import DOMPurify from "dompurify"
import { stripHtml } from "@/lib/mail-html-text"
import { mobileFlushSelectors, paddingNeedsMobileFlush } from "@/lib/mobile-padding"
import { parseSrcset } from "@/lib/srcset"
import { translateUiText, type Language } from "@/lib/language"

export type ComposerValue = { text: string; html: string }

export function withPrefix(subject: string, prefix: "Re:" | "Fwd:") {
  const pattern =
    prefix === "Re:"
      ? /^(?:(?:re|回复|答复|回覆)\s*[:：]\s*)+/i
      : /^(?:(?:fwd?|转发|轉寄|轉發)\s*[:：]\s*)+/i
  return `${prefix} ${subject.trim().replace(pattern, "")}`
}

export function quotedComposerValue(headers: string, body: string): ComposerValue {
  const quote = quotePlainText(body)
  return {
    text: `\n\n${headers}\n\n${quote}`,
    html: `<p><br></p><blockquote>${plainTextToHtml(headers)}${plainTextToHtml(body)}</blockquote>`,
  }
}

// 引用正文的纯文本格式只在这里定义，quotedComposerValue 与
// quotedHtmlComposerValue 共用，避免两处改引用标记时只改到一份。
function quotePlainText(body: string) {
  return body
    .replace(/\r\n/g, "\n")
    .split("\n")
    .map((line) => `> ${line}`)
    .join("\n")
}

// 转发/回复时保留原邮件的 HTML：图片、链接、加粗、段落都留在引用块里，
// 只走纯文本会把一封图文邮件变成「文字 + 一堆链接」。
/**
 * 引用原邮件时用的消毒器：比编辑器的宽一档，保留 <style> 和表格属性。
 *
 * 编辑器自己的 schema 装不下 table/style，所以引用块不进编辑器、发信时原样附带；
 * 这里的白名单要和后端 HTMLPolicy 对得上，否则「收到的」和「转出去的」不是一个东西。
 */
function sanitizeQuotedMailHtml(value: string) {
  const clean = DOMPurify.sanitize(value || "", {
    ADD_TAGS: ["style", "center", "font", "colgroup", "col", "thead", "tbody", "tfoot"],
    ADD_ATTR: [
      "align",
      "valign",
      "width",
      "height",
      "bgcolor",
      "background",
      "border",
      "cellpadding",
      "cellspacing",
      "class",
      "target",
      "role",
    ],
  })
  // 阅读器会把 cid: 内嵌图映射到附件接口，但引用块是「发出去的内容」：
  // 出站 MIME 不会带着原邮件的 Content-ID，留着 cid 只会在收件人那边变碎图。
  // 保持改动前的语义：引用里不带内嵌图。
  return stripInlineCIDImages(clean)
}

function stripInlineCIDImages(html: string) {
  if (!/cid:/i.test(html)) return html
  const doc = new DOMParser().parseFromString(html, "text/html")
  doc.querySelectorAll("img").forEach((img) => {
    const src = (img.getAttribute("src") || "").trim()
    if (/^cid:/i.test(src)) {
      // 只摘掉 src 而不是删掉整颗 <img>：纯图片邮件、表格 spacer 里
      // 一删就是一片空白，保留元素还能靠 alt/宽高占住位置。
      img.removeAttribute("src")
    }
  })
  // srcset（img 与 <picture><source>）里的 cid 候选同样不该出站：
  // 收件人那边没有对应 Content-ID，只会请求失败。只过滤 cid 候选，
  // 同一属性里的 http/data 候选要保留，不能整条删掉。
  rewriteSrcsetCIDCandidates(doc, (url) => (/^cid:/i.test(url) ? null : url))
  // <a href="cid:…"> 保留链接文字、去掉地址：留着一个打不开的链接
  // 比纯文本更让人困惑。
  doc.querySelectorAll("a[href],area[href]").forEach((node) => {
    if (/^cid:/i.test((node.getAttribute("href") || "").trim())) node.removeAttribute("href")
  })
  return doc.body.innerHTML
}

// srcset 的 cid 候选处理供「出站引用」和「阅读器内嵌图改写」共用：
// rewriter 返回 null 表示该候选要丢弃，返回字符串表示保留（可替换地址）。
function rewriteSrcsetCIDCandidates(doc: Document, rewriter: (url: string) => string | null) {
  doc.querySelectorAll("img[srcset],source[srcset]").forEach((node) => {
    const srcset = node.getAttribute("srcset") || ""
    if (!/cid:/i.test(srcset)) return
    const next = parseSrcset(srcset)
      .map(({ url, descriptor }) => {
        const target = rewriter(url)
        if (!target) return ""
        return descriptor ? `${target} ${descriptor}` : target
      })
      .filter(Boolean)
      .join(", ")
    if (next) node.setAttribute("srcset", next)
    else node.removeAttribute("srcset")
  })
}

export function quotedHtmlComposerValue(
  headers: string,
  bodyHtml: string,
  bodyText: string
): ComposerValue {
  const safe = sanitizeQuotedMailHtml(linkifyBareURLsInHtml(bodyHtml || ""))
  const text = bodyText.trim() ? bodyText : stripHtml(safe)
  const quotedText = quotePlainText(text)
  return {
    text: `\n\n${headers}\n\n${quotedText}`,
    html: `<p><br></p><blockquote>${plainTextToHtml(headers)}${safe || plainTextToHtml(text)}</blockquote>`,
  }
}

// 有些老邮件/转发邮件正文里只有裸 URL，没有 <a>。显示和再次转发时补成真正的链接，
// 否则收件人只能看到一串不可点的文本。
const bareURLPattern = /https?:\/\/[^\s<>"']+/g

function linkifyBareURLsInDocument(doc: Document, reader = false) {
  const walker = doc.createTreeWalker(doc.body, NodeFilter.SHOW_TEXT, {
    acceptNode(node) {
      const parent = node.parentElement
      // 只对连续长文本放宽最小列宽，普通状态列仍保留单词宽度。
      if (reader && parent?.localName !== "style" && /[^\s\u200b]{32}/u.test(node.nodeValue || ""))
        parent?.setAttribute("data-lq-wrap", "")
      if (!parent || parent.closest("a, style, script, textarea, pre, code")) {
        return NodeFilter.FILTER_REJECT
      }
      return NodeFilter.FILTER_ACCEPT
    },
  })
  const nodes: Text[] = []
  while (walker.nextNode()) nodes.push(walker.currentNode as Text)
  for (const node of nodes) {
    const text = node.nodeValue || ""
    bareURLPattern.lastIndex = 0
    let match: RegExpExecArray | null
    let last = 0
    let changed = false
    const fragment = doc.createDocumentFragment()
    while ((match = bareURLPattern.exec(text))) {
      let url = match[0]
      const trailing = url.match(/[).,;!?]+$/)
      if (trailing) url = url.slice(0, -trailing[0].length)
      if (!url) continue
      const start = match.index
      const end = start + url.length
      if (start > last) fragment.append(text.slice(last, start))
      const anchor = doc.createElement("a")
      anchor.setAttribute("href", url)
      anchor.setAttribute("target", "_blank")
      anchor.setAttribute("rel", "noopener noreferrer")
      anchor.textContent = url
      fragment.append(anchor)
      last = end
      changed = true
    }
    if (!changed) continue
    if (last < text.length) fragment.append(text.slice(last))
    node.replaceWith(fragment)
  }
}

function linkifyBareURLsInHtml(value: string): string {
  if (!value.trim()) return value
  const wholeDocument = /<html[\s>]/i.test(value)
  const doc = new DOMParser().parseFromString(value, "text/html")
  linkifyBareURLsInDocument(doc)
  if (wholeDocument) return doc.documentElement.outerHTML
  // 片段开头的 <style>/<meta>/<title> 会被解析器放进 head，只取
  // body.innerHTML 会把它们静默丢掉（营销模板常以 <style> 开头）。
  // 把这些节点按原有先后顺序拼回正文开头。
  const container = doc.createElement("div")
  if (doc.head) container.append(...Array.from(doc.head.childNodes))
  container.append(...Array.from(doc.body.childNodes))
  return container.innerHTML
}

export function plainTextComposerValue(value: string): ComposerValue {
  return { text: value, html: plainTextToHtml(value) }
}

export function htmlComposerValue(value: string): ComposerValue {
  const html = sanitizeComposerHtml(value || "")
  const text = stripHtml(html)
  return { text, html: html || plainTextToHtml(text) }
}

export function plainTextToHtml(value: string) {
  const normalized = value.replace(/\r\n/g, "\n")
  if (!normalized.trim()) return ""
  return sanitizeComposerHtml(
    normalized
      .split(/\n{2,}/)
      .map((paragraph) => `<p>${plainTextToHtmlFragment(paragraph) || "<br>"}</p>`)
      .join("")
  )
}

export function plainTextToHtmlFragment(value: string) {
  return value
    .split("\n")
    .map((line) => escapeHtml(line))
    .join("<br>")
}

export function escapeHtml(value: string) {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;")
}

// 阅读时按容器约束定宽表格，但不把按钮、签名等小表格拉满。
// 同时为手机上的大横向留白打标记；桌面留白保持原样。
function normalizeMailFrameLayout(doc: Document) {
  for (const table of Array.from(doc.querySelectorAll<HTMLTableElement>("table"))) {
    const inlineWidth = table.style.width.trim()
    const attributeWidth = (table.getAttribute("width") || "").trim()
    // CSS 内联宽度优先于 HTML width 属性；百分比和 auto 不转成定宽。
    const width = inlineWidth || attributeWidth
    const length = /^\d+(?:\.\d+)?$/.test(width) ? `${width}px` : width
    if (/^\d+(?:\.\d+)?(?:px|pt|pc|in|cm|mm|em|rem)$/i.test(length)) {
      table.setAttribute("data-lq-fixed-width", "true")
      table.style.setProperty("--lq-table-width", length)
      if (inlineWidth) {
        // 内联声明仍保持原优先级；HTML width 属性的默认值由低权重规则处理。
        table.style.setProperty(
          "width",
          `min(${length}, 100%)`,
          table.style.getPropertyPriority("width")
        )
      }
    }
  }
  // 宽幅图片缩小时解除内联固定高度。保留小图标、占位图和签名的指定高度。
  for (const image of doc.images) {
    const width = image.style.width || image.getAttribute("width") || ""
    const pixels = /^(\d+(?:\.\d+)?)(?:px)?$/i.exec(width.trim())
    if ((pixels && Number(pixels[1]) >= 160) || width.endsWith("%"))
      image.setAttribute("data-lq-fluid-image", "")
  }
  for (const el of Array.from(doc.querySelectorAll<HTMLElement>("[style]"))) {
    // 只按左右分量判断：`padding: 32px 16px` 的横向 16px 不该被清零。
    if (paddingNeedsMobileFlush(el.getAttribute("style") || "")) {
      el.setAttribute("data-lq-mobile-flush", "true")
    }
  }
  // 同样的留白写在 <style> 的 class 里时，元素身上没有 style 属性，上面那轮
  // 扫不到；营销模板普遍这么写，手机上就仍是 80px 横向留白。这里只认简单
  // 选择器，逐个打标记，效果与内联写法一致。
  const stylesheetSelectors = new Set<string>()
  for (const styleEl of Array.from(doc.querySelectorAll("style"))) {
    for (const selector of mobileFlushSelectors(styleEl.textContent || "")) {
      stylesheetSelectors.add(selector)
    }
  }
  for (const selector of stylesheetSelectors) {
    for (const el of queryAllSafe(doc, selector)) {
      el.setAttribute("data-lq-mobile-flush", "true")
    }
  }
}

// 邮件里的选择器不保证合法，querySelectorAll 命中非法语法会抛，按空集处理。
function queryAllSafe(doc: Document, selector: string): Element[] {
  try {
    return Array.from(doc.querySelectorAll(selector))
  } catch {
    return []
  }
}

export function buildMailFrameSrcDoc(
  bodyHtml: string,
  bodyText: string,
  language: Language = "zh-CN",
  cidImages: Record<string, string> = {},
  allowRemoteImages = false
) {
  const rawBody = bodyHtml.trim() ? bodyHtml : `<pre dir="auto">${escapeHtml(bodyText || "")}</pre>`
  const sanitized = DOMPurify.sanitize(rawBody, {
    ADD_ATTR: [
      "style",
      "type",
      "align",
      "valign",
      "bgcolor",
      "border",
      "cellpadding",
      "cellspacing",
      "width",
      "height",
    ],
    ADD_TAGS: ["html", "head", "body", "style", "center", "font"],
    // 片段开头的样式也会进入 head。只取 body 会丢掉模板字体和响应式布局。
    WHOLE_DOCUMENT: true,
  })
  const doc = new DOMParser().parseFromString(sanitized, "text/html")
  foldMailQuotes(doc, language)
  rewriteCIDImages(doc, cidImages)
  normalizeMailFrameLayout(doc)
  normalizeMailFrameLinks(doc)
  // 解析器一定生成 html/head/body，直接补 head 内联内容，不再用正则猜结构。
  const head = ensureMailFrameHead(doc)
  head.insertAdjacentHTML(
    "afterbegin",
    `<meta charset="utf-8"><meta name="referrer" content="no-referrer"><meta name="viewport" content="width=device-width, initial-scale=1"><base target="_self">${mailFrameBaseStyle()}`
  )
  // 直接放在真正的 head 首位，保持策略先于邮件中的样式和资源生效。
  const policy = doc.createElement("meta")
  policy.httpEquiv = "Content-Security-Policy"
  const imgSrc = allowRemoteImages ? "data: cid: 'self' https: http:" : "data: cid: 'self'"
  policy.content = `default-src 'none'; img-src ${imgSrc}; style-src 'unsafe-inline'; font-src data:;`
  head.prepend(policy)
  return `<!doctype html>${doc.documentElement.outerHTML}`
}

// 慢图片会推迟 iframe 的 load 事件，首屏可点击前就要限制导航目标。
function normalizeMailFrameLinks(doc: Document) {
  for (const link of doc.querySelectorAll("a, area")) {
    const targets = [link.getAttribute("href"), link.getAttribute("xlink:href")]
      .map((value) => value?.trim() || "")
      .filter(Boolean)
    link.removeAttribute("xlink:href")
    link.removeAttribute("target")
    link.removeAttribute("rel")
    if (targets.length && targets.every((value) => value.startsWith("#"))) {
      link.setAttribute("href", targets[0])
    } else if (
      targets.length &&
      targets.every((value) => /^(?:https?:|mailto:|tel:)/i.test(value))
    ) {
      link.setAttribute("href", targets[0])
      link.setAttribute("target", "_blank")
      link.setAttribute("rel", "noopener noreferrer")
    } else {
      link.removeAttribute("href")
    }
  }
}

function ensureMailFrameHead(doc: Document) {
  if (doc.head) return doc.head
  const head = doc.createElement("head")
  doc.documentElement.insertBefore(head, doc.documentElement.firstChild)
  return head
}

// 折叠引用只需要纯文本做分隔行判断，不必对每个节点都跑一遍
// DOMPurify + DOMParser。这里直接在已解析的文档上取文本，换行规则与
// stripHtml 对齐（<br> 和块级元素后补换行），并跳过消毒器会移除的脚本/样式。
const plainTextBlockTags = new Set([
  "P",
  "DIV",
  "BLOCKQUOTE",
  "PRE",
  "LI",
  "TR",
  "H1",
  "H2",
  "H3",
  "H4",
  "H5",
  "H6",
])

function elementPlainText(root: Element) {
  const parts: string[] = []
  const walk = (node: Node) => {
    if (node.nodeType === Node.TEXT_NODE) {
      parts.push(node.nodeValue || "")
      return
    }
    if (node.nodeType !== Node.ELEMENT_NODE) return
    const element = node as Element
    if (element.tagName === "BR") {
      parts.push("\n")
      return
    }
    if (element.tagName === "SCRIPT" || element.tagName === "STYLE") return
    element.childNodes.forEach(walk)
    if (plainTextBlockTags.has(element.tagName)) parts.push("\n")
  }
  walk(root)
  return parts.join("").trim()
}

// 只在用户打开正文查找时提取 HTML 文本。使用净化后的惰性文档，绝不把邮件
// 节点挂到主页面，也不依赖 iframe 的加载状态或远程图片设置。
export function searchableMailHtml(html: string) {
  const options = {
    WHOLE_DOCUMENT: false,
    RETURN_DOM: true,
    FORBID_TAGS: ["style", "script", "template", "noscript"],
  }
  const clean: unknown = DOMPurify.sanitize(html, options)
  const body =
    typeof clean === "string" ? new DOMParser().parseFromString(clean, "text/html").body : clean
  if (!(body instanceof Element)) return ""
  body
    .querySelectorAll("[hidden], style, script, template, noscript")
    .forEach((node) => node.remove())
  // 复制表格内容时保留列边界，避免相邻的金额和账号拼成一串数字。
  body.querySelectorAll("td + td, th + td, td + th, th + th").forEach((cell) => cell.before("\t"))
  return elementPlainText(body)
}
export const mailQuoteSelector = "details[data-mail-quoted-history]"

// Only fold our own recognizable reply header, not arbitrary blockquotes (which
// may be the actual message). Legacy replies used plain paragraphs with `>`.
function foldMailQuotes(doc: Document, language: Language) {
  // 查找栏只控制本次生成的引用，不能让发件人用相同的标记代替原邮件。
  doc
    .querySelectorAll(mailQuoteSelector)
    .forEach((node) => node.removeAttribute("data-mail-quoted-history"))
  // 只认回复用的分隔行。转发用另一套标记（mail.tsx quoteMessage），转发正文
  // 就是主体，带留言的转发整封原文不能被默认折叠。
  const header =
    /^----- (?:原始邮件|原始郵件|Original Message) -----\nFrom: [^\n]*\nTo: [^\n]*\nDate: [^\n]*\nSubject: [^\n]*(?:\n|$)/
  const markerPattern = /----- (?:原始邮件|原始郵件|Original Message) -----/
  const fold = (quote: Element) => {
    const details = doc.createElement("details")
    details.className = "mail-quoted-history"
    details.setAttribute("data-mail-quoted-history", "")
    const summary = doc.createElement("summary")
    summary.textContent = translateUiText("显示 / 隐藏原邮件", language)
    quote.replaceWith(details)
    details.append(summary, quote)
  }
  // 引用块前面还有正文 = 这是「回复」，折叠起来省地方；
  // 前面什么都没 = 这是「转发」，整封内容都在引用块里，一折叠收件人就啥也看不见了。
  const hasContentBefore = (quote: Element) => {
    try {
      const range = doc.createRange()
      range.selectNodeContents(doc.body)
      range.setEndBefore(quote)
      const before = range.toString().replace(/\s+/g, "")
      if (before) return true
    } catch {
      return true
    }
    let sibling = quote.previousElementSibling
    while (sibling) {
      if ((sibling.textContent || "").trim() || sibling.querySelector("img, table, hr")) return true
      sibling = sibling.previousElementSibling
    }
    return false
  }
  for (const quote of Array.from(doc.body.querySelectorAll("blockquote"))) {
    if (!quote.parentElement?.closest("blockquote") && header.test(elementPlainText(quote))) {
      if (hasContentBefore(quote)) fold(quote)
    }
  }
  for (const element of Array.from(doc.body.children)) {
    if (!["P", "PRE"].includes(element.tagName)) continue
    const text = elementPlainText(element)
    const markerMatch = markerPattern.exec(text)
    const marker = markerMatch?.index ?? -1
    if (marker < 0 || (marker > 0 && text[marker - 1] !== "\n")) continue
    const tail = text.slice(marker)
    if (!header.test(tail)) continue
    // Only recognize the old plain-text format, never discard rich HTML.
    const siblings: Element[] = []
    const siblingTexts: string[] = []
    let next = element.nextElementSibling
    while (next && next.tagName === "P") {
      const nextText = elementPlainText(next)
      if (!/^(?:>[^\n]*(?:\n|$))+$/.test(nextText)) break
      siblings.push(next)
      siblingTexts.push(nextText)
      next = next.nextElementSibling
    }
    if ([element, ...siblings].some((node) => node.querySelector(":not(br)"))) continue
    const history = [tail, ...siblingTexts].join("\n\n")
    const quote = doc.createElement("blockquote")
    quote.innerHTML = plainTextToHtml(history.replace(/^> ?/gm, ""))
    if (marker > 0) {
      element.innerHTML = plainTextToHtmlFragment(text.slice(0, marker))
      element.after(quote)
    } else {
      element.replaceWith(quote)
    }
    siblings.forEach((node) => node.remove())
    if (hasContentBefore(quote)) fold(quote)
  }
  linkifyBareURLsInDocument(doc, true)
}

function rewriteCIDImages(doc: Document, sources: Record<string, string>) {
  if (Object.keys(sources).length === 0) return
  const lookup = (value: string) => {
    let decoded = value
    try {
      decoded = decodeURIComponent(value)
    } catch {
      // 坏转义（如 cid:%E0%A4%A）保持原样，查不到就不改 src。
    }
    return (
      sources[value] ||
      sources[decoded] ||
      sources[value.toLowerCase()] ||
      sources[decoded.toLowerCase()]
    )
  }
  const resolve = (url: string) => {
    if (!/^cid:/i.test(url)) return url
    return lookup(url.slice(4).trim()) ?? null
  }
  doc.querySelectorAll("img[src]").forEach((img) => {
    const src = (img.getAttribute("src") || "").trim()
    const target = resolve(src)
    if (typeof target === "string" && target !== src) img.setAttribute("src", target)
  })
  // 浏览器可能优先用 srcset，只改 src 时 cid 候选仍会裂图；同 stripInlineCIDImages
  // 一样覆盖 img/source，这里把能映射的候选换成内嵌图地址，映射不到的候选丢弃。
  rewriteSrcsetCIDCandidates(doc, resolve)
}

function mailFrameBaseStyle() {
  return `<style>
  html, body { margin: 0; padding: 0; }
  html { background: #fff; color: #111827; }
  :where(body, div, section, article, main, center, figure, blockquote, pre) { max-width: 100%; min-width: 0 !important; }
  [data-lq-wrap] { overflow-wrap: anywhere; }
  [data-lq-wrap]:is(td, th, a) { white-space: normal !important; }
  body {
    box-sizing: border-box;
    /* 不能写 anywhere：它会参与 min-content 计算，让邮件里的自动布局表格（GitHub
       通知的三列表）把 Status / Annotations 列压成一个字符宽；break-word 只在
       溢出时断长链接，不影响表格列宽。 */
    overflow-wrap: break-word;
    -webkit-text-size-adjust: 100%;
    font-family: Arial, "Helvetica Neue", Helvetica, sans-serif;
    font-size: 14px;
    line-height: 1.5;
  }
  *, *::before, *::after { box-sizing: border-box; }
  img { max-width: 100% !important; }
  img[src][data-lq-fluid-image] { height: auto !important; }
  /* 保留按钮、签名和正文表格的声明宽度，只限制超过阅读区的部分。 */
  table { max-width: 100% !important; }
  :where(table[data-lq-fixed-width]) { width: min(var(--lq-table-width), 100%); }
  table[data-lq-fixed-width] { min-width: 0 !important; }
  td, th { max-width: 100% !important; min-width: 0 !important; }
  pre { white-space: pre-wrap; word-break: break-word; font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
  a { color: #2563eb; }
  ::highlight(mail-find) { color: #422006; background-color: #fde68a; }
  ::highlight(mail-current) { color: #fff; background-color: #1d4ed8; }
  blockquote { margin: 16px 0; padding-inline-start: 16px; border-inline-start: 3px solid #d1d5db; }
  .mail-quoted-history { margin-top: 20px; }
  .mail-quoted-history > summary { cursor: pointer; color: #6b7280; font-size: 13px; }
  @media (max-width: 640px) {
    [data-lq-mobile-flush] { padding-left: 0 !important; padding-right: 0 !important; }
  }
</style>`
}

export function sanitizeComposerHtml(value: string) {
  return DOMPurify.sanitize(value || "")
}

export function htmlContainsMeaningfulContent(html: string) {
  return /<(img|hr|table)[\s>]/i.test(html) || stripHtml(html).trim().length > 0
}
