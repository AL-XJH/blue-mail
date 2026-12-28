import * as React from "react"
import { buildMailFrameSrcDoc } from "@/components/mail-content"
import { openReaderMailto, type ComposeToAddress } from "@/lib/mail-mailto"
import { stripRemoteCss } from "@/lib/mail-remote-css"
import { rebuildSrcsetWithoutRemote } from "@/lib/srcset"
import { translateUiText, uiText, useLanguage } from "@/lib/language"
import { Button } from "@/components/ui/button"
import { useMe } from "@/hooks/use-me"

/**
 * Renders untrusted mail HTML inside a sandboxed iframe.
 *
 * Both the webmail reader and the admin message viewer must use this. Sanitising
 * with DOMPurify alone is not enough: its default allow-list keeps `style`
 * attributes and `<style>` blocks, so a message could position an invisible overlay
 * over the surrounding application chrome. Rendering into an iframe without
 * `allow-scripts` confines both scripts and CSS to the frame.
 */
function stripRemoteContent(html: string): { html: string; count: number } {
  if (!html.trim()) return { html: "", count: 0 }
  const doc = new DOMParser().parseFromString(html, "text/html")
  let count = 0
  const isRemote = (value: string) => {
    const trimmed = value.trim()
    return trimmed !== "" && !/^data:/i.test(trimmed) && !/^cid:/i.test(trimmed)
  }
  // srcset 里任意一个候选是远程地址，浏览器就可能去拉它；只检查整串会漏掉
  // "data:...,https://tracker/x 2x" 这种混合写法。分词与重建放在 lib 里，
  // data URI 内部的逗号不是分隔符。
  const safeSrcset = (value: string) => rebuildSrcsetWithoutRemote(value, isRemote)
  // 图片不是只会出现在 img src 里：SVG image href、video poster、
  // picture>source srcset、input[type=image] 都能发起请求。少一种，
  // 发件人只要换标签就能在「默认不加载远程内容」时把阅读回执送出去。
  const remoteAttributes: Array<[string, string]> = [
    ["img", "src"],
    ["img", "srcset"],
    ["source", "src"],
    ["source", "srcset"],
    ["video", "src"],
    ["video", "poster"],
    ["audio", "src"],
    ["track", "src"],
    ["input[type=image]", "src"],
    ["image", "href"],
    ["image", "xlink:href"],
    ["use", "href"],
    ["use", "xlink:href"],
    ["feImage", "href"],
    ["feImage", "xlink:href"],
    ["object", "data"],
    ["embed", "src"],
    ["iframe", "src"],
  ]
  for (const [selector, attribute] of remoteAttributes) {
    doc.querySelectorAll(selector).forEach((element) => {
      const value = element.getAttribute(attribute) || ""
      if (!value) return
      if (attribute === "srcset") {
        const rebuilt = safeSrcset(value)
        if (rebuilt === null) return
        if (rebuilt) element.setAttribute(attribute, rebuilt)
        else element.removeAttribute(attribute)
        count++
        return
      }
      if (isRemote(value)) {
        element.removeAttribute(attribute)
        count++
      }
    })
  }
  doc.querySelectorAll("[background]").forEach((element) => {
    const value = element.getAttribute("background") || ""
    if (isRemote(value)) {
      element.removeAttribute("background")
      count++
    }
  })
  doc.querySelectorAll("[style]").forEach((element) => {
    const stripped = stripRemoteCss(element.getAttribute("style") || "")
    if (stripped === null) return
    element.setAttribute("style", stripped)
    count++
  })
  doc.querySelectorAll("style").forEach((style) => {
    const stripped = stripRemoteCss(style.textContent || "")
    if (stripped === null) return
    style.textContent = stripped
    count++
  })
  return { html: doc.documentElement.outerHTML, count }
}

// 正则清不掉所有 CSS 写法（image-set、嵌套函数等），再加一层 CSP 兜底：
// 即使有漏网的 URL，sandbox 里的浏览器也不会去请求。
// allowRemoteImages 只放宽 img-src；字体、媒体、object 等其余资源仍由 default-src 'none' 拦截。
function blockRemoteCSP(html: string, allowRemoteImages = false) {
  const imgSrc = allowRemoteImages ? "data: cid: 'self' https: http:" : "data: cid: 'self'"
  const meta = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src ${imgSrc}; style-src 'unsafe-inline'; font-src data:;">`
  if (/<head[^>]*>/i.test(html)) return html.replace(/<head([^>]*)>/i, `<head$1>${meta}`)
  return meta + html
}

