import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react"
import { useMinSpin } from "@/lib/use-min-spin"
import { ArrowLeft, Inbox, Paperclip, PenLine, RefreshCw, Send, Star } from "lucide-react"
import { api, type MailMessage, type Mailbox } from "@/lib/api"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { attachmentHref, inlineImageSources } from "@/lib/mail-format"
import { ApiError, errorMessage as safeErrorMessage } from "@/lib/ui-errors"
import { uiText, useLanguage } from "@/lib/language"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

const GENERIC_ERROR_MESSAGE = safeErrorMessage(undefined)

declare global {
  interface Window {
    Telegram?: {
      WebApp?: {
        initData: string
        ready: () => void
        expand: () => void
        setHeaderColor?: (color: string) => void
        setBackgroundColor?: (color: string) => void
        onEvent?: (eventType: string, callback: () => void) => void
        offEvent?: (eventType: string, callback: () => void) => void
        isVersionAtLeast?: (version: string) => boolean
        HapticFeedback?: { impactOccurred: (style: string) => void }
      }
    }
  }
}

type ListFolder = "Inbox" | "Sent"
type View = { kind: "list" } | { kind: "read"; id: string } | { kind: "compose" }
type Draft = {
  mailboxId: string
  to: string
  subject: string
  text: string
  inReplyTo?: string
  references?: string
}

