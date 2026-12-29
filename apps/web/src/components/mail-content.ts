import DOMPurify from "dompurify"
import { stripHtml } from "@/lib/mail-html-text"
import { parseSrcset } from "@/lib/srcset"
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
export function rewriteSrcsetCIDCandidates(
  doc: Document,
  rewriter: (url: string) => string | null
) {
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

export function linkifyBareURLsInDocument(doc: Document, reader = false) {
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

export function sanitizeComposerHtml(value: string) {
  return DOMPurify.sanitize(value || "")
}

export function htmlContainsMeaningfulContent(html: string) {
  return /<(img|hr|table)[\s>]/i.test(html) || stripHtml(html).trim().length > 0
}
