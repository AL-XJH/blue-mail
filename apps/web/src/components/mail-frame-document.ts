import DOMPurify from "dompurify"
import {
  escapeHtml,
  linkifyBareURLsInDocument,
  plainTextToHtml,
  plainTextToHtmlFragment,
  rewriteSrcsetCIDCandidates,
} from "@/components/mail-content"
import { constrainMobilePadding } from "@/lib/mobile-padding"
import { translateUiText, type Language } from "@/lib/language"
import { defaultThemeColor } from "@/lib/theme"
import { readBodyText } from "@/lib/mail-html-text"

const fixedMailLength = /^\d+(?:\.\d+)?(?:px|pt|pc|in|cm|mm|em|rem)$/i

// 固定的 min-width 会盖过 max-width。限制原值，而不是清零按钮和签名的最小宽度。
function constrainMailMinWidth(style: CSSStyleDeclaration) {
  const width = style.minWidth
  if (fixedMailLength.test(width) && Number.parseFloat(width) > 0) {
    style.setProperty("min-width", `min(${width}, 100%)`, style.getPropertyPriority("min-width"))
  }
}

// iframe 加载后才有样式表。原地调整规则，保留媒体查询、选择器优先级和 !important。
export function constrainMailStyleSheets(doc: Document) {
  const visit = (rules: CSSRuleList) => {
    for (const rule of rules) {
      if (rule.type === window.CSSRule.STYLE_RULE)
        constrainMailMinWidth((rule as CSSStyleRule).style)
      if ("cssRules" in rule) visit((rule as CSSGroupingRule).cssRules)
    }
  }
  for (const element of doc.querySelectorAll("style")) {
    if (element.sheet && /min-width/i.test(element.textContent || "")) visit(element.sheet.cssRules)
  }
}

// 先从内到外露出查找命中或目录锚点，再把正文中的实际位置交给外层阅读器。
export function revealMailTarget(target: Range | Element) {
  const node = "nodeType" in target ? target : target.startContainer
  const root = node.ownerDocument?.scrollingElement
  const view = node.ownerDocument?.defaultView
  let rect = target.getBoundingClientRect()
  for (let box = node.parentElement; box && box !== root; box = box.parentElement) {
    const height = box.clientHeight
    const width = box.clientWidth
    const overflowingY = height > 0 && box.scrollHeight > height
    const overflowingX = width > 0 && box.scrollWidth > width
    if (!overflowingY && !overflowingX) continue
    const style = view?.getComputedStyle(box)
    const scrollY = overflowingY && /^(auto|scroll|overlay)$/.test(style?.overflowY || "")
    const scrollX = overflowingX && /^(auto|scroll|overlay)$/.test(style?.overflowX || "")
    if (!scrollY && !scrollX) continue
    const bounds = box.getBoundingClientRect()
    const top = rect.top - bounds.top - box.clientTop
    const left = rect.left - bounds.left - box.clientLeft
    const moveY = scrollY && (top < 0 || top >= height || top + rect.height > height)
    const moveX = scrollX && (left < 0 || left >= width || left + rect.width > width)
    if (!moveY && !moveX) continue
    // 邮件可能设置平滑滚动。立即定位并重新测量，计入边界处实际能滚动的距离。
    box.scrollBy({
      top: moveY ? top - Math.max(0, (height - rect.height) / 2) : 0,
      left: moveX ? left - Math.max(0, (width - rect.width) / 2) : 0,
      behavior: "instant",
    })
    rect = target.getBoundingClientRect()
  }
  return rect.top
}

// 样式类和仅有高度的高清图要等解码、布局后才能判断是否被压窄。
// 宽度改变时先还原发件人的高度，让媒体查询重新决定横幅的尺寸。
export function createMailBannerFitter(doc: Document) {
  const images = doc.querySelectorAll<HTMLImageElement>("img:not([data-lq-fluid-image])")
  if (!images.length) return
  const restore = new Map<HTMLImageElement, string | null>()
  let width = 0
  return () => {
    const next = doc.defaultView?.innerWidth
    if (!next) return
    if (width !== next) {
      for (const [image, css] of restore) {
        if (css === null) image.removeAttribute("style")
        else image.setAttribute("style", css)
      }
      restore.clear()
      width = next
    }
    fitMailBanners(images, restore)
  }
}

function fitMailBanners(
  images: NodeListOf<HTMLImageElement>,
  restore: Map<HTMLImageElement, string | null>
) {
  const squeezed = []
  for (const image of images) {
    if (!image.naturalWidth || !image.naturalHeight || restore.has(image)) continue
    const { width, height } = image
    if (width < 160 || height <= 1 + (width * image.naturalHeight) / image.naturalWidth) continue
    // 未触及容器宽度的签名和标识保留指定比例。跳过包图的行内链接。
    let parent = image.parentElement
    while (parent && !parent.clientWidth) parent = parent.parentElement
    if (!parent) continue
    const { paddingLeft, paddingRight } = getComputedStyle(parent)
    if (width + 1 < parent.clientWidth - parseFloat(paddingLeft) - parseFloat(paddingRight))
      continue
    const style = getComputedStyle(image)
    if (style.objectFit === "fill") squeezed.push({ image, width: style.width })
  }
  // 先读后写，避免逐图触发布局。仅指定高度时，直接改成 auto 会让小图退回原始宽度。
  for (const { image, width } of squeezed) {
    restore.set(image, image.getAttribute("style"))
    image.style.width = width
    image.style.setProperty("height", "auto", "important")
  }
}

