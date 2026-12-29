import * as React from "react"
import { CalendarClock, ChevronDown, CircleAlert, FileText, Image, Link } from "lucide-react"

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
import { cn, formatBytes } from "@/lib/utils"
import { MAX_TOTAL_ATTACHMENT_BYTES } from "@/lib/mail-size"
import { composeAttachmentProblem } from "@/lib/compose-attachment-intake"
import type { ReviewProps } from "@/lib/compose-recipient-review"

export const RejectedAttachments = React.memo(function RejectedAttachments({
  files,
  rejected,
  maxFileBytes,
  onResolve,
}: {
  files: File[]
  rejected: { file: File }[]
  maxFileBytes: number
  onResolve: (index: number | "all", retry: boolean) => void
}) {
  const [visible, setVisible] = React.useState(20)
  const remaining = MAX_TOTAL_ATTACHMENT_BYTES - files.reduce((sum, file) => sum + file.size, 0)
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
      role="group"
      aria-label={uiText("未添加的文件")}
      className="min-w-0 shrink-0 border-t border-border/70 bg-card px-3 py-3 sm:px-6"
    >
      <div className="overflow-hidden rounded-xl border border-warning-border bg-background shadow-[var(--control-shadow)]">
        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 border-b border-warning-border bg-warning-soft px-2.5 py-2 sm:px-3">
          <span
            role="alert"
            className="flex min-w-0 flex-1 basis-52 items-start gap-2 text-sm leading-5 font-medium text-warning-strong"
          >
            <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            {uiText("{0} 个文件未添加，不会保存到草稿或发送", [rejected.length])}
          </span>
          {rejected.length > 1 && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="ml-auto h-8 px-2 text-warning-strong hover:bg-warning-border/35 hover:text-warning-strong"
              onClick={() => onResolve("all", false)}
            >
              {uiText("全部忽略")}
            </Button>
          )}
        </div>
        <div className="max-h-40 divide-y divide-border/70 overflow-y-auto">
          {rejected.slice(0, visible).map(({ file }, index) => {
            const problem = reason(file)
            return (
              <div
                key={index}
                className="flex flex-wrap items-center gap-x-3 gap-y-1 px-2.5 py-2 sm:px-3"
              >
                <div className="min-w-0 flex-1 basis-32 [overflow-wrap:anywhere]">
                  <bdi className="block text-sm leading-5 font-medium">{file.name}</bdi>
                  <span className="text-xs leading-5 tabular-nums text-muted-foreground">
                    {formatBytes(file.size)}
                    {problem && <span className="ml-2 text-warning-strong">{problem}</span>}
                  </span>
                </div>
                <div className="ml-auto flex flex-wrap items-center justify-end gap-1">
                  {!problem && (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="border-brand/25 bg-brand-soft px-2 text-brand-strong hover:bg-brand-soft hover:text-brand-strong"
                      aria-label={uiText("重试添加 {0}", [file.name])}
                      onClick={() => onResolve(index, true)}
                    >
                      {uiText("重试添加")}
                    </Button>
                  )}
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    className="px-2 text-muted-foreground hover:text-foreground"
                    aria-label={uiText("忽略 {0}", [file.name])}
                    onClick={() => onResolve(index, false)}
                  >
                    {uiText("忽略")}
                  </Button>
                </div>
              </div>
            )
          })}
          {visible < rejected.length && (
            <div className="px-2.5 py-1 sm:px-3">
              <Button
                type="button"
                variant="link"
                size="sm"
                className="px-0 text-brand-strong"
                onClick={() => setVisible(visible + 20)}
              >
                {uiText("显示更多")}
              </Button>
            </div>
          )}
        </div>
      </div>
    </div>
  )
})

export const composerToolbarClass =
  "flex min-h-12 shrink-0 items-center gap-0.5 overflow-x-auto border-b bg-background px-2 py-2 max-[344px]:gap-0 max-[344px]:px-1 md:gap-1 md:px-5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"

// 骨架与格式面板共用分栏断点，避免异步加载时正文跳动。
export const formatToolbarClass =
  "grid min-h-12 shrink-0 gap-1 border-b bg-muted/45 px-3 py-2 min-[520px]:grid-cols-2 sm:px-6 lg:flex lg:gap-3"

export function FormatToolbarSkeleton() {
  return (
    <div
      aria-busy="true"
      className={cn(formatToolbarClass, "motion-reduce:[&_.skeleton-shimmer]:animate-none!")}
    >
      <div className="flex items-center gap-1">
        <Skeleton className="size-8" />
        <Skeleton className="h-8 w-28" />
        <Skeleton className="h-8 w-20" />
      </div>
      {[6, 4, 6].map((count, group) => (
        <div key={group} className="flex items-center gap-1 lg:border-l lg:pl-3">
          {Array.from({ length: count }, (_, index) => (
            <Skeleton key={index} className="size-8" />
          ))}
        </div>
      ))}
    </div>
  )
}

