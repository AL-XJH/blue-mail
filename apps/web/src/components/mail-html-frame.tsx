import * as React from "react"
import { buildMailFrameSrcDoc, mailQuoteSelector } from "@/components/mail-content"
import { openReaderMailto, type ComposeToAddress } from "@/lib/mail-mailto"

import { stripRemoteCss } from "@/lib/mail-remote-css"
import { rebuildSrcsetWithoutRemote } from "@/lib/srcset"
import { translateUiText, uiText, useLanguage } from "@/lib/language"
import { Button } from "@/components/ui/button"
import { ChevronDown, ChevronUp, ImageOff, Search, X } from "lucide-react"
import { Input } from "@/components/ui/input"
import { createMailBodyFinder } from "@/lib/mail-html-text"
import { createMailSearch } from "@/lib/mail-search"
import { MAX_SEARCH_QUERY_LENGTH } from "@/lib/mail-pagination"
import { cn } from "@/lib/utils"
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
}: {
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

  const rafRef = React.useRef<number | null>(null)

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
    const attach = () => {
      const doc = frame.contentDocument
      if (!doc) return
      observedDocument?.removeEventListener("toggle", resize, true)
      observedDocument?.removeEventListener("click", handleFrameClick, true)
      observedDocument = doc
      doc.addEventListener("toggle", resize, true)
      doc.addEventListener("click", handleFrameClick, true)

      observer?.disconnect()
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
      observedDocument?.removeEventListener("click", handleFrameClick, true)

      timers.forEach((timer) => window.clearTimeout(timer))
      if (rafRef.current !== null) {
        window.cancelAnimationFrame(rafRef.current)
        rafRef.current = null
      }
    }
  }, [resize, srcDoc])

  return (
    <div className="relative min-w-0">
      {blocked.count > 0 && !showRemote && (
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => setShowRemote(true)}
          className="mr-2 mb-3 h-8 gap-1.5 border-warning-border bg-warning-soft px-2 text-xs text-warning-strong shadow-none hover:border-warning/50 hover:bg-warning-soft hover:text-warning-strong [&_svg]:size-3.5"
        >
          <ImageOff />
          {uiText("显示远程图片")}
        </Button>
      )}
      {findQuery !== undefined &&
        (finding ? (
          <MailBodyFind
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
            className="mb-3 h-8 gap-1.5 border-border/80 bg-card px-2 text-xs text-muted-foreground hover:border-brand/30 hover:bg-brand-soft hover:text-brand-strong [&_svg]:size-3.5"
            onClick={() => setFinding(true)}
          >
            <Search className="size-3.5" />
            {uiText("查找正文")}
          </Button>
        ))}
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