// 阅读时按容器约束定宽表格，但不把按钮、签名等小表格拉满。
function normalizeMailFrameLayout(doc: Document) {
  for (const table of Array.from(doc.querySelectorAll<HTMLTableElement>("table"))) {
    const inlineWidth = table.style.width.trim()
    const attributeWidth = (table.getAttribute("width") || "").trim()
    // CSS 内联宽度优先于 HTML width 属性；百分比和 auto 不转成定宽。
    const width = inlineWidth || attributeWidth
    const length = /^\d+(?:\.\d+)?$/.test(width) ? `${width}px` : width
    if (fixedMailLength.test(length)) {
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
    const height = image.style.height || image.getAttribute("height") || ""
    const spacer = /^(?:0|1)(?:px)?$/i.test(height.trim())
    if (!spacer && ((pixels && Number(pixels[1]) >= 160) || width.endsWith("%"))) {
      image.setAttribute("data-lq-fluid-image", "")
      if (image.hasAttribute("src") && image.style.getPropertyPriority("height"))
        image.style.setProperty("height", "auto", "important")
    }
  }
  for (const el of doc.querySelectorAll<HTMLElement>("[style]")) {
    if (el.style?.minWidth) constrainMailMinWidth(el.style)
    const original = el.getAttribute("style") || ""
    const constrained = constrainMobilePadding(original, true)
    if (constrained !== original) el.setAttribute("style", constrained)
  }
  for (const el of doc.querySelectorAll("style")) {
    const original = el.textContent || ""
    const constrained = constrainMobilePadding(original)
    if (constrained !== original) el.textContent = constrained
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

function elementPlainText(root: Element, preserveWhitespace = false) {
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
  if (preserveWhitespace) {
    root.childNodes.forEach(walk)
    return parts.join("")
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
  if (body.querySelector("table")) return readBodyText(body)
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
    const preformatted = element.tagName === "PRE"
    const text = elementPlainText(element, preformatted)
    const markerMatch = markerPattern.exec(text)
    const marker = markerMatch?.index ?? -1
    if (marker < 0 || (marker > 0 && text[marker - 1] !== "\n")) continue
    const tail = text.slice(marker)
    if (!header.test(tail)) continue
    // Only recognize the old plain-text format, never discard rich HTML.
    const siblings: Element[] = []
    const siblingTexts: string[] = []
    let next = element.nextSibling
    while (next) {
      if (
        next.nodeType === Node.COMMENT_NODE ||
        (next.nodeType === Node.TEXT_NODE && !next.textContent?.trim())
      ) {
        next = next.nextSibling
        continue
      }
      // 非空文本也是答复，不能跨过去合并后面的引用段落。
      if (!(next instanceof Element) || next.tagName !== "P") break
      const nextText = elementPlainText(next)
      if (!/^(?:>[^\n]*(?:\n|$))+$/.test(nextText)) break
      siblings.push(next)
      siblingTexts.push(nextText)
      next = next.nextSibling
    }
    if ([element, ...siblings].some((node) => node.querySelector(":not(br)"))) continue
    const history = [tail, ...siblingTexts].join("\n\n")
    const quote = doc.createElement("blockquote")
    const quotedText = history.replace(/^> ?/gm, "")
    if (preformatted) {
      // 保留纯文本布局，同时让引用中的裸链接沿用阅读器的链接处理。
      quote.className = "mail-plain-quote"
      quote.textContent = quotedText
    } else {
      quote.innerHTML = plainTextToHtml(quotedText)
    }
    const reply = text.slice(0, marker)
    if (reply.trim()) {
      if (preformatted) element.textContent = reply
      else element.innerHTML = plainTextToHtmlFragment(reply)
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
  /* 只对长串启用换行，不折叠 pre 的换行与缩进。 */
  [data-lq-wrap] { overflow-wrap: anywhere !important; text-wrap-mode: wrap !important; }
  @supports not (text-wrap-mode: wrap) {
    [data-lq-wrap]:not(pre, pre *, .mail-plain-quote, .mail-plain-quote *) { white-space: normal !important; }
  }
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
  td, th { max-width: 100% !important; min-width: 0 !important; }
  pre { white-space: pre-wrap; word-break: break-word; font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
  a { color: ${defaultThemeColor}; }
  ::highlight(mail-find) { color: #422006; background-color: #fde68a; }
  ::highlight(mail-current) { color: #fff; background-color: #2332a9; }
  blockquote { margin: 16px 0; padding-inline-start: 16px; border-inline-start: 3px solid #d1d5db; }
  .mail-plain-quote { white-space: pre-wrap; }
  .mail-quoted-history { margin-top: 20px; }
  .mail-quoted-history > summary { cursor: pointer; color: #6b7280; font-size: 13px; }
  @media (max-width: 640px) {
    :root { --lq-reader-padding-limit: 24px; }
  }
</style>`
}
