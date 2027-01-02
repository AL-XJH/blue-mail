import * as React from "react"
import {
  ChevronDown,
  CircleAlert,
  Clock3,
  Copy,
  Image,
  Link,
  MoveRight,
  PencilLine,
  RotateCcw,
  Save,
  Search,
  SearchX,
  Trash2,
  X,
} from "lucide-react"

import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Skeleton } from "@/components/ui/skeleton"
import { toast } from "@/hooks/use-toast"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { draftFilenameError, filenameStemEnd } from "@/lib/draft-file-name"
import { cn, formatBytes, isComposing } from "@/lib/utils"
import { MAX_TOTAL_ATTACHMENT_BYTES } from "@/lib/mail-size"
import { composeAttachmentProblem } from "@/lib/compose-attachment-intake"
import {
  filterReviewedRecipients,
  reviewRecipients,
  type RecipientRange,
  type ReviewedRecipient,
} from "@/lib/compose-recipients"

export const RejectedAttachments = React.memo(function RejectedAttachments({
  files,
  rejected,
  maxFileBytes,
  onResolve,
}: {
  files: File[]
  rejected: { id: number; file: File }[]
  maxFileBytes: number
  onResolve: (index: number | "all", retry: boolean) => number | undefined
}) {
  const [visible, setVisible] = React.useState(20)
  const group = React.useRef<HTMLDivElement>(null)
  const remaining = MAX_TOTAL_ATTACHMENT_BYTES - files.reduce((sum, file) => sum + file.size, 0)
  function resolve(
    event: React.MouseEvent<HTMLButtonElement>,
    index: number | "all",
    retry: boolean
  ) {
    const source = event.currentTarget
    const focused = document.activeElement === source
    const count = onResolve(index, retry)
    if (count === undefined || !focused) return
    const target = count > 0 ? group.current : source.closest<HTMLElement>('[role="dialog"]')
    target?.focus({ preventScroll: true })
  }
  function handleActionKeyDown(event: React.KeyboardEvent<HTMLButtonElement>) {
    if (event.key === "Enter" && event.repeat) event.preventDefault()
  }
  function reason(file: File) {
    switch (composeAttachmentProblem(file.size, maxFileBytes, files.length, remaining)) {
      case "file-size":
        return uiText("超过单个附件上限 {0}", [formatBytes(maxFileBytes)])
      case "count":
        return uiText("附件数量已达上限")
      case "total-size":
        return uiText("剩余空间 {0}", [formatBytes(Math.max(0, remaining))])
    }
  }
  return (
    <div
      ref={group}
      role="group"
      tabIndex={-1}
      aria-label={uiText("未添加的文件")}
      className="min-w-0 shrink-0 border-t border-border/70 bg-card px-3 py-3 sm:px-6"
    >
      <div className="overflow-hidden rounded-xl border border-warning-border bg-background shadow-[var(--control-shadow)]">
        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b border-warning-border bg-warning-soft px-2.5 py-2 sm:px-3">
          <span
            role="alert"
            className="flex min-w-0 flex-1 basis-52 items-start gap-2 text-sm leading-5 font-medium wrap-anywhere text-warning-strong"
          >
            <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            {uiText("{0} 个文件未添加，不会保存到草稿或发送", [rejected.length])}
          </span>
          {rejected.length > 1 && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className={cn("ml-auto min-w-0 max-w-full px-2", toolbarIconClass)}
              onKeyDown={handleActionKeyDown}
              onClick={(event) => resolve(event, "all", false)}
            >
              <ActionLabel icon={X}>{uiText("全部忽略")}</ActionLabel>
            </Button>
          )}
        </div>
        <div className="max-h-40 divide-y divide-border/70 overflow-y-auto">
          {rejected.slice(0, visible).map(({ id, file }, index) => {
            const problem = reason(file)
            return (
              <div
                key={id}
                className="flex flex-wrap items-center gap-x-3 gap-y-1 px-2.5 py-2 sm:px-3"
              >
                <div className="min-w-0 flex-1 basis-40 wrap-anywhere">
                  <bdi className="block text-sm leading-5 font-medium">{file.name}</bdi>
                  <span className="text-xs leading-5 tabular-nums text-muted-foreground">
                    {formatBytes(file.size)}
                    {problem && <span className="ml-2 text-warning-strong">{problem}</span>}
                  </span>
                </div>
                <div className="ml-auto flex min-w-0 max-w-full flex-wrap items-center justify-end gap-1">
                  {!problem && (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className={cn("min-w-0 max-w-full px-2", toolbarIconClass)}
                      aria-label={uiText("重试添加 {0}", [file.name])}
                      onKeyDown={handleActionKeyDown}
                      onClick={(event) => resolve(event, index, true)}
                    >
                      <ActionLabel icon={RotateCcw}>{uiText("重试添加")}</ActionLabel>
                    </Button>
                  )}
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    className={cn("min-w-0 max-w-full px-2", toolbarIconClass)}
                    aria-label={uiText("忽略 {0}", [file.name])}
                    onKeyDown={handleActionKeyDown}
                    onClick={(event) => resolve(event, index, false)}
                  >
                    <ActionLabel icon={X}>{uiText("忽略")}</ActionLabel>
                  </Button>
                </div>
              </div>
            )
          })}
          {visible < rejected.length && (
            <div className="px-2.5 py-1 sm:px-3">
              <Button
                type="button"
                variant="outline"
                size="sm"
                className={cn("min-w-0 max-w-full", toolbarIconClass)}
                onClick={() => setVisible(visible + 20)}
              >
                <ActionLabel icon={ChevronDown}>{uiText("显示更多")}</ActionLabel>
              </Button>
            </div>
          )}
        </div>
      </div>
    </div>
  )
})