// 查找栏在沙箱外。只在用户打开它时读取当前 iframe，不把关键词拼进 srcDoc。
function MailBodyFind({
  frameRef,
  initial,
  terms,
  onClose,
}: {
  frameRef: React.RefObject<HTMLIFrameElement | null>
  initial: string
  terms?: readonly string[]
  onClose: () => void
}) {
  const input = React.useRef<HTMLInputElement>(null)
  const [search] = React.useState(() => createMailSearch(initial))
  const value = React.useSyncExternalStore(search.subscribe, search.getEditingInput)
  const term = React.useSyncExternalStore(search.subscribe, search.getListInput)
  const [index, setIndex] = React.useState(0)
  type BodyFinder = ReturnType<typeof createMailBodyFinder>
  const [result, setResult] = React.useState<ReturnType<BodyFinder>>()
  const finder = React.useRef<BodyFinder | undefined>(undefined)
  const [revision, refresh] = React.useReducer((value) => value + 1, 0)
  const [quotes, setQuotes] = React.useState<"collapsed" | "expanded">()
  React.useLayoutEffect(() => {
    input.current?.focus({ preventScroll: true })
    input.current?.select()
  }, [])
  React.useEffect(() => {
    const frame = frameRef.current
    if (!frame) return
    // 多段引用一次展开时会逐个派发 toggle。按同一批 open 属性变更重建一次索引。
    const observer = new MutationObserver(changed)
    function updateQuotes() {
      const doc = frame?.contentDocument
      const history = doc?.querySelectorAll<HTMLDetailsElement>(mailQuoteSelector)
      setQuotes(
        !history?.length
          ? undefined
          : Array.from(history).every((item) => item.open)
            ? "expanded"
            : "collapsed"
      )
    }
    function changed() {
      updateQuotes()
      finder.current = undefined
      refresh()
    }
    const observe = () => {
      observer.disconnect()
      if (frame.contentDocument)
        observer.observe(frame.contentDocument, {
          subtree: true,
          attributes: true,
          attributeFilter: ["open"],
        })
    }
    const loaded = () => {
      observe()
      changed()
    }
    observe()
    updateQuotes()
    frame.addEventListener("load", loaded)
    return () => {
      observer.disconnect()
      frame.removeEventListener("load", loaded)
    }
  }, [frameRef])
  React.useEffect(() => {
    const doc = frameRef.current?.contentDocument
    setIndex(0)
    if (!term || !doc?.body) {
      setResult(undefined)
      return
    }
    finder.current ??= createMailBodyFinder(doc)
    const matches = finder.current(term)
    setResult(matches)
    const view = doc.defaultView
    const registry = view?.CSS?.highlights
    if (!registry || !view.Highlight) return
    registry.set("mail-find", new view.Highlight(...matches.ranges))
    return () => {
      registry.delete("mail-find")
    }
  }, [term, frameRef, revision])
  const active = result?.ranges[index]
  React.useEffect(() => {
    const frame = frameRef.current
    const doc = frame?.contentDocument
    if (!frame || !doc || !active || active.startContainer.ownerDocument !== doc) return
    const view = doc.defaultView
    const registry = view?.CSS?.highlights
    // 旧版浏览器退回当前命中的文本选区，保留用户后来手动改过的选区。
    const selection = registry && view.Highlight ? null : doc.getSelection()
    if (registry && view.Highlight) {
      const current = new view.Highlight(active)
      current.priority = 1
      registry.set("mail-current", current)
    } else if (selection) {
      selection.removeAllRanges()
      selection.addRange(active)
    }
    const raf = window.requestAnimationFrame(() => {
      const viewport = frame.closest("[data-radix-scroll-area-viewport]")
      if (!viewport || frame.contentDocument !== doc) return
      const top = frame.getBoundingClientRect().top + active.getBoundingClientRect().top
      viewport.scrollBy({
        top: top - viewport.getBoundingClientRect().top - viewport.clientHeight / 2,
      })
    })
    return () => {
      window.cancelAnimationFrame(raf)
      registry?.delete("mail-current")
      if (
        frame.isConnected &&
        frame.contentDocument === doc &&
        selection?.rangeCount &&
        selection.getRangeAt(0) === active
      )
        selection.removeAllRanges()
    }
  }, [active, frameRef])
  const count = result?.ranges.length ?? 0
  const move = (delta: number) => {
    if (count) setIndex((previous) => (previous + delta + count) % count)
  }
  return (
    <div
      role="search"
      aria-label={uiText("查找正文")}
      className="sticky top-0 z-10 mb-3 flex min-w-0 flex-wrap items-center justify-end gap-1.5 rounded-xl border border-border/80 bg-card p-2 shadow-[var(--control-shadow)] focus-within:border-brand/40"
      onKeyDown={(event) => {
        if (
          search.isComposing() ||
          event.nativeEvent.isComposing ||
          event.nativeEvent.keyCode === 229
        )
          return
        if (event.key === "Escape") {
          event.preventDefault()
          event.stopPropagation()
          onClose()
        } else if (event.key === "Enter" && event.target === input.current) {
          event.preventDefault()
          event.stopPropagation()
          if (term === undefined) search.setInput(value, true)
          else move(event.shiftKey ? -1 : 1)
        }
      }}
    >
      <div className="flex min-w-0 flex-[1_1_9rem] items-center gap-1.5">
        <Input
          ref={input}
          value={value}
          maxLength={MAX_SEARCH_QUERY_LENGTH}
          enterKeyHint="search"
          aria-label={uiText("查找可见正文")}
          placeholder={uiText("查找可见正文")}
          className="h-8 min-w-0 flex-1 bg-muted/50 px-2 text-sm shadow-none hover:border-brand/35 focus-visible:bg-card focus-visible:ring-brand/25"
          autoComplete="off"
          spellCheck={false}
          onCompositionStart={(event) => search.setComposition(event.currentTarget.value)}
          onCompositionEnd={(event) => {
            if (search.isComposing()) search.setInput(event.currentTarget.value)
          }}
          onChange={(event) => {
            if (search.isComposing()) {
              search.setComposition(event.currentTarget.value)
              return
            }
            // 切换搜索词会结束当前组合。浏览器仍可能派发该组合的最后一次输入。
            const native = event.nativeEvent as InputEvent
            if (
              native.isComposing ||
              native.inputType === "insertCompositionText" ||
              native.inputType === "insertFromComposition"
            )
              return
            search.setInput(event.currentTarget.value)
          }}
        />
        <span
          role="status"
          className={cn(
            "flex min-h-7 min-w-12 shrink-0 items-center justify-center rounded-md px-2 py-1 text-xs font-semibold tabular-nums empty:hidden",
            count ? "bg-brand-soft text-brand-strong" : "bg-warning-soft text-warning-strong"
          )}
        >
          {term && result
            ? count
              ? index + 1 + "/" + count + (result.truncated ? "+" : "")
              : uiText("无匹配")
            : null}
        </span>
      </div>
      <div className="flex shrink-0 items-center gap-0.5 rounded-lg border border-border/70 bg-muted/40 p-0.5 text-muted-foreground">
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-7 rounded-md hover:bg-brand-soft hover:text-brand-strong disabled:opacity-35"
          aria-label={uiText("上一处")}
          title={uiText("上一处 (Shift+Enter)")}
          disabled={!count}
          onClick={() => move(-1)}
        >
          <ChevronUp />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-7 rounded-md hover:bg-brand-soft hover:text-brand-strong disabled:opacity-35"
          aria-label={uiText("下一处")}
          title={uiText("下一处 (Enter)")}
          disabled={!count}
          onClick={() => move(1)}
        >
          <ChevronDown />
        </Button>
        <span aria-hidden className="mx-0.5 h-4 w-px bg-border/80" />
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-7 rounded-md hover:bg-destructive/10 hover:text-destructive dark:[--destructive:346_78%_76%]"
          aria-label={uiText("关闭查找")}
          onClick={onClose}
        >
          <X />
        </Button>
      </div>
      {quotes && (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          aria-expanded={quotes === "expanded"}
          className="h-7 min-w-29 gap-1 border-brand/20 bg-brand-soft/60 px-1.5 text-brand-strong hover:bg-brand-soft hover:text-brand-strong [&_svg]:size-3.5"
          onClick={() => {
            const doc = frameRef.current?.contentDocument
            doc?.querySelectorAll<HTMLDetailsElement>(mailQuoteSelector).forEach((item) => {
              item.open = quotes === "collapsed"
            })
            input.current?.focus({ preventScroll: true })
          }}
        >
          <ChevronDown
            aria-hidden
            className={cn(
              "transition-transform motion-reduce:transition-none",
              quotes === "expanded" && "rotate-180"
            )}
          />
          {uiText(quotes === "collapsed" ? "展开原邮件查找" : "收起原邮件")}
        </Button>
      )}
      {terms && terms.length > 1 && (
        <div
          role="group"
          aria-label={uiText("切换正文搜索词")}
          className="flex min-w-0 basis-full gap-1.5 overflow-x-auto border-t border-border/70 pt-1.5"
        >
          {terms.map((item) => (
            <Button
              type="button"
              key={item}
              variant="ghost"
              size="sm"
              title={item}
              aria-current={item === term || undefined}
              className="h-7 max-w-[75%] shrink-0 border-border/70 bg-muted/40 px-2 text-muted-foreground hover:border-brand/30 hover:text-brand-strong focus-visible:ring-inset aria-current:border-brand/35 aria-current:bg-brand-soft aria-current:text-brand-strong"
              onClick={() => {
                search.setInput(item, true)
                setIndex(0)
                input.current?.focus({ preventScroll: true })
              }}
            >
              <span className="truncate whitespace-pre">{item}</span>
            </Button>
          ))}
        </div>
      )}
    </div>
  )
}