export function ComposerSkeleton() {
  return (
    <div
      aria-busy="true"
      className="min-h-[330px] min-w-0 flex-auto shrink-0 bg-card sm:min-h-[420px] motion-reduce:[&_.skeleton-shimmer]:animate-none!"
    >
      <div aria-hidden="true" className={composerToolbarClass}>
        <Skeleton className="size-8" />
        <Skeleton className="size-8" />
        <Skeleton className="mx-2 h-8 w-12 sm:w-20" />
        <Skeleton className="h-8 w-16 sm:w-32" />
        <Skeleton className="ml-auto h-8 w-16 sm:w-32" />
      </div>
      <div aria-hidden="true" className="space-y-4 px-4 py-4 sm:px-6 sm:py-5">
        <Skeleton className="h-3 w-1/4" />
        <Skeleton className="h-3 w-4/5" />
        <Skeleton className="h-3 w-3/5" />
      </div>
    </div>
  )
}

export function ComposeField({
  label,
  children,
  action,
}: {
  label: string
  children: React.ReactNode
  action?: React.ReactNode
}) {
  useUiLanguage()

  return (
    <div className="group flex min-w-0 shrink-0 items-start gap-2 border-b border-border/70 bg-card px-3 py-2 transition-colors focus-within:border-brand/45 sm:px-6">
      <Label className="flex h-9 w-14 shrink-0 items-center text-[13px] text-muted-foreground transition-colors group-focus-within:text-brand-strong sm:w-16 sm:text-sm">
        {uiText(label)}
      </Label>
      <div className="flex min-w-0 flex-1 flex-col gap-1 sm:flex-row sm:items-center sm:gap-2 max-sm:[&_[role=listbox]]:-left-16">
        {children}
        {action}
      </div>
    </div>
  )
}

export function RecipientReview({
  count,
  ...props
}: Omit<ReviewProps, "setOpen"> & { count: number }) {
  const { invalid, duplicates } = props
  const [open, setOpen] = React.useState(false)
  return (
    <div className="shrink-0 border-b border-border/70 bg-muted/35 px-3 py-1 text-xs sm:px-6">
      <Button
        type="button"
        variant="ghost"
        size="sm"
        className="h-auto min-h-8 max-w-full flex-wrap justify-start gap-x-2 gap-y-1 px-1 py-1 text-left text-xs whitespace-normal tabular-nums aria-expanded:text-brand-strong"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        <span className="inline-flex items-center gap-1.5">
          <ChevronDown
            aria-hidden="true"
            className={cn("size-3.5 motion-safe:transition-transform", open && "rotate-180")}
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
              <span className="rounded-md border border-destructive/20 bg-destructive/10 px-1.5 py-0.5 text-destructive dark:text-rose-300">
                {uiText("{0} 项格式不完整", [invalid])}
              </span>
            )}
          </span>
        )}
      </Button>
      {open && (
        <DeferredRecipientReview
          {...props}
          total={count + invalid + duplicates}
          setOpen={setOpen}
        />
      )}
    </div>
  )
}