export function ComposerSkeleton() {
  return (
    <div aria-busy="true" className="min-h-[330px] flex-auto shrink-0 bg-card sm:min-h-[420px]">
      <div
        aria-hidden="true"
        className="flex h-12 items-center gap-2 border-b bg-background px-3 sm:px-6"
      >
        <Skeleton className="size-7" />
        <Skeleton className="size-7" />
        <Skeleton className="h-7 w-16" />
        <Skeleton className="h-7 w-12" />
        <Skeleton className="ml-auto h-7 w-16" />
      </div>
      <div aria-hidden="true" className="space-y-4 px-4 py-5 sm:px-6">
        <Skeleton className="h-3 w-1/4" />
        <Skeleton className="h-3 w-4/5" />
        <Skeleton className="h-3 w-3/5" />
      </div>
    </div>
  )
}

export function ComposeField({
  label,
  htmlFor,
  children,
  action,
}: {
  label: string
  htmlFor: string
  children: React.ReactNode
  action?: React.ReactNode
}) {
  useUiLanguage()

  return (
    <div className="group flex min-w-0 shrink-0 items-start gap-2 border-b border-border/70 bg-card px-3 py-2 transition-colors focus-within:border-brand/45 sm:px-6">
      <Label
        htmlFor={htmlFor}
        className="flex h-9 w-14 shrink-0 items-center text-[13px] text-muted-foreground transition-colors group-focus-within:text-brand-strong sm:w-16 sm:text-sm"
      >
        {uiText(label)}
      </Label>
      <div className="flex min-w-0 flex-1 flex-col gap-1 sm:flex-row sm:items-center sm:gap-2 max-sm:[&_[role=listbox]]:-left-16">
        {children}
        {action}
      </div>
    </div>
  )
}

const recipientLabels = { to: "收件人", cc: "抄送", bcc: "密送" }

export const recipientToggleClass =
  "min-w-0 max-w-full px-2 forced-colors:aria-pressed:border-[ButtonText] forced-colors:aria-pressed:underline"

