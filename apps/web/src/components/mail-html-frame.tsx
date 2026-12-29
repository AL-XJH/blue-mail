import * as React from "react"
import {
  buildMailFrameSrcDoc,
  constrainMailStyleSheets,
  createMailBannerFitter,
} from "@/components/mail-frame-document"
import { openReaderMailto, type ComposeToAddress } from "@/lib/mail-mailto"

import { stripRemoteCss } from "@/lib/mail-remote-css"
import { rebuildSrcsetWithoutRemote } from "@/lib/srcset"
import { translateUiText, uiText, useLanguage } from "@/lib/language"
import { Button } from "@/components/ui/button"
import { ImageOff, Search } from "lucide-react"
import { cn } from "@/lib/utils"
import { useMe } from "@/hooks/use-me"

type FindModule = typeof import("@/components/mail-body-find")

// 加载失败时保留已打开的正文和选区，关闭后再打开可重试。
function DeferredBodyFind(props: React.ComponentProps<FindModule["default"]>) {
  const [loaded, setLoaded] = React.useState<FindModule | null>()
  React.useEffect(() => {
    let active = true
    void import("@/components/mail-body-find").then(
      (module) => {
        if (active) setLoaded(module)
      },
      () => {
        if (active) setLoaded(null)
      }
    )
    return () => {
      active = false
    }
  }, [])
  if (loaded) return <loaded.default {...props} />
  return (
    <div className="mb-3 flex items-center gap-2 text-sm text-muted-foreground">
      <span role="status">
        {uiText(loaded === null ? "查找正文加载失败，请关闭后重试。" : "加载中...")}
      </span>
      <Button type="button" variant="ghost" size="sm" onClick={props.onClose}>
        {uiText("关闭查找")}
      </Button>
    </div>
  )
}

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
  function filterSrcset(element: Element) {
    const value = element.getAttribute("srcset")
    if (!value) return
    const rebuilt = rebuildSrcsetWithoutRemote(value, isRemote)
    if (rebuilt === null) return
    if (rebuilt) element.setAttribute("srcset", rebuilt)
    else element.removeAttribute("srcset")
    count++
  }
  function removeRemote(element: Element, attribute: string) {
    const value = element.getAttribute(attribute)
    if (!value || !isRemote(value)) return
    element.removeAttribute(attribute)
    count++
  }
  // 同一元素可能同时带多个资源和内联样式。只遍历一次，避免按属性反复查询全文。
  const walker = doc.createTreeWalker(doc, NodeFilter.SHOW_ELEMENT)
  while (walker.nextNode()) {
    const element = walker.currentNode as Element
    const tag = element.localName
    if (tag === "style") {
      const stripped = stripRemoteCss(element.textContent || "")
      if (stripped !== null) {
        element.textContent = stripped
        count++
      }
    }
    if (!element.hasAttributes()) continue
    switch (tag) {
      case "img":
      case "source":
        removeRemote(element, "src")
        filterSrcset(element)
        break
      case "video":
        removeRemote(element, "src")
        removeRemote(element, "poster")
        break
      case "audio":
      case "track":
      case "embed":
      case "iframe":
        removeRemote(element, "src")
        break
      case "input":
        if (element.getAttribute("type")?.toLowerCase() === "image") removeRemote(element, "src")
        break
      case "image":
      case "use":
      case "feImage":
        removeRemote(element, "href")
        removeRemote(element, "xlink:href")
        break
      case "object":
        removeRemote(element, "data")
        break
    }
    removeRemote(element, "background")
    const style = element.getAttribute("style")
    if (style) {
      const stripped = stripRemoteCss(style)
      if (stripped !== null) {
        element.setAttribute("style", stripped)
        count++
      }
    }
  }
  return { html: doc.documentElement.outerHTML, count }
}