// 每次展开都可重试失败的导入。只保留模块，异步加载完成后仍使用最新表单参数。
function useComposerModule<T extends object>(load: () => Promise<T>) {
  const [loaded, setLoaded] = React.useState<T | null>()
  const [attempt, setAttempt] = React.useState(0)
  React.useEffect(() => {
    let active = true
    void load().then(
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
  }, [load, attempt])
  function retry() {
    setLoaded(undefined)
    setAttempt((value) => value + 1)
  }
  return { loaded, retry }
}

const loadRecipientReview = () => import("@/lib/compose-recipient-review")

// 收起时只展示人数和风险提示，筛选、移动与逐项操作在首次展开时加载。
function DeferredRecipientReview({ total, ...props }: ReviewProps & { total: number }) {
  const { loaded: panel } = useComposerModule(loadRecipientReview)
  if (panel === null)
    return (
      <p
        role="alert"
        className="my-1 flex items-start gap-2 rounded-lg border border-destructive/20 bg-destructive/10 px-3 py-2 leading-5 text-destructive dark:text-rose-300"
      >
        <CircleAlert aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
        {uiText("收件人列表加载失败，请收起后重试。")}
      </p>
    )
  if (!panel)
    return (
      <div role="status" className="motion-reduce:[&_.skeleton-shimmer]:animate-none!">
        <span className="sr-only">{uiText("加载中...")}</span>
        {/* 与核对面板的筛选栏及列表高度对齐，长名单只占首屏。 */}
        {(total >= 6 || props.duplicates > 0) && (
          <div aria-hidden="true" className="flex flex-wrap items-center gap-2 py-1.5">
            <Skeleton className="h-8 flex-1 basis-full sm:basis-44" />
            {props.duplicates > 0 && <Skeleton className="h-8 w-16" />}
            <Skeleton className="h-6 w-14" />
          </div>
        )}
        <div
          aria-hidden="true"
          className="@container my-1 max-h-56 divide-y divide-border/80 overflow-hidden rounded-xl border bg-card px-3"
        >
          <div className="flex h-8 items-center">
            <Skeleton className="h-3 w-36" />
          </div>
          {Array.from({ length: Math.min(total, 5) }, (_, index) => (
            <div key={index} className="flex h-16 items-center gap-3 @md:h-11">
              <div className="flex flex-1 flex-col gap-2 @md:flex-row @md:items-center">
                <Skeleton className="h-5 w-12" />
                <Skeleton className="h-3 w-4/5 max-w-64" />
              </div>
              <Skeleton className="h-4 w-16" />
            </div>
          ))}
        </div>
      </div>
    )
  return <panel.default {...props} />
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
        className="w-[min(94vw,28rem)] bg-card p-4 sm:p-5"
        aria-describedby={undefined}
        onCloseAutoFocus={(event) => {
          if (trigger.current && !trigger.current.disabled) {
            event.preventDefault()
            trigger.current.focus({ preventScroll: true })
          }
        }}
      >
        <ComposerDialogHeading icon={<CalendarClock />}>{uiText("定时发送")}</ComposerDialogHeading>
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

const loadScheduleForm = () => import("@/lib/compose-schedule-form")
type ScheduleModule = Awaited<ReturnType<typeof loadScheduleForm>>

// 先打开弹窗锁住焦点，再加载表单。加载失败时保留未保存的草稿，关闭重开可重试。
function DeferredScheduleForm(props: React.ComponentProps<ScheduleModule["default"]>) {
  const { loaded } = useComposerModule(loadScheduleForm)
  if (loaded === null)
    return (
      <p
        role="alert"
        className="flex items-start gap-2 rounded-lg border border-destructive/25 bg-destructive/5 px-3 py-2.5 text-sm leading-5 text-destructive dark:text-rose-300"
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
            <div className="grid grid-cols-2 gap-2">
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
          <div className="flex justify-end gap-2 border-t pt-3">
            <Skeleton className="h-9 flex-1 sm:w-16 sm:flex-none" />
            <Skeleton className="h-9 flex-1 sm:w-24 sm:flex-none" />
          </div>
        </div>
      </div>
    )
  return <loaded.default {...props} />
}

const loadTemplates = () => import("@/lib/compose-template-dialog")
type TemplateModule = Awaited<ReturnType<typeof loadTemplates>>

export function TemplateDialog(props: React.ComponentProps<TemplateModule["default"]>) {
  const { loaded, retry } = useComposerModule(loadTemplates)
  if (loaded) return <loaded.default {...props} />
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) props.onClose()
      }}
    >
      <DialogContent
        className="w-[min(94vw,34rem)] rounded-2xl bg-card p-4 sm:p-5 motion-reduce:animate-none!"
        aria-describedby={undefined}
        // 加载完成时焦点由模板菜单接管，不能再跳回编辑器。
        onCloseAutoFocus={(event) => event.preventDefault()}
      >
        <ComposerDialogHeading icon={<FileText />}>{uiText("正文模板")}</ComposerDialogHeading>
        {loaded === null ? (
          <div className="grid gap-3">
            <p role="alert" className="text-sm text-destructive dark:text-rose-300">
              {uiText("正文模板加载失败，请重试。")}
            </p>
            <Button type="button" variant="outline" className="justify-self-end" onClick={retry}>
              {uiText("重试")}
            </Button>
          </div>
        ) : (
          <div
            role="status"
            className="grid gap-2.5 sm:grid-cols-2 motion-reduce:[&_.skeleton-shimmer]:animate-none!"
          >
            <span className="sr-only">{uiText("加载中...")}</span>
            {[0, 1, 2, 3].map((key) => (
              <Skeleton key={key} className="h-16 rounded-xl sm:h-22" />
            ))}
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

export const activeToolClass =
  "border-brand/35 bg-brand-soft text-brand-strong shadow-[var(--control-shadow)] hover:bg-brand-soft hover:text-brand-strong"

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
      variant="ghost"
      size="sm"
      className={cn(
        "h-8 shrink-0 gap-1.5 rounded-lg px-1.5 font-medium transition-colors sm:px-2",
        active ? activeToolClass : "text-muted-foreground hover:bg-accent hover:text-foreground"
      )}
      title={uiText(label)}
      aria-label={uiText(label)}
      aria-pressed={active || undefined}
      onMouseDown={(event) => event.preventDefault()}
      onClick={onClick}
      disabled={disabled}
    >
      {icon}
      {/* 手机端只留图标，390px 下工具栏保持单行；桌面端保留文字 */}
      <span className="hidden sm:inline">{uiText(label)}</span>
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

  React.useEffect(() => {
    if (!state) return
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
      <DialogContent className="w-[min(94vw,28rem)] bg-card p-4 sm:p-5">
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
          <DialogFooter className="flex-row justify-end border-t pt-3 [&>button]:flex-1 sm:[&>button]:flex-none">
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
            <Button
              type="submit"
              className="bg-brand-strong text-brand-foreground hover:bg-brand-strong/90 active:bg-brand-strong"
            >
              {state?.editing ? uiText("更新") : uiText("插入")}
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
      variant="ghost"
      size="icon"
      className={cn(
        "h-8 w-8 shrink-0 rounded-lg border transition-colors",
        active
          ? activeToolClass
          : "text-muted-foreground hover:border-border hover:bg-card hover:text-foreground hover:shadow-[var(--control-shadow)]"
      )}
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