export function RecipientReview({
  to,
  cc,
  bcc,
  count,
  invalid,
  duplicates,
  onLocate,
  onMove,
  onRemove,
}: {
  to: string
  cc: string
  bcc: string
  count: number
  invalid: number
  duplicates: number
  onLocate: (range: RecipientRange) => void
  onMove: (item: ReviewedRecipient, target: RecipientRange["name"]) => void
  onRemove: (item: ReviewedRecipient) => void
}) {
  const [open, setOpen] = React.useState(false)
  const [moving, setMoving] = React.useState<ReviewedRecipient>()
  const [limit, setLimit] = React.useState(50)
  const [query, setQuery] = React.useState("")
  const [duplicatesOnly, setDuplicatesOnly] = React.useState(false)
  const toggleRef = React.useRef<HTMLButtonElement>(null)
  const searchRef = React.useRef<HTMLInputElement>(null)
  const pendingFilterFocus = React.useRef(false)
  const resultsRef = React.useRef<HTMLDivElement>(null)
  // 筛选时回到顶部，保留仍可见的行和按钮。展开更多时保持滚动位置。
  React.useLayoutEffect(() => {
    if (resultsRef.current) resultsRef.current.scrollTop = 0
  }, [query, duplicatesOnly])
  function updateFilter(text: string, repeated: boolean) {
    setQuery(text)
    setDuplicatesOnly(repeated)
    setMoving(undefined)
    setLimit(50)
  }
  // 未展开时不重扫地址。展开后优先显示需核对的项，原输入和实际投递顺序不变。
  const items = React.useMemo(() => {
    if (!open) return []
    const rows = reviewRecipients({ to, cc, bcc })
    return rows.sort(
      (a, b) => Number(a.valid) - Number(b.valid) || Number(b.duplicate) - Number(a.duplicate)
    )
  }, [open, to, cc, bcc])
  const visible = React.useMemo(
    () => filterReviewedRecipients(items, query, duplicatesOnly),
    [items, query, duplicatesOnly]
  )
  const showFilters = open && (items.length >= 6 || duplicates > 0 || !!query || duplicatesOnly)
  React.useLayoutEffect(() => {
    if (!pendingFilterFocus.current) return
    pendingFilterFocus.current = false
    ;(showFilters ? searchRef.current : toggleRef.current)?.focus({ preventScroll: true })
  }, [showFilters, query, duplicatesOnly])
  function clearFilter() {
    pendingFilterFocus.current = true
    updateFilter("", false)
  }
  return (
    <div className="@container min-w-0 shrink-0 border-b border-border/70 bg-muted/35 px-3 py-1 text-xs sm:px-6">
      <Button
        ref={toggleRef}
        type="button"
        variant="ghost"
        size="sm"
        className="group h-auto min-h-8 max-w-full flex-wrap justify-start gap-x-2 gap-y-1 px-1 py-1 text-left wrap-anywhere whitespace-normal tabular-nums aria-expanded:text-brand-strong"
        aria-expanded={open}
        onClick={() => {
          setOpen(!open)
          updateFilter("", false)
        }}
      >
        <span className="inline-flex items-center gap-1.5">
          <ChevronDown
            aria-hidden="true"
            className="text-icon-muted transition-[color,rotate] group-hover:text-icon-hover group-focus-visible:text-icon-hover group-aria-expanded:rotate-180 group-aria-expanded:text-icon-selected"
          />
          {uiText("核对收件人 · {0} 个不同地址", [count])}
        </span>
        {(duplicates > 0 || invalid > 0) && (
          <span className="inline-flex flex-wrap gap-1.5">
            {duplicates > 0 && (
              <span className="rounded-md border border-warning-border bg-warning-soft px-1.5 py-0.5 text-warning-strong">
                {uiText("{0} 项重复", [duplicates])}
              </span>
            )}
            {invalid > 0 && (
              <span className="rounded-md border border-destructive/20 bg-destructive/10 px-1.5 py-0.5 text-destructive">
                {uiText("{0} 项格式不完整", [invalid])}
              </span>
            )}
          </span>
        )}
      </Button>
      {showFilters && (
        <div className="flex flex-wrap items-center gap-1.5 py-1.5">
          <div className="group/search relative min-w-0 flex-1 basis-full @md:basis-44">
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-icon-muted transition-colors group-hover/search:text-icon-hover group-focus-within/search:text-icon-hover"
            />
            <Input
              ref={searchRef}
              className="h-8 bg-card pl-8 shadow-none placeholder:text-sm"
              role="searchbox"
              aria-label={uiText("筛选收件人姓名或邮箱")}
              placeholder={uiText("筛选姓名或邮箱")}
              autoComplete="off"
              spellCheck={false}
              maxLength={256}
              data-recipient-filter={query || duplicatesOnly ? "active" : "idle"}
              value={query}
              onChange={(event) => updateFilter(event.target.value, duplicatesOnly)}
              onKeyDown={(event) => {
                if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
                if (event.key === "Enter") event.preventDefault()
                if (event.key === "Escape" && (query || duplicatesOnly)) {
                  event.preventDefault()
                  event.stopPropagation()
                  clearFilter()
                }
              }}
            />
          </div>
          {(duplicates > 0 || duplicatesOnly) && (
            <Button
              type="button"
              size="sm"
              className={cn(recipientToggleClass, toolbarIconClass)}
              variant={duplicatesOnly ? "secondary" : "outline"}
              aria-pressed={duplicatesOnly}
              onClick={() => updateFilter(query, !duplicatesOnly)}
            >
              <ActionLabel icon={Copy}>{uiText("只看重复")}</ActionLabel>
            </Button>
          )}
          <span
            role="status"
            className="inline-flex items-center gap-1 px-1 tabular-nums text-muted-foreground"
          >
            {!visible.length && (
              <SearchX aria-hidden="true" className="size-4 shrink-0 text-icon-muted" />
            )}
            {visible.length
              ? uiText("{0} / {1} 项", [visible.length, items.length])
              : uiText("无匹配")}
          </span>
          {(query || duplicatesOnly) && (
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className={cn("ml-auto min-w-0 max-w-full px-2", toolbarIconClass)}
              onClick={clearFilter}
            >
              <ActionLabel icon={X}>{uiText("清除筛选")}</ActionLabel>
            </Button>
          )}
        </div>
      )}
      {open && visible.length > 0 && (
        <div
          ref={resultsRef}
          className="my-1 max-h-56 divide-y divide-border/70 overflow-y-auto rounded-lg border bg-card px-1.5"
        >
          <p className="px-1 py-1.5 leading-5 text-muted-foreground">
            {uiText(
              invalid ? "点击地址可定位并编辑，修正格式后可移动地址" : "点击地址可定位并编辑"
            )}
          </p>
          {visible.slice(0, limit).map((item) => (
            <RecipientReviewRow
              key={item.range.name + item.range.start}
              item={item}
              moving={moving === item}
              canMove={!invalid}
              setMoving={setMoving}
              setOpen={setOpen}
              onLocate={onLocate}
              onMove={onMove}
              onRemove={onRemove}
            />
          ))}
          {visible.length > limit && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className={cn("min-w-0 max-w-full", toolbarIconClass)}
              onClick={() => setLimit(limit + 50)}
            >
              <ActionLabel icon={ChevronDown}>
                {uiText("显示更多（剩余 {0} 项）", [visible.length - limit])}
              </ActionLabel>
            </Button>
          )}
        </div>
      )}
    </div>
  )
}