export function MailHtmlFrame({
  bodyHtml,
  bodyText,
  className,
  minHeight = 180,
  cidImages,
  onComposeTo,
}: {
  onComposeTo?: ComposeToAddress
  bodyHtml?: string
  bodyText?: string
  className?: string
  minHeight?: number
  /** cid: → 附件内嵌地址映射；由调用方按 Message.attachments 构建。 */
  cidImages?: Record<string, string>
}) {
  const [language] = useLanguage()
  // 路由守卫和 MailPage 已校验会话，切换邮件时只订阅共享偏好，避免反复请求 /api/me。
  const me = useMe({ refetchOnMount: false })
  // 权限、发件邮箱变化不重载正文，点击时只使用最近一次提交的操作。
  const compose = React.useRef(onComposeTo)
  React.useLayoutEffect(() => {
    compose.current = onComposeTo
    return () => {
      compose.current = undefined
    }
  }, [onComposeTo])
  const iframeRef = React.useRef<HTMLIFrameElement>(null)
  const [height, setHeight] = React.useState(260)
  const defaultShowRemote = me.data?.preferences?.showRemoteImages === true
  const [showRemote, setShowRemote] = React.useState(defaultShowRemote)
  // 详情面板复用同一个 iframe 实例切邮件（mail-detail.tsx:655/661），所以
  // 「允许远程图片」必须在切换的那一帧就归位。以前放在 effect 里，第一帧会
  // 把上一封的放行状态套到这一封上。
  const loadedBody = React.useRef(bodyHtml)
  if (loadedBody.current !== bodyHtml) {
    loadedBody.current = bodyHtml
    setShowRemote(defaultShowRemote)
  }
  // Stripping parses the whole message with DOMParser. Skip it entirely while
  // remote images are allowed: the result is only used for the "显示远程图片"
  // button and the blocked HTML, and that button never renders in this state.
  const blocked = React.useMemo(
    () => (showRemote ? { html: bodyHtml || "", count: 0 } : stripRemoteContent(bodyHtml || "")),
    [bodyHtml, showRemote]
  )
  // 偏好（showRemoteImages）可能在打开邮件之后才加载回来，那一路仍要跟随。
  React.useEffect(() => setShowRemote(defaultShowRemote), [defaultShowRemote])
  const activeHtml = showRemote ? bodyHtml || "" : blocked.html
  const srcDoc = React.useMemo(() => {
    const built = buildMailFrameSrcDoc(activeHtml, bodyText || "", language, cidImages || {})
    // 只要用户没有允许远程内容，就无条件注入 CSP。以前按 blocked.count>0 决定，
    // 一旦 stripRemoteContent 漏掉某种标签（<svg><image>、<video poster>…），
    // 整封邮件就完全没有 CSP，打开即外连。宁可多一层永远在的兜底。
    return blockRemoteCSP(built, showRemote)
  }, [activeHtml, bodyText, language, showRemote, cidImages])

  const rafRef = React.useRef<number | null>(null)

  const measureFrame = React.useCallback(() => {
    const frame = iframeRef.current
    const doc = frame?.contentDocument
    if (!frame || !doc) return
    const body = doc.body
    const html = doc.documentElement
    // Measure without the previous viewport height, so collapsing a quote can
    // shrink the frame again instead of leaving a large empty area.
    frame.style.height = "0px"
    const nextHeight = Math.max(
      minHeight,
      Math.ceil(
        Math.max(
          body?.scrollHeight || 0,
          body?.offsetHeight || 0,
          html?.scrollHeight || 0,
          html?.offsetHeight || 0
        )
      )
    )
    frame.style.height = `${nextHeight}px`
    setHeight(nextHeight)
  }, [minHeight])

  // ResizeObserver + image load events can fire dozens of times while a heavy
  // newsletter lays out; each measurement forces a synchronous reflow (height
  // 0 -> read scrollHeight -> restore). Coalesce them into one per frame.
  const resize = React.useCallback(() => {
    if (rafRef.current !== null) return
    rafRef.current = window.requestAnimationFrame(() => {
      rafRef.current = null
      measureFrame()
    })
  }, [measureFrame])

  React.useLayoutEffect(() => {
    setHeight(260)
    const frame = iframeRef.current
    if (!frame) return
    let observer: ResizeObserver | undefined
    let observedDocument: Document | null = null
    const timers = [
      window.setTimeout(resize, 0),
      window.setTimeout(resize, 120),
      window.setTimeout(resize, 600),
    ]
    // 邮件里的「中文 / English」切换按钮是 <a href="#zh">。frame 的高度等于内容高度，
    // 它自己没得滚，所以要把父页面的滚动容器滚到锚点位置，用户才看得到效果。
    const handleLinkClick = (event: MouseEvent) => {
      const target = event.target as Element | null
      const anchor = target?.closest?.("a, area")
      if (!anchor) return
      const href = (anchor.getAttribute("href") || anchor.getAttribute("xlink:href") || "").trim()
      if (!href.startsWith("#")) {
        openReaderMailto(event, href, compose.current)
        return
      }
      const frame = iframeRef.current
      const doc = anchor.ownerDocument
      const raw = href.slice(1)
      let id = raw
      try {
        id = decodeURIComponent(raw)
      } catch {
        // `#%E0%A4%A` 之类的坏转义会让 decodeURIComponent 抛异常，别让整次点击冒泡成页面错误。
      }
      const destination = id ? doc.getElementById(id) : null
      event.preventDefault()
      if (!frame || !destination) return
      const offset = frame.getBoundingClientRect().top + destination.getBoundingClientRect().top
      let scroller: HTMLElement | null = frame.parentElement
      while (scroller) {
        const style = window.getComputedStyle(scroller)
        if (
          /(auto|scroll|overlay)/.test(style.overflowY) &&
          scroller.scrollHeight > scroller.clientHeight
        ) {
          break
        }
        scroller = scroller.parentElement
      }
      if (scroller) {
        scroller.scrollBy({
          top: offset - scroller.getBoundingClientRect().top - 16,
          behavior: "smooth",
        })
      } else {
        window.scrollBy({ top: offset - 80, behavior: "smooth" })
      }
    }
    const attach = () => {
      const doc = frame.contentDocument
      if (!doc) return
      observedDocument?.removeEventListener("toggle", resize, true)
      observedDocument?.removeEventListener("click", handleLinkClick, true)
      observedDocument = doc
      doc.addEventListener("toggle", resize, true)
      doc.addEventListener("click", handleLinkClick, true)
      observer?.disconnect()
      // 链接分类处理：
      // - #锚点：邮件里的「中文/English」切换按钮就是这种，必须在 frame 内跳转。
      //   之前给所有链接都套 target=_blank，点一下会弹出一个 about:srcdoc#zh 的空标签页，
      //   看着就像聊天窗口闪了一下——用户报的「点中文按钮类似闪退」就是这个。
      // - http(s)/mailto/tel：新标签打开，并且不带 referrer，免得对方知道邮箱地址。
      // - javascript:/data:/cid: 之类：直接摘掉 href，点了不动。
      // <area> 和 <a> 一样能导航；沙箱允许 frame 导航自身，不处理就相当于
      // 把任意外站渲染进邮件正文区域（外面是本站 chrome，没有地址栏）。
      doc.querySelectorAll("a, area").forEach((link) => {
        const href = (link.getAttribute("href") || "").trim()
        const xlinkHref = (link.getAttribute("xlink:href") || "").trim()
        if (!href && !xlinkHref) return
        const destinations = [href, xlinkHref].filter(Boolean)
        if (destinations.every((value) => value.startsWith("#"))) {
          link.removeAttribute("target")
          link.removeAttribute("rel")
          return
        }
        if (destinations.every((value) => /^(?:https?:|mailto:|tel:)/i.test(value))) {
          const external = href || xlinkHref
          // SVG 的 <a> 忽略 target/rel，保留 href 会让 iframe 自己导航到外站，
          // 这里改为拦截点击后在新标签打开，保留链接的可用性。
          if (link.namespaceURI === "http://www.w3.org/2000/svg") {
            link.addEventListener("click", (event) => {
              event.preventDefault()
              window.open(external, "_blank", "noopener,noreferrer")
            })
          } else {
            link.setAttribute("target", "_blank")
            link.setAttribute("rel", "noopener noreferrer")
            link.removeAttribute("xlink:href")
          }
          return
        }
        link.removeAttribute("href")
        link.removeAttribute("xlink:href")
      })
      resize()
      if ("ResizeObserver" in window) {
        observer = new ResizeObserver(resize)
        observer.observe(doc.documentElement)
        if (doc.body) observer.observe(doc.body)
      }
      doc
        .querySelectorAll("img")
        .forEach((img) => img.addEventListener("load", resize, { once: true }))
    }
    frame.addEventListener("load", attach)
    return () => {
      frame.removeEventListener("load", attach)
      observer?.disconnect()
      observedDocument?.removeEventListener("toggle", resize, true)
      observedDocument?.removeEventListener("click", handleLinkClick, true)
      timers.forEach((timer) => window.clearTimeout(timer))
      if (rafRef.current !== null) {
        window.cancelAnimationFrame(rafRef.current)
        rafRef.current = null
      }
    }
  }, [resize, srcDoc])

  return (
    <div className="relative">
      {blocked.count > 0 && !showRemote && (
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => setShowRemote(true)}
          className="mb-2 h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
        >
          {uiText("显示远程图片")}
        </Button>
      )}
      <iframe
        ref={iframeRef}
        data-blue-mail-i18n-ignore
        title={translateUiText("邮件正文", language)}
        className={className || "block w-full border-0 bg-white"}
        sandbox="allow-same-origin allow-popups allow-popups-to-escape-sandbox"
        referrerPolicy="no-referrer"
        srcDoc={srcDoc}
        style={{ height }}
      />
    </div>
  )
}
