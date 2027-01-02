import * as React from "react"
import { Copy, FileText, WrapText } from "lucide-react"
import { ActionLabel } from "@/components/action-label"
import { mailReaderActionClassName } from "@/lib/mail-reader-styles"
import { MailTextSearchActions } from "@/components/mail-text-search-actions"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { uiText } from "@/lib/language"
import { copyToClipboard } from "@/lib/clipboard"
import { toast } from "@/hooks/use-toast"
import { cn } from "@/lib/utils"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  decodeTextAttachment,
  textPreviewEncoding,
  textPreviewEncodings,
  type TextPreviewEncoding,
  textPreviewMatches,
} from "@/lib/mail-text-preview"

export function TextAttachmentPreview({
  bytes,
  contentType,
  fallbackContentType = "",
  searchRef,
}: {
  bytes: ArrayBuffer
  contentType: string
  fallbackContentType?: string
  searchRef: React.RefObject<HTMLInputElement | null>
}) {
  // 同一下载快照上切换解码方式，搜索和复制只使用当前预览文本。
  const [encoding, setEncoding] = React.useState(() =>
    textPreviewEncoding(bytes, contentType, fallbackContentType)
  )
  const text = React.useMemo(() => decodeTextAttachment(bytes, encoding), [bytes, encoding])
  const [wrap, setWrap] = React.useState(true)
  const [caseSensitive, setCaseSensitive] = React.useState(false)
  const [query, setQuery] = React.useState("")
  const [index, setIndex] = React.useState(0)
  const active = React.useRef<HTMLElement>(null)
  const selector = (
    <Select
      value={encoding}
      onValueChange={(value) => {
        setEncoding(value as TextPreviewEncoding)
        setIndex(0)
      }}
    >
      <SelectTrigger
        aria-label={uiText("文本编码")}
        className="h-8 w-full min-w-0 gap-1.5 bg-card px-2 text-xs @md:w-32 @md:px-2.5"
      >
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {textPreviewEncodings.map((name) => (
          <SelectItem key={name} value={name}>
            {name}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
  // 无大小写且不含孤立代理码元的查询，在两种设置下均按相同字面量匹配。
  const matchingCaseSensitive = caseSensitive && /[\p{Cased}\p{Cs}]/u.test(query)
  const matches = React.useMemo(
    () => textPreviewMatches(text ?? "", query, matchingCaseSensitive),
    [text, query, matchingCaseSensitive]
  )
  const offset = matches[index]
  function scrollToMatch() {
    active.current?.scrollIntoView({ block: "center", inline: "nearest" })
  }
  React.useLayoutEffect(scrollToMatch, [offset, query, wrap, encoding])
  function advance(direction: number) {
    if (matches.length === 1) return scrollToMatch()
    if (matches.length) setIndex((i) => (i + direction + matches.length) % matches.length)
  }
  const empty = (
    <p className="flex min-h-24 flex-1 flex-col items-center justify-center gap-3 p-4 text-center text-sm text-muted-foreground">
      <span
        aria-hidden="true"
        className="grid size-10 place-items-center rounded-xl border border-border/80 bg-card text-brand-strong"
      >
        <FileText className="size-5" />
      </span>
      {uiText("文件为空。")}
    </p>
  )
  if (!bytes.byteLength) return <div className="flex h-full">{empty}</div>
  return (
    <div className="@container flex h-full min-w-0 flex-col">
      <div className="grid shrink-0 grid-cols-2 items-center gap-2 border-b border-border/80 bg-muted/45 p-2 @md:flex @md:flex-wrap @md:px-3">
        <span className="mr-auto text-sm font-semibold text-foreground">
          {uiText("纯文本预览")}
        </span>
        {selector}
        {text && (
          <>
            <Button
              type="button"
              size="sm"
              variant={wrap ? "secondary" : "outline"}
              aria-pressed={wrap}
              className={cn(
                "min-w-0 max-w-full px-2.5 aria-pressed:border-brand/30 aria-pressed:bg-brand-soft aria-pressed:text-brand-strong forced-colors:aria-pressed:border-[ButtonText] forced-colors:aria-pressed:underline aria-pressed:[&>svg]:text-icon-selected",
                mailReaderActionClassName
              )}
              onClick={() => setWrap((value) => !value)}
            >
              <ActionLabel icon={WrapText}>{uiText("自动换行")}</ActionLabel>
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              className={cn("min-w-0 max-w-full px-2.5", mailReaderActionClassName)}
              onClick={async () => {
                const copied = await copyToClipboard(text)
                toast({ title: uiText(copied ? "附件文本已复制" : "复制失败，请手动选择文本") })
              }}
            >
              <ActionLabel icon={Copy}>{uiText("复制文本")}</ActionLabel>
            </Button>
          </>
        )}
      </div>
      {text === null ? (
        <p
          role="alert"
          className="m-3 rounded-lg border border-warning-border bg-warning-soft p-3 text-sm leading-6 text-warning-strong"
        >
          {uiText("无法按 {0} 读取文本，请切换编码或下载后查看。", [encoding])}
        </p>
      ) : !text ? (
        empty
      ) : (
        <>
          <div className="@container/find flex shrink-0 flex-wrap items-center gap-2 border-b border-border/80 bg-muted/20 p-2 @md:px-3">
            <Input
              ref={searchRef}
              type="search"
              className="h-8 min-w-0 flex-1 basis-32 bg-card px-2.5 shadow-none placeholder:text-sm"
              aria-label={uiText("在附件中查找")}
              aria-keyshortcuts="Control+F Meta+F"
              placeholder={uiText("在附件中查找")}
              autoComplete="off"
              spellCheck={false}
              maxLength={256}
              value={query}
              onChange={(event) => {
                setQuery(event.target.value)
                setIndex(0)
              }}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
                if (event.key === "Escape" && query) {
                  event.preventDefault()
                  event.stopPropagation()
                  setQuery("")
                  setIndex(0)
                  return
                }
                if (event.key !== "Enter") return
                event.preventDefault()
                advance(event.shiftKey ? -1 : 1)
              }}
            />
            <MailTextSearchActions
              caseSensitive={caseSensitive}
              hasQuery={!!query}
              index={index}
              count={matches.length}
              onAdvance={advance}
              onToggleCase={() => {
                setCaseSensitive((value) => !value)
                setIndex(0)
                searchRef.current?.focus()
              }}
            />
          </div>
          <pre
            tabIndex={0}
            className="min-h-20 flex-1 overflow-auto overscroll-contain bg-card p-3 text-sm leading-6 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-brand @md:p-5"
            style={{
              whiteSpace: wrap ? "pre-wrap" : "pre",
              overflowWrap: wrap ? "anywhere" : "normal",
            }}
          >
            {offset === undefined ? (
              text
            ) : (
              <>
                {text.slice(0, offset)}
                <mark
                  ref={active}
                  className="rounded-sm bg-amber-200 text-amber-950 ring-1 ring-amber-400 dark:bg-amber-300"
                >
                  {text.slice(offset, offset + query.length)}
                </mark>
                {text.slice(offset + query.length)}
              </>
            )}
          </pre>
        </>
      )}
    </div>
  )
}