const RecipientReviewRow = React.memo(function RecipientReviewRow({
  item,
  moving,
  canMove,
  setMoving,
  setOpen,
  onLocate,
  onMove,
  onRemove,
}: Pick<React.ComponentProps<typeof RecipientReview>, "onLocate" | "onMove" | "onRemove"> & {
  item: ReviewedRecipient
  moving: boolean
  canMove: boolean
  setMoving: (item?: ReviewedRecipient) => void
  setOpen: (open: boolean) => void
}) {
  useUiLanguage()
  const { address, range, valid, duplicate } = item
  const copies = item.group?.count ?? 0
  return (
    <div>
      <div className="flex flex-wrap items-center justify-end gap-1 py-1">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="h-auto min-h-8 min-w-0 flex-1 basis-56 flex-wrap justify-start px-1 py-1 text-left font-normal wrap-anywhere whitespace-normal"
          onClick={() => {
            setOpen(false)
            setMoving(undefined)
            onLocate(range)
          }}
        >
          <span className="rounded-md bg-muted px-1 py-0.5 text-muted-foreground">
            {uiText(recipientLabels[range.name])}
          </span>
          <bdi className="min-w-0 flex-1 basis-24 text-[13px] leading-5">{address}</bdi>
          {!valid && <span className="text-destructive">{uiText("格式不完整")}</span>}
          {duplicate && <span className="text-warning-strong">{uiText("重复")}</span>}
        </Button>
        <div className="flex min-w-0 max-w-full flex-wrap justify-end gap-1">
          {canMove && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className={cn(
                "min-w-0 max-w-full px-2",
                toolbarIconClass,
                "aria-expanded:[&>svg]:text-icon-selected"
              )}
              aria-expanded={moving}
              aria-label={uiText("移动{0}中的 {1}", [uiText(recipientLabels[range.name]), address])}
              onClick={() => setMoving(moving ? undefined : item)}
            >
              <ActionLabel icon={moving ? X : MoveRight}>
                {uiText(moving ? "取消" : "移动")}
              </ActionLabel>
            </Button>
          )}
          <Button
            type="button"
            variant="destructive"
            size="sm"
            className="min-w-0 max-w-full px-2"
            aria-label={uiText("从{0}移除 {1}", [uiText(recipientLabels[range.name]), address])}
            onClick={() => {
              setMoving(undefined)
              onRemove(item)
            }}
          >
            <ActionLabel icon={Trash2}>{uiText("移除")}</ActionLabel>
          </Button>
        </div>
      </div>
      {moving && (
        <div className="mb-1 rounded-lg border border-brand/15 bg-brand-soft/50 px-2 py-1 leading-5">
          {copies > 1 && <p>{uiText("同一邮箱的 {0} 项会合并为选中的地址。", [copies])}</p>}
          {range.name === "bcc" && (
            <p className="flex gap-1.5 text-warning-strong">
              <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
              {uiText("移出密送后，普通群发时其他收件人可见此地址。")}
            </p>
          )}
          <div className="flex min-w-0 flex-wrap gap-1">
            {(["to", "cc", "bcc"] as const).map(
              (target) =>
                target !== range.name && (
                  <Button
                    key={target}
                    type="button"
                    variant="ghost"
                    size="sm"
                    className={cn("min-w-0 max-w-full px-2", toolbarIconClass)}
                    onClick={() => {
                      setMoving(undefined)
                      setOpen(false)
                      onMove(item, target)
                    }}
                  >
                    <ActionLabel icon={MoveRight}>
                      {uiText("移至{0}", [uiText(recipientLabels[target])])}
                    </ActionLabel>
                  </Button>
                )
            )}
          </div>
        </div>
      )}
    </div>
  )
})