function formatStamp(value?: string) {
  if (!value) return ""
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  const pad = (n: number) => String(n).padStart(2, "0")
  return `${pad(date.getMonth() + 1)}/${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function senderLabel(message: MailMessage) {
  return message.fromName?.trim() || message.from
}

function senderInitial(label: string) {
  return label.trim().charAt(0).toUpperCase() || "?"
}

function splitRecipients(value: string) {
  return value
    .split(/[,;]/)
    .map((item) => item.trim())
    .filter(Boolean)
}

const MINI_MAILBOX_STORAGE_KEY = "blue-mail.mini.mailbox"

function readStoredMailboxId() {
  try {
    return window.localStorage.getItem(MINI_MAILBOX_STORAGE_KEY) || ""
  } catch {
    // Safari 无痕模式或站点存储被禁用时访问 localStorage 会抛 SecurityError。
    return ""
  }
}

function writeStoredMailboxId(id: string) {
  try {
    window.localStorage.setItem(MINI_MAILBOX_STORAGE_KEY, id)
  } catch {
    // 存储不可用时只保留内存中的选择，不能让 Mini App 挂掉。
  }
}

// Telegram 客户端有时拿不到 WebApp.initData（例如 SDK 没加载成功），
// 但启动参数里的 tgWebAppData 仍在 URL hash 中，按同一份 initData 验签即可。
function readTelegramInitData() {
  const fromSdk = window.Telegram?.WebApp?.initData?.trim() || ""
  if (fromSdk) return fromSdk
  for (const source of [window.location.hash, window.location.search]) {
    const value = new URLSearchParams(source.replace(/^[#?]/, "")).get("tgWebAppData")
    if (value?.trim()) return value.trim()
  }
  return ""
}

// 复用主站的错误脱敏：服务端错误码/拼接的底层细节不原样展示；只有通用提示时用场景化兜底文案。
// 只存未翻译的源文案，渲染时再调用 uiText，这样切换语言后已显示的错误也会更新。
function errorMessage(error: unknown, fallback: string) {
  const message = safeErrorMessage(error, error instanceof ApiError ? error.status : undefined)
  return message === GENERIC_ERROR_MESSAGE ? fallback : message
}

export function MiniAppPage() {
  // 订阅界面语言，切换后整页重渲染以刷新 uiText 文案。
  useLanguage()
  const [view, setView] = useState<View>({ kind: "list" })
  const [mailboxes, setMailboxes] = useState<Mailbox[]>([])
  const [mailboxId, setMailboxId] = useState("")
  const [messages, setMessages] = useState<MailMessage[]>([])
  const [folder, setFolder] = useState<ListFolder>("Inbox")
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const refreshSpin = useMinSpin(refreshing)
  const [error, setError] = useState("")
  const [booting, setBooting] = useState(true)
  const [bootAttempt, setBootAttempt] = useState(0)
  const [open, setOpen] = useState<MailMessage | null>(null)
  const cidImages = useMemo(() => (open ? inlineImageSources(open) : {}), [open])
  const [draft, setDraft] = useState<Draft>({
    mailboxId: "",
    to: "",
    subject: "",
    text: "",
  })
  const [sending, setSending] = useState(false)
  const mainRef = useRef<HTMLElement | null>(null)
  const listScrollRef = useRef(0)
  const prevViewKindRef = useRef<View["kind"]>("list")

  useEffect(() => {
    const webApp = window.Telegram?.WebApp
    webApp?.ready()
    webApp?.expand()
    // 顶栏与背景跟随全局 --background（H S% L%），主题切换时同步刷新。
    const syncChromeColor = () => {
      if (!webApp?.isVersionAtLeast?.("6.1")) return
      const raw = getComputedStyle(document.documentElement).getPropertyValue("--background").trim()
      if (!raw) return
      const color = `hsl(${raw})`
      webApp.setHeaderColor?.(color)
      webApp.setBackgroundColor?.(color)
    }
    syncChromeColor()
    webApp?.onEvent?.("themeChanged", syncChromeColor)
    let cancelled = false
    const boot = async () => {
      try {
        // 管理员关掉 Mini App 时不必再尝试换会话；读不到公开设置就按旧行为继续，
        // 避免一次网络抖动把入口直接判死。
        const publicSettings = await api.publicSettings().catch(() => null)
        if (publicSettings?.telegramMiniAppEnabled === false) {
          // 只存源文案，渲染时（uiText(error)）再翻译。
          throw new Error("Telegram Mini App 已被管理员关闭。")
        }
        const initData = readTelegramInitData()
        let sessionError = ""
        if (initData) {
          try {
            await api.miniAppSession(initData)
          } catch (err) {
            sessionError = errorMessage(err, "Telegram 登录失败，请从机器人菜单重新打开。")
          }
        }
        let list
        try {
          list = await api.myMailboxes()
        } catch (err) {
          // 没有 initData 时 401 只说明没从 Telegram 打开，不是「会话失效」。
          if (!initData && err instanceof ApiError && err.status === 401) {
            throw new Error("没有拿到 Telegram 登录信息，请从机器人菜单重新打开。", {
              cause: err,
            })
          }
          throw new Error(
            sessionError ||
              errorMessage(
                err,
                initData
                  ? "无法读取邮箱列表"
                  : "没有拿到 Telegram 登录信息，请从机器人菜单重新打开。"
              ),
            { cause: err }
          )
        }
        if (cancelled) return
        setMailboxes(list.items)
        const stored = readStoredMailboxId()
        const preferred = list.items.find((item) => item.id === stored) || list.items[0]
        const writable =
          list.items.find((item) => item.id === preferred?.id && item.access !== "read") ||
          list.items.find((item) => item.access !== "read") ||
          preferred
        setMailboxId(preferred?.id || "")
        setDraft((current) => ({ ...current, mailboxId: writable?.id || "" }))
        setError("")
      } catch (err) {
        if (!cancelled) setError(errorMessage(err, "无法打开 Mini App"))
      } finally {
        if (!cancelled) setBooting(false)
      }
    }
    void boot()
    return () => {
      cancelled = true
      webApp?.offEvent?.("themeChanged", syncChromeColor)
    }
  }, [bootAttempt])

  // 请求代次：只有最新一次请求的结果允许写回状态，避免慢请求覆盖新邮箱/文件夹的列表。
  const requestSeq = useRef(0)
  const loadMessages = useCallback(async (id: string, target: ListFolder, quiet = false) => {
    if (!id) return
    const seq = ++requestSeq.current
    if (quiet) setRefreshing(true)
    else setLoading(true)
    try {
      const result = await api.messages(target, "", "", id, 50, "all")
      if (seq !== requestSeq.current) return
      setMessages(result.items)
      setError("")
    } catch (err) {
      if (seq !== requestSeq.current) return
      setError(errorMessage(err, "加载失败"))
    } finally {
      // 被新请求取代时由新请求负责收尾，不提前清掉它的 loading。
      if (seq === requestSeq.current) {
        setRefreshing(false)
        setLoading(false)
      }
    }
  }, [])

  // 切视图时别让上一个页面的滚动位置残留：列表滚到底再点「写信」，
  // 新内容会把 scrollTop 硬夹回来，看起来就是底部边框在抖。从列表离开时
  // 记住列表位置，返回时还原；其它视图切换一律回到顶部。
  useLayoutEffect(() => {
    const el = mainRef.current
    const previous = prevViewKindRef.current
    prevViewKindRef.current = view.kind
    if (!el) return
    if (previous === "list" && view.kind !== "list") {
      listScrollRef.current = el.scrollTop
      el.scrollTop = 0
    } else if (previous !== "list" && view.kind === "list") {
      el.scrollTop = listScrollRef.current
    } else if (previous !== view.kind) {
      el.scrollTop = 0
    }
  }, [view.kind])

  useEffect(() => {
    if (!mailboxId) return
    writeStoredMailboxId(mailboxId)
    void loadMessages(mailboxId, folder)
    return () => {
      // 切换邮箱/文件夹或卸载时作废在途请求，过期结果不再 setState。
      requestSeq.current += 1
    }
  }, [mailboxId, folder, loadMessages])

  const sendableMailboxes = useMemo(
    () => mailboxes.filter((item) => item.access !== "read"),
    [mailboxes]
  )
  const activeMailbox = mailboxes.find((item) => item.id === mailboxId)
  const draftMailbox = sendableMailboxes.find((item) => item.id === draft.mailboxId)

  // #20：打开邮件单独计代次，慢响应不能覆盖之后点开的那封。
  const openSeq = useRef(0)
  const openMessage = async (id: string) => {
    const seq = ++openSeq.current
    setOpen(null)
    setView({ kind: "read", id })
    try {
      const message = await api.message(id)
      if (seq !== openSeq.current) return
      setOpen(message)
      setMessages((current) =>
        current.map((item) => (item.id === id ? { ...item, isRead: true } : item))
      )
    } catch (err) {
      if (seq !== openSeq.current) return
      setError(errorMessage(err, "打开邮件失败"))
      setView({ kind: "list" })
    }
  }

  const toggleStar = async (message: MailMessage) => {
    const next = !message.isStarred
    setOpen((current) =>
      current && current.id === message.id ? { ...current, isStarred: next } : current
    )
    setMessages((current) =>
      current.map((item) => (item.id === message.id ? { ...item, isStarred: next } : item))
    )
    try {
      await api.star(message.id, next)
      window.Telegram?.WebApp?.HapticFeedback?.impactOccurred("light")
    } catch (err) {
      setOpen((current) =>
        current && current.id === message.id ? { ...current, isStarred: !next } : current
      )
      setMessages((current) =>
        current.map((item) => (item.id === message.id ? { ...item, isStarred: !next } : item))
      )
      setError(errorMessage(err, "星标操作失败"))
    }
  }

  const startCompose = (message?: MailMessage) => {
    setDraft({
      mailboxId:
        sendableMailboxes.find((item) => item.id === mailboxId)?.id ||
        sendableMailboxes[0]?.id ||
        "",
      // #65：在「已发送」里回复，应回给原收件人而不是自己。
      to: message
        ? message.folder === "Sent" || folder === "Sent"
          ? message.to.join(", ")
          : message.replyTo?.trim() || message.from
        : "",
      subject: message
        ? message.subject.toLowerCase().startsWith("re:")
          ? message.subject
          : `Re: ${message.subject}`
        : "",
      text: "",
      inReplyTo: message?.messageId,
      references:
        message && message.messageId
          ? [message.references, message.messageId].filter(Boolean).join(" ")
          : undefined,
    })
    setView({ kind: "compose" })
  }

  const sendDraft = async () => {
    const recipients = splitRecipients(draft.to)
    const sender = sendableMailboxes.find((item) => item.id === draft.mailboxId)
    if (!sender || recipients.length === 0 || sending) return
    setSending(true)
    try {
      await api.send({
        mailboxId: sender.id,
        from: sender.address,
        to: recipients,
        cc: [],
        bcc: [],
        subject: draft.subject,
        text: draft.text,
        html: "",
        inReplyTo: draft.inReplyTo,
        references: draft.references,
        attachments: [],
      })
      window.Telegram?.WebApp?.HapticFeedback?.impactOccurred("medium")
      setMailboxId(sender.id)
      setView({ kind: "list" })
      await loadMessages(sender.id, folder, true)
    } catch (err) {
      setError(errorMessage(err, "发送失败"))
    } finally {
      setSending(false)
    }
  }

  if (booting) {
    return (
      <div className="flex min-h-dvh items-center justify-center bg-background px-4 text-foreground">
        <div className="flex flex-col items-center gap-3 text-sm text-muted-foreground">
          <span className="flex size-11 items-center justify-center rounded-lg bg-brand-soft text-brand">
            <RefreshCw className="size-4 animate-spin" />
          </span>
          {uiText("正在打开邮箱…")}
        </div>
      </div>
    )
  }

  if (mailboxes.length === 0) {
    return (
      <div className="flex min-h-dvh items-center justify-center bg-background px-4">
        <div className="w-full max-w-sm rounded-lg border border-border/60 bg-card p-6 text-center shadow-sm">
          <span className="mx-auto flex size-11 items-center justify-center rounded-lg bg-brand-soft text-brand">
            <Inbox className="size-5" />
          </span>
          <p className="mt-3 text-base font-semibold">{uiText("打不开邮箱")}</p>
          <p className="mt-1.5 text-xs leading-relaxed text-muted-foreground">
            {error ? uiText(error) : uiText("没有找到可用的邮箱。")}
          </p>
          <Button
            type="button"
            className="mt-5 h-10 w-full"
            onClick={() => {
              setError("")
              setBooting(true)
              setBootAttempt((value) => value + 1)
            }}
          >
            {uiText("重试")}
          </Button>
        </div>
      </div>
    )
  }

  return (
    <div
      className="flex flex-col overflow-hidden bg-background text-foreground"
      // Telegram 的键盘/顶栏动画会让 100dvh 上下变化，底栏跟着抖；
      // 优先用客户端注入的稳定视口高度，老客户端退回 100dvh。
      style={{ height: "var(--tg-viewport-stable-height, 100dvh)" }}
    >
      <header className="z-10 shrink-0 border-b border-border/60 bg-background/90 backdrop-blur">
        <div className="flex items-center gap-2.5 px-3 py-2.5">
          {view.kind !== "list" ? (
            <Button
              type="button"
              variant="outline"
              size="icon"
              className="size-9 shrink-0"
              onClick={() => {
                setView({ kind: "list" })
                setOpen(null)
                setError("")
              }}
              aria-label={uiText("返回")}
            >
              <ArrowLeft className="size-4" />
            </Button>
          ) : (
            <span className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-brand-soft text-brand">
              <Inbox className="size-4" />
            </span>
          )}
          <div className="min-w-0 flex-1">
            <h1 className="truncate text-base font-semibold leading-tight">
              {view.kind === "compose"
                ? uiText("写邮件")
                : view.kind === "read"
                  ? uiText("邮件详情")
                  : folder === "Sent"
                    ? uiText("已发送")
                    : uiText("收件箱")}
            </h1>
            {view.kind === "list" && activeMailbox ? (
              <p className="truncate text-xs text-muted-foreground">{activeMailbox.address}</p>
            ) : null}
          </div>
          {view.kind === "list" ? (
            <div className="flex shrink-0 items-center gap-1.5">
              {mailboxes.length > 1 ? (
                <Select value={mailboxId} onValueChange={setMailboxId}>
                  <SelectTrigger
                    className="h-8 max-w-[8.5rem] text-xs font-medium"
                    aria-label={uiText("选择邮箱")}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {mailboxes.map((item) => (
                      <SelectItem key={item.id} value={item.id}>
                        {item.address}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              ) : null}
              <Button
                type="button"
                variant="outline"
                size="icon"
                className="size-8"
                onClick={() => void loadMessages(mailboxId, folder, true)}
                aria-label={uiText("刷新")}
              >
                <RefreshCw className={refreshSpin ? "size-3.5 animate-spin" : "size-3.5"} />
              </Button>
            </div>
          ) : null}
        </div>
        {view.kind === "list" ? (
          <div className="px-3 pb-2.5">
            <div className="flex rounded-lg border border-border/60 bg-muted/60 p-0.5">
              {(["Inbox", "Sent"] as ListFolder[]).map((item) => (
                <Button
                  key={item}
                  type="button"
                  variant="ghost"
                  size="sm"
                  aria-pressed={folder === item}
                  className={
                    folder === item
                      ? "h-auto flex-1 rounded-md bg-card px-3 py-1.5 text-xs font-medium text-foreground shadow-sm hover:bg-card"
                      : "h-auto flex-1 rounded-md px-3 py-1.5 text-xs text-muted-foreground hover:bg-card/60"
                  }
                  onClick={() => setFolder(item)}
                >
                  {uiText(item === "Inbox" ? "收件箱" : "已发送")}
                </Button>
              ))}
            </div>
          </div>
        ) : null}
      </header>

      {error ? (
        <p
          role="alert"
          className="mx-3 mt-2 shrink-0 rounded-lg border border-destructive/25 bg-destructive/5 px-3 py-2 text-xs leading-relaxed text-destructive"
        >
          {uiText(error)}
        </p>
      ) : null}

      <main
        ref={mainRef}
        className="min-h-0 flex-1 overflow-y-scroll overscroll-contain px-3 py-3 [-ms-overflow-style:none] [scrollbar-gutter:stable] [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      >
        {view.kind === "list" ? (
          loading ? (
            <div className="overflow-hidden rounded-lg border border-border/60 bg-card shadow-sm">
              {[0, 1, 2, 3, 4].map((index) => (
                <div
                  key={index}
                  className={`flex gap-2.5 px-3 py-3 ${index > 0 ? "border-t border-border/50" : ""}`}
                >
                  <div className="size-8 shrink-0 animate-pulse rounded-lg bg-muted" />
                  <div className="min-w-0 flex-1 space-y-2">
                    <div className="flex items-center justify-between gap-3">
                      <div className="h-3 w-24 animate-pulse rounded bg-muted" />
                      <div className="h-2.5 w-10 animate-pulse rounded bg-muted" />
                    </div>
                    <div className="h-3 w-3/4 animate-pulse rounded bg-muted" />
                    <div className="h-2.5 w-1/2 animate-pulse rounded bg-muted" />
                  </div>
                </div>
              ))}
            </div>
          ) : messages.length === 0 ? (
            <div className="flex flex-col items-center rounded-lg border border-dashed border-border/70 bg-card/60 px-4 py-16 text-center">
              <span className="flex size-11 items-center justify-center rounded-lg bg-muted text-muted-foreground">
                <Inbox className="size-4" />
              </span>
              <p className="mt-3 text-sm font-medium">
                {uiText(folder === "Sent" ? "已发送是空的" : "收件箱是空的")}
              </p>
            </div>
          ) : (
            <div className="overflow-hidden rounded-lg border border-border/60 bg-card shadow-sm">
              {messages.map((message, index) => (
                <Button
                  key={message.id}
                  type="button"
                  variant="ghost"
                  className={`h-auto w-full flex-col items-stretch justify-start gap-0 whitespace-normal rounded-none px-3 py-3 text-left font-normal active:scale-100 ${
                    index > 0 ? "border-t border-border/50" : ""
                  } ${!message.isRead ? "bg-brand-soft/25 hover:bg-brand-soft/35" : ""}`}
                  onClick={() => void openMessage(message.id)}
                >
                  <div className="flex items-start gap-2.5">
                    <span
                      aria-hidden
                      className={`mt-0.5 flex size-8 shrink-0 items-center justify-center rounded-lg text-xs font-semibold ${
                        message.isRead
                          ? "bg-brand-soft text-brand"
                          : "bg-brand text-brand-foreground"
                      }`}
                    >
                      {senderInitial(senderLabel(message))}
                    </span>
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="flex items-baseline gap-2">
                        <span className="flex min-w-0 flex-1 items-center gap-1.5 text-sm">
                          {!message.isRead ? (
                            <span className="size-1.5 shrink-0 rounded-full bg-brand" />
                          ) : null}
                          <span
                            className={
                              message.isRead ? "truncate font-medium" : "truncate font-semibold"
                            }
                          >
                            {senderLabel(message)}
                          </span>
                          {message.isStarred ? (
                            <Star className="size-3 shrink-0 fill-[hsl(var(--star))] text-[hsl(var(--star))]" />
                          ) : null}
                        </span>
                        <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                          {formatStamp(message.receivedAt || message.sentAt)}
                        </span>
                      </div>
                      <div className="flex min-w-0 items-center gap-1.5">
                        <p
                          className={
                            message.isRead
                              ? "truncate text-sm text-foreground/90"
                              : "truncate text-sm font-medium"
                          }
                        >
                          {message.subject || uiText("(无主题)")}
                        </p>
                        {message.hasAttachments ? (
                          <Paperclip className="size-3 shrink-0 text-muted-foreground" />
                        ) : null}
                      </div>
                      <p className="line-clamp-1 text-xs leading-relaxed text-muted-foreground">
                        {message.snippet || uiText("（无摘要）")}
                      </p>
                    </div>
                  </div>
                </Button>
              ))}
            </div>
          )
        ) : null}

        {view.kind === "read" ? (
          !open ? (
            <div className="flex flex-col items-center gap-3 py-16 text-sm text-muted-foreground">
              <span className="flex size-11 items-center justify-center rounded-lg bg-brand-soft text-brand">
                <RefreshCw className="size-4 animate-spin" />
              </span>
              {uiText("加载中…")}
            </div>
          ) : (
            <article className="overflow-hidden rounded-lg border border-border/60 bg-card shadow-sm">
              <div className="border-b border-border/60 px-3.5 py-3">
                <div className="flex items-start gap-2">
                  <h2 className="min-w-0 flex-1 break-words text-base font-semibold leading-snug">
                    {open.subject || uiText("(无主题)")}
                  </h2>
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    className="size-8 shrink-0"
                    onClick={() => void toggleStar(open)}
                    aria-label={uiText("星标")}
                    aria-pressed={open.isStarred}
                  >
                    <Star
                      className={
                        open.isStarred
                          ? "size-4 fill-[hsl(var(--star))] text-[hsl(var(--star))]"
                          : "size-4 text-muted-foreground"
                      }
                    />
                  </Button>
                </div>
                <div className="mt-3 flex items-center gap-2">
                  <span className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-brand-soft text-xs font-semibold text-brand">
                    {senderInitial(senderLabel(open))}
                  </span>
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-xs font-medium">{senderLabel(open)}</p>
                    <p className="truncate text-xs text-muted-foreground">{open.from}</p>
                  </div>
                  <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                    {formatStamp(open.receivedAt || open.sentAt)}
                  </span>
                </div>
              </div>
              <div className="bg-card px-2 py-2">
                <MailHtmlFrame
                  bodyHtml={open.bodyHtml}
                  bodyText={open.bodyText}
                  cidImages={cidImages}
                  minHeight={160}
                />
              </div>
              {open.attachments?.length ? (
                <div className="space-y-1 border-t border-border/60 px-3 py-2.5">
                  {open.attachments.map((item) => (
                    // 复用主站附件下载接口（服务端授权），Mini App 内只提供下载。
                    <Button
                      asChild
                      key={item.id}
                      variant="ghost"
                      size="sm"
                      className="h-auto w-full justify-start gap-1.5 px-2 py-1.5 text-xs font-normal text-muted-foreground"
                    >
                      <a href={attachmentHref(open, item.id)} download={item.filename}>
                        <Paperclip className="size-3 shrink-0" />
                        <span className="truncate">{item.filename}</span>
                      </a>
                    </Button>
                  ))}
                </div>
              ) : null}
              {sendableMailboxes.length > 0 ? (
                <div className="border-t border-border/60 p-2.5">
                  <Button
                    type="button"
                    className="h-11 w-full text-sm"
                    onClick={() => startCompose(open)}
                  >
                    <PenLine className="size-4" /> {uiText("回复")}
                  </Button>
                </div>
              ) : null}
            </article>
          )
        ) : null}

        {view.kind === "compose" ? (
          <div className="space-y-3.5 rounded-lg border border-border/60 bg-card p-3.5 shadow-sm">
            <label className="block text-xs font-medium text-muted-foreground">
              {uiText("发件人")}
              <span className="mt-1.5 flex items-center">
                <Select
                  value={draft.mailboxId}
                  onValueChange={(value) =>
                    setDraft((current) => ({ ...current, mailboxId: value }))
                  }
                >
                  <SelectTrigger
                    className="h-11 w-full text-sm text-foreground"
                    aria-label={uiText("选择发件人")}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {sendableMailboxes.map((item) => (
                      <SelectItem key={item.id} value={item.id}>
                        {item.address}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </span>
              {draftMailbox ? (
                <span className="mt-1 block text-xs font-normal text-muted-foreground">
                  {uiText("从 {0} 发出", [draftMailbox.address])}
                </span>
              ) : null}
            </label>
            <label className="block text-xs font-medium text-muted-foreground">
              {uiText("收件人")}
              <Input
                className="mt-1.5 h-11 px-2.5 text-base text-foreground"
                value={draft.to}
                onChange={(event) =>
                  setDraft((current) => ({ ...current, to: event.target.value }))
                }
                inputMode="email"
                autoComplete="email"
                placeholder="name@example.com"
              />
            </label>
            <label className="block text-xs font-medium text-muted-foreground">
              {uiText("主题")}
              <Input
                className="mt-1.5 h-11 px-2.5 text-base text-foreground"
                value={draft.subject}
                onChange={(event) =>
                  setDraft((current) => ({
                    ...current,
                    subject: event.target.value.replace(/[\r\n]+/g, " "),
                  }))
                }
              />
            </label>
            <label className="block text-xs font-medium text-muted-foreground">
              {uiText("正文")}
              <Textarea
                className="mt-1.5 min-h-44 resize-y px-2.5 py-2 text-base leading-6 text-foreground"
                value={draft.text}
                onChange={(event) =>
                  setDraft((current) => ({ ...current, text: event.target.value }))
                }
              />
            </label>
          </div>
        ) : null}
      </main>

      {view.kind === "list" && sendableMailboxes.length > 0 ? (
        <div className="shrink-0 border-t border-border/60 bg-background/95 px-3 pt-2.5 pb-[calc(0.75rem+max(env(safe-area-inset-bottom),var(--tg-safe-area-inset-bottom,0px)))] backdrop-blur">
          <Button
            type="button"
            className="h-11 w-full gap-1.5 text-sm font-medium shadow-sm"
            onClick={() => startCompose()}
          >
            <PenLine className="size-4" /> {uiText("写信")}
          </Button>
        </div>
      ) : null}

      {view.kind === "compose" ? (
        <div className="shrink-0 border-t border-border/60 bg-background/95 px-3 pt-2.5 pb-[calc(0.75rem+max(env(safe-area-inset-bottom),var(--tg-safe-area-inset-bottom,0px)))] backdrop-blur">
          <Button
            type="button"
            className="h-11 w-full gap-1.5 text-sm font-medium shadow-sm"
            disabled={sending || !draft.to.trim() || !draftMailbox}
            onClick={() => void sendDraft()}
          >
            <Send className="size-4" /> {uiText(sending ? "发送中…" : "发送")}
          </Button>
        </div>
      ) : null}
    </div>
  )
}
