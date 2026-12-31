import * as React from "react"
import { ChevronDown, ChevronUp, X } from "lucide-react"
import { mailQuoteSelector } from "@/components/mail-frame-document"
import { Button } from "@/components/ui/button"
import { uiText } from "@/lib/language"
import { cn } from "@/lib/utils"
import { Input } from "@/components/ui/input"
import { createMailBodyFinder } from "@/lib/mail-body-finder"
import { createMailSearch } from "@/lib/mail-search"
import { MAX_SEARCH_QUERY_LENGTH } from "@/lib/mail-pagination"

// 查找栏在沙箱外。只在用户打开它时读取当前 iframe，不把关键词拼进 srcDoc。
export default function MailBodyFind({
  frameRef,
  barRef,
  pendingFragment,
  initial,
  terms,
  onClose,
}: {
  frameRef: React.RefObject<HTMLIFrameElement | null>
  barRef: React.RefObject<HTMLDivElement | null>
  pendingFragment: React.RefObject<Element | null>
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
  type FinderCache = { doc: Document; width: number; term: string; find?: BodyFinder }
  const finder = React.useRef<FinderCache | undefined>(undefined)
  const [followingFragment, setFollowingFragment] = React.useState(false)
  const [revision, refresh] = React.useReducer((value) => value + 1, 0)
  const [quotes, setQuotes] = React.useState<"collapsed" | "expanded">()
  const active = result?.ranges[index]
  // 重建索引后，前面的命中数可能改变。按原文字位置恢复当前命中。
  const indexAfterRefresh = React.useEffectEvent((ranges: Range[]) => {
    if (!active) return 0
    const position = ranges.findIndex(
      (range) =>
        range.startContainer === active.startContainer && range.startOffset === active.startOffset
    )
    return Math.max(0, position)
  })
  React.useLayoutEffect(() => {
    input.current?.focus({ preventScroll: true })
    input.current?.select()
  }, [])
  React.useEffect(() => {
    const frame = frameRef.current
    if (!frame || typeof ResizeObserver === "undefined") return
    // 只跟踪正文视口宽度。图片和引用导致的高度测量不应触发全文重扫。
    let width = frame.clientWidth
    let resizeTimer: number | undefined
    const observer = new ResizeObserver(() => {
      const next = frame.clientWidth
      if (next === width) return
      width = next
      window.clearTimeout(resizeTimer)
      if (!finder.current || finder.current.width === width) return
      resizeTimer = window.setTimeout(() => {
        // 拖动期间输入新词或展开引用，可能已经按新宽度建好索引。
        if (finder.current && finder.current.width !== width) refresh()
      }, 120)
    })
    observer.observe(frame)
    return () => {
      observer.disconnect()
      window.clearTimeout(resizeTimer)
    }
  }, [frameRef])
  React.useEffect(() => {
    const frame = frameRef.current
    if (!frame) return
    // 多段引用一次展开时会逐个派发 toggle。按同一批 open 属性变更重建一次索引。
    const observer = new MutationObserver(() => {
      // 目录链接展开正文时仍更新匹配数和高亮，等用户换词或翻到别处再滚动。
      const destination = pendingFragment.current
      setFollowingFragment(!!destination)
      changed(destination?.ownerDocument)
    })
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
    function changed(keepPositionIn?: Document | null) {
      updateQuotes()
      // 同一正文的慢图片加载完成或目录跳转时只需重建文本索引。
      const cached = finder.current
      if (cached && cached.doc === keepPositionIn) cached.find = undefined
      else finder.current = undefined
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
      changed(frame.contentDocument)
    }
    observe()
    updateQuotes()
    frame.addEventListener("load", loaded)
    return () => {
      observer.disconnect()
      frame.removeEventListener("load", loaded)
    }
  }, [frameRef, pendingFragment])
  React.useEffect(() => {
    const frame = frameRef.current
    const doc = frame?.contentDocument
    if (!term || !frame || !doc?.body) {
      setIndex(0)
      setResult(undefined)
      return
    }
    const width = frame.clientWidth
    const cached = finder.current?.doc === doc ? finder.current : undefined
    if (cached?.term !== term) setFollowingFragment(false)
    const find = cached?.width === width && cached.find ? cached.find : createMailBodyFinder(doc)
    finder.current = { doc, width, term, find }
    const matches = find(term)
    setIndex(cached?.term === term ? indexAfterRefresh(matches.ranges) : 0)
    setResult(matches)
    const view = doc.defaultView
    const registry = view?.CSS?.highlights
    if (!registry || !view.Highlight) return
    registry.set("mail-find", new view.Highlight(...matches.ranges))
    return () => {
      registry.delete("mail-find")
    }
  }, [term, frameRef, revision])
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
      const viewport = frame.closest(
        "[data-radix-scroll-area-viewport], [data-mail-reader-viewport]"
      )
      if (!viewport || frame.contentDocument !== doc || followingFragment) return
      const top = frame.getBoundingClientRect().top + active.getBoundingClientRect().top
      // 窄屏换行或展开搜索词后，命中仍应位于查找栏下方的可读区域中央。
      const center = (viewport.clientHeight + (barRef.current?.offsetHeight ?? 0)) / 2
      viewport.scrollBy({
        top: top - viewport.getBoundingClientRect().top - center,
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
  }, [active, frameRef, barRef, followingFragment])
  const count = result?.ranges.length ?? 0
  const move = (delta: number) => {
    setFollowingFragment(false)
    if (count) setIndex((previous) => (previous + delta + count) % count)
  }
  return (
    <div
      ref={barRef}
      role="search"
      aria-label={uiText("查找正文")}
      className="sticky top-0 z-10 mb-3 flex max-h-[30dvh] min-w-0 flex-wrap items-center justify-end gap-1.5 overflow-y-auto rounded-xl border border-border/80 bg-card p-2 text-sm shadow-[var(--control-shadow)] focus-within:border-brand/40"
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
                setFollowingFragment(false)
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