export function RenameAttachmentDialog({
  file,
  onRename,
}: {
  file: File
  onRename: (name: string) => boolean
}) {
  const [editing, setEditing] = React.useState<File>()
  const [value, setValue] = React.useState("")
  const input = React.useRef<HTMLInputElement>(null)
  const id = React.useId()
  const open = editing === file
  const error = open ? draftFilenameError(file, value) : ""
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setEditing(next ? file : undefined)
        if (next) setValue(file.name)
      }}
    >
      <DialogTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-8"
          title={uiText("重命名附件")}
          aria-label={uiText("重命名附件 {0}", [file.name])}
        >
          <PencilLine />
        </Button>
      </DialogTrigger>
      {open && (
        <DialogContent
          className="sm:max-w-md"
          aria-describedby={undefined}
          onOpenAutoFocus={(event) => {
            event.preventDefault()
            input.current?.focus()
            input.current?.setSelectionRange(0, filenameStemEnd(file.name))
          }}
          onEscapeKeyDown={(event) => {
            if (event.isComposing || event.keyCode === 229 || event.repeat) event.preventDefault()
          }}
        >
          <form
            className="grid min-w-0 gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              event.stopPropagation()
              if (!error && onRename(value)) setEditing(undefined)
            }}
          >
            <DialogHeader>
              <DialogTitle>{uiText("重命名附件")}</DialogTitle>
            </DialogHeader>
            <div className="grid gap-2">
              <Label htmlFor={id}>{uiText("文件名")}</Label>
              <Input
                id={id}
                ref={input}
                value={value}
                autoComplete="off"
                aria-describedby={id + "-hint"}
                aria-invalid={!!error}
                onChange={(event) => setValue(event.target.value)}
              />
              <p
                id={id + "-hint"}
                role="status"
                className={cn("text-sm", error ? "text-destructive" : "text-muted-foreground")}
              >
                {uiText(error || "仅更改这封邮件中的附件名称，本地文件不受影响。")}
              </p>
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                className={cn("min-w-0", toolbarIconClass)}
                onClick={() => setEditing(undefined)}
              >
                <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
              </Button>
              <Button
                type="submit"
                className="min-w-0"
                disabled={!!error || value.trim() === file.name}
              >
                <ActionLabel icon={Save}>{uiText("重命名")}</ActionLabel>
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      )}
    </Dialog>
  )
}

export function ComposerDialogHeading({
  icon,
  children,
}: {
  icon: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <DialogHeader className="pr-8 text-left">
      <DialogTitle className="flex items-center gap-2.5 text-base leading-6 tracking-normal sm:text-lg">
        <span
          aria-hidden="true"
          className="grid size-8 shrink-0 place-items-center rounded-lg border border-brand/15 bg-brand-soft text-brand-strong [&_svg]:size-4"
        >
          {icon}
        </span>
        {children}
      </DialogTitle>
    </DialogHeader>
  )
}