// srcDoc 内的系统配色偏好可能与应用主题不同。只同步纯文本阅读器所需的颜色，
// 避免切换主题时重载正文、丢失查找高亮和选区。发件人 HTML 保留原样。
function syncPlainTheme(frame: HTMLIFrameElement) {
  const root = frame.contentDocument?.documentElement
  if (!root) return
  const colors = getComputedStyle(document.documentElement)
  for (const property of [
    "--card",
    "--foreground",
    "--brand-strong",
    "--muted-foreground",
    "--border",
  ]) {
    root.style.setProperty(property, colors.getPropertyValue(property))
  }
}

function stylePlainMessage(event: React.SyntheticEvent<HTMLIFrameElement>) {
  const doc = event.currentTarget.contentDocument
  if (!doc?.head) return
  syncPlainTheme(event.currentTarget)
  const style = doc.createElement("style")
  style.textContent = `html, body { background: hsl(var(--card)); color: hsl(var(--foreground)); }
    body { padding: 16px; font-size: 15px; line-height: 1.8; }
    pre { margin: 0; font: inherit; unicode-bidi: plaintext; }
    a { color: hsl(var(--brand-strong)); text-underline-offset: 3px; }
    blockquote, .mail-quoted-history > summary { color: hsl(var(--muted-foreground)); }
    blockquote { border-color: hsl(var(--border)); }`
  doc.head.append(style)
}

export function MailHtmlFrame({
  findQuery,
  findTerms,
  bodyHtml,
  bodyText,
  className,
  minHeight = 180,
  cidImages,
  onComposeTo,
  toolbarStatus,
  toolbarActions,
}: {
  toolbarStatus?: React.ReactNode
  toolbarActions?: React.ReactNode
  onComposeTo?: ComposeToAddress
  findQuery?: string
  findTerms?: readonly string[]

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
  const findTrigger = React.useRef<HTMLButtonElement>(null)
  const [finding, setFinding] = React.useState(false)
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
  const srcDoc = React.useMemo(
    () => buildMailFrameSrcDoc(activeHtml, bodyText || "", language, cidImages, showRemote),
    [activeHtml, bodyText, language, showRemote, cidImages]
  )

  const plainReader = !activeHtml.trim()
  React.useEffect(() => {
    const frame = iframeRef.current
    if (!plainReader || !frame) return
    const observer = new MutationObserver(() => syncPlainTheme(frame))
    observer.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["class", "data-palette", "data-contrast"],
    })
    return () => observer.disconnect()
  }, [plainReader])

  const measureFrame = React.useCallback(() => {
    const frame = iframeRef.current
    const doc = frame?.contentDocument
    if (!frame || !doc) return
    const body = doc.body
    const html = doc.documentElement
    // Measure without the previous viewport height, so collapsing a quote can
    // shrink the frame again instead of leaving a large empty area.
    // 测量会同步触发布局。临时保留外层高度，避免延迟测量或图片加载
    // 把阅读器的滚动位置（包括刚定位的查找结果）钳回页首。
    const wrapper = frame.parentElement
    if (wrapper) wrapper.style.minHeight = wrapper.offsetHeight + "px"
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
    if (wrapper) wrapper.style.minHeight = ""
    setHeight(nextHeight)
  }, [minHeight])

  React.useLayoutEffect(() => {
    setHeight(260)
    const frame = iframeRef.current
    if (!frame) return
    let observer: ResizeObserver | undefined
    let observedDocument: Document | null = null
    let fitBanners: (() => void) | undefined
    let raf: number | undefined
    // 合并图片加载和 ResizeObserver 通知，每帧只校正和测量一次。
    const resize = () => {
      if (raf !== undefined) return
      raf = window.requestAnimationFrame(() => {
        raf = undefined
        if (observedDocument === frame.contentDocument) fitBanners?.()
        measureFrame()
      })
    }
    const timers = [
      window.setTimeout(resize, 0),
      window.setTimeout(resize, 120),
      window.setTimeout(resize, 600),
    ]
    // 邮件里的「中文 / English」切换按钮是 <a href="#zh">。frame 的高度等于内容高度，
    // 它自己没得滚，所以要把父页面的滚动容器滚到锚点位置，用户才看得到效果。
    const handleFrameClick = (event: MouseEvent) => {
      const target = event.target as Element | null
      const anchor = target?.closest?.("a, area")
      if (!anchor) return
      const href = (anchor.getAttribute("href") || anchor.getAttribute("xlink:href") || "").trim()
      if (!href.startsWith("#")) {
        openReaderMailto(event, href, compose.current)
        if (event.defaultPrevented) return
        // 一些浏览器不遵循 SVG 链接的 target，沿用显式的新标签打开方式。
        if (anchor.namespaceURI === "http://www.w3.org/2000/svg") {
          event.preventDefault()
          if (/^(?:https?:|mailto:|tel:)/i.test(href))
            window.open(href, "_blank", "noopener,noreferrer")
        }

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
    const detach = () => {
      observer?.disconnect()
      observedDocument?.removeEventListener("toggle", resize, true)
      observedDocument?.removeEventListener("load", resize, true)
      observedDocument?.removeEventListener("click", handleFrameClick, true)
    }
    const attach = () => {
      detach()
      const doc = frame.contentDocument
      if (!doc) return
      observedDocument = doc
      constrainMailStyleSheets(doc)
      fitBanners = createMailBannerFitter(doc)
      doc.addEventListener("toggle", resize, true)
      doc.addEventListener("load", resize, true)
      doc.addEventListener("click", handleFrameClick, true)

      resize()
      if ("ResizeObserver" in window) {
        observer = new ResizeObserver(resize)
        observer.observe(doc.documentElement)
        if (doc.body) observer.observe(doc.body)
      }
    }
    frame.addEventListener("load", attach)
    return () => {
      frame.removeEventListener("load", attach)
      detach()

      timers.forEach((timer) => window.clearTimeout(timer))
      if (raf !== undefined) window.cancelAnimationFrame(raf)
    }
  }, [measureFrame, srcDoc])

  return (
    <div className="relative min-w-0">
      {(toolbarStatus || findQuery !== undefined || (blocked.count > 0 && !showRemote)) && (
        <div
          className={cn(
            "mb-3 flex flex-wrap items-center justify-between gap-2",
            toolbarStatus && "rounded-lg border border-brand/20 bg-brand-soft/60 px-3 py-2 text-sm"
          )}
        >
          {toolbarStatus}
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            {toolbarActions}
            {blocked.count > 0 && !showRemote && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => setShowRemote(true)}
                className="h-8 gap-1.5 border-warning-border bg-warning-soft px-2 text-xs text-warning-strong shadow-none hover:border-warning/50 hover:bg-warning-soft hover:text-warning-strong [&_svg]:size-3.5"
              >
                <ImageOff />
                {uiText("显示远程图片")}
              </Button>
            )}
            {findQuery !== undefined &&
              (finding ? (
                <DeferredBodyFind
                  frameRef={iframeRef}
                  initial={findQuery}
                  terms={findTerms}
                  onClose={() => {
                    setFinding(false)
                    window.requestAnimationFrame(() =>
                      findTrigger.current?.focus({ preventScroll: true })
                    )
                  }}
                />
              ) : (
                <Button
                  ref={findTrigger}
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="h-8 gap-1.5 border-border/80 bg-card px-2 text-xs text-muted-foreground hover:border-brand/30 hover:bg-brand-soft hover:text-brand-strong [&_svg]:size-3.5"
                  onClick={() => setFinding(true)}
                >
                  <Search className="size-3.5" />
                  {uiText("查找正文")}
                </Button>
              ))}
          </div>
        </div>
      )}
      <iframe
        ref={iframeRef}
        data-blue-mail-i18n-ignore
        title={translateUiText("邮件正文", language)}
        className={
          className ||
          cn(
            "block w-full border-0 bg-white",
            findQuery !== undefined &&
              "rounded-lg shadow-[var(--control-shadow)] ring-1 ring-border/80",
            plainReader && "bg-card"
          )
        }
        onLoad={plainReader ? stylePlainMessage : undefined}
        sandbox="allow-same-origin allow-popups allow-popups-to-escape-sandbox"
        referrerPolicy="no-referrer"
        srcDoc={srcDoc}
        style={{ height }}
      />
    </div>
  )
}