export function ScheduleSendDialog({
  open,
  trigger,
  pending,
  initialSendAt,
  onOpenChange,
  onConfirm,
}: {
  open: boolean
  trigger: React.RefObject<HTMLButtonElement | null>
  pending: boolean
  initialSendAt?: string
  onOpenChange: (open: boolean) => void
  onConfirm: (sendAt: string) => void
}) {
  useUiLanguage()

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className="@container w-[min(94vw,28rem)] bg-card p-4 sm:p-5"
        aria-describedby={undefined}
        onCloseAutoFocus={(event) => {
          if (trigger.current && !trigger.current.disabled) {
            event.preventDefault()
            trigger.current.focus({ preventScroll: true })
          }
        }}
      >
        <ComposerDialogHeading icon={<Clock3 />}>{uiText("定时发送")}</ComposerDialogHeading>
        <DeferredScheduleForm
          pending={pending}
          initialSendAt={initialSendAt}
          onOpenChange={onOpenChange}
          onConfirm={onConfirm}
        />
      </DialogContent>
    </Dialog>
  )
}

type ScheduleModule = typeof import("@/lib/compose-schedule-form")

// 先打开弹窗锁住焦点，再加载表单。加载失败时保留未保存的草稿，关闭重开可重试。
function DeferredScheduleForm(props: React.ComponentProps<ScheduleModule["default"]>) {
  const [loaded, setLoaded] = React.useState<ScheduleModule | null>()
  React.useEffect(() => {
    let active = true
    void import("@/lib/compose-schedule-form").then(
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
  if (loaded === null)
    return (
      <p
        role="alert"
        className="flex items-start gap-2 rounded-lg border border-destructive/25 bg-destructive/5 px-3 py-2.5 text-sm leading-5 text-destructive"
      >
        <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
        {uiText("定时发送表单加载失败，请关闭后重试。")}
      </p>
    )
  if (!loaded)
    return (
      <div role="status" className="grid min-w-0 gap-4">
        <span className="sr-only">{uiText("加载中...")}</span>
        <div
          aria-hidden="true"
          className="grid gap-4 motion-reduce:[&_.skeleton-shimmer]:animate-none!"
        >
          {props.initialSendAt === undefined && (
            <div className="grid grid-cols-2 gap-2 @max-3xs:grid-cols-1">
              <Skeleton className="h-10" />
              <Skeleton className="h-10" />
              <Skeleton className="h-10" />
              <Skeleton className="h-10" />
            </div>
          )}
          <div className="grid gap-2">
            <Skeleton className="h-3.5 w-16" />
            <Skeleton className="h-9" />
            <Skeleton className="h-[42px]" />
          </div>
          <div className="grid grid-cols-2 justify-end gap-2 border-t pt-3 sm:flex @max-3xs:grid-cols-1">
            <Skeleton className="h-9 sm:w-16" />
            <Skeleton className="h-9 sm:w-24" />
          </div>
        </div>
      </div>
    )
  return <loaded.default {...props} />
}

export const toolbarIconClass =
  "[&>svg]:text-icon-muted [&>svg]:transition-[color,rotate] hover:[&>svg]:text-icon-hover focus-visible:[&>svg]:text-icon-hover aria-pressed:[&>svg]:text-icon-selected data-[state=open]:[&>svg]:text-icon-selected"

export const activeToolClass =
  "[&>svg]:text-icon-selected forced-colors:border-current forced-colors:underline"

export const toolbarTextClass =
  "w-8 min-w-0 max-w-full shrink-0 px-0 @xl/composer:w-auto @xl/composer:px-2"

export function ToolbarTextButton({
  label,
  icon,
  active,
  disabled,
  onClick,
}: {
  label: string
  icon: React.ReactNode
  active?: boolean
  disabled?: boolean
  onClick?: () => void
}) {
  useUiLanguage()

  return (
    <Button
      type="button"
      variant={active ? "secondary" : "ghost"}
      size="sm"
      className={cn(
        toolbarTextClass,
        toolbarIconClass,
        active
          ? activeToolClass
          : "text-icon-muted hover:text-icon-hover focus-visible:text-icon-hover"
      )}
      title={uiText(label)}
      aria-label={uiText(label)}
      aria-pressed={active || undefined}
      onMouseDown={(event) => event.preventDefault()}
      onClick={onClick}
      disabled={disabled}
    >
      {icon}
      <span className="hidden truncate @xl/composer:inline">{uiText(label)}</span>
    </Button>
  )
}

export type InsertDialogState = {
  kind: "link" | "image"
  selectedText: string
  url?: string
  alt?: string
  editing?: boolean
}
export type InsertDialogValue = { url: string; text: string; alt: string }

export function InsertContentDialog({
  state,
  onOpenChange,
  onConfirm,
}: {
  state: InsertDialogState | null
  onOpenChange: (open: boolean) => void
  onConfirm: (value: InsertDialogValue) => boolean
}) {
  useUiLanguage()

  const kind = state?.kind || "link"
  const [url, setUrl] = React.useState("")
  const [text, setText] = React.useState("")
  const [alt, setAlt] = React.useState("")
  const composing = React.useRef(false)

  React.useEffect(() => {
    if (!state) return
    composing.current = false
    setUrl(state.url || "")
    setText(state.kind === "link" ? state.selectedText : "")
    setAlt(state.alt || "")
  }, [state])

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!url.trim()) {
      toast({ title: uiText(kind === "link" ? "请输入链接地址" : "请输入图片地址") })
      return
    }
    if (!onConfirm({ url, text, alt })) {
      toast({
        title: uiText(
          kind === "link" ? "无法插入链接，请检查地址。" : "无法插入图片，请检查地址。"
        ),
      })
      return
    }
    onOpenChange(false)
  }

  return (
    <Dialog open={!!state} onOpenChange={onOpenChange}>
      <DialogContent
        className="w-[min(94vw,28rem)] bg-card p-4 sm:p-5"
        onCompositionStartCapture={() => {
          composing.current = true
        }}
        onCompositionEndCapture={() => {
          composing.current = false
        }}
        onEscapeKeyDown={(event) => {
          if (composing.current || isComposing(event)) event.preventDefault()
        }}
      >
        <form className="grid min-w-0 gap-4" onSubmit={submit}>
          <ComposerDialogHeading icon={kind === "link" ? <Link /> : <Image />}>
            {kind === "link"
              ? state?.editing
                ? uiText("编辑链接")
                : uiText("插入链接")
              : state?.editing
                ? uiText("编辑图片")
                : uiText("插入图片")}
          </ComposerDialogHeading>
          <div className="grid gap-2">
            <Label htmlFor="composer-insert-url">
              {kind === "link" ? uiText("链接地址") : uiText("图片地址")}
            </Label>
            <Input
              id="composer-insert-url"
              value={url}
              onChange={(event) => setUrl(event.target.value)}
              placeholder={
                kind === "link" ? "https://example.com" : "https://example.com/image.png"
              }
              autoFocus
            />
          </div>
          {kind === "link" ? (
            <div className="grid gap-2">
              <Label htmlFor="composer-insert-text">{uiText("显示文字")}</Label>
              <Input
                id="composer-insert-text"
                value={text}
                onChange={(event) => setText(event.target.value)}
                placeholder={uiText("默认使用链接地址")}
              />
            </div>
          ) : (
            <div className="grid gap-2">
              <Label htmlFor="composer-insert-alt">{uiText("替代文字")}</Label>
              <Input
                id="composer-insert-alt"
                value={alt}
                onChange={(event) => setAlt(event.target.value)}
                placeholder={uiText("图片说明")}
              />
            </div>
          )}
          <DialogFooter className="flex-row flex-wrap justify-end border-t pt-3 [&>button]:flex-1 sm:[&>button]:flex-none">
            <Button
              type="button"
              variant="outline"
              className={cn("min-w-0", toolbarIconClass)}
              onClick={() => onOpenChange(false)}
            >
              <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
            </Button>
            <Button type="submit" className="min-w-0">
              <ActionLabel icon={state?.editing ? Save : kind === "link" ? Link : Image}>
                {state?.editing ? uiText("更新") : uiText("插入")}
              </ActionLabel>
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export function ToolbarButton({
  label,
  children,
  active,
  onClick,
  disabled,
}: {
  label: string
  children: React.ReactNode
  active?: boolean
  onClick?: () => void
  disabled?: boolean
}) {
  useUiLanguage()

  return (
    <Button
      type="button"
      variant={active ? "secondary" : "ghost"}
      size="icon"
      className={cn("size-8", toolbarIconClass, active && activeToolClass)}
      title={uiText(label)}
      aria-label={uiText(label)}
      aria-pressed={active || undefined}
      onMouseDown={(event) => event.preventDefault()}
      onClick={onClick}
      disabled={disabled}
    >
      {children}
    </Button>
  )
}
