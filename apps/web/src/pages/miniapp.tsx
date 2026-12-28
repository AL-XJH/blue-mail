import {
  lazy,
  memo,
  Suspense,
  useCallback,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react"
import { useQueryClient } from "@tanstack/react-query"
import { authSessionGeneration, startAuthSession, useAuthSession } from "@/lib/auth-session"
import { createMiniAppSession, readTelegramInitData } from "@/lib/miniapp-session"
import { useMinSpin } from "@/lib/use-min-spin"
import {
  ArrowLeft,
  Inbox,
  Paperclip,
  PenLine,
  RefreshCw,
  Search,
  Send,
  Star,
  X,
} from "lucide-react"
import { api, type MailMessage, type Mailbox } from "@/lib/api"
import { splitEmails } from "@/lib/compose-address"
import { ApiError, errorMessage as safeErrorMessage } from "@/lib/ui-errors"
import { uiText, useLanguage } from "@/lib/language"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { NativeSelect } from "@/components/ui/native-select"

const loadMessageBody = () => import("@/components/miniapp-message-body")
const MiniAppMessageBody = lazy(loadMessageBody)

type DiscardProps = { open: boolean; onCancel: () => void; onDiscard: () => void }

// 进入写信页后再下载弹窗依赖。分块失效或网络中断时，仍可在本页继续编辑或明确放弃。
const DiscardDialog = lazy(async () => {
  try {
    const { ConfirmDialog } = await import("@/components/confirm-dialog")
    return {
      default: ({ open, onCancel, onDiscard }: DiscardProps) => (
        <ConfirmDialog
          open={open}
          onOpenChange={(next) => {
            if (!next) onCancel()
          }}
          title="放弃这封邮件？"
          description="返回列表后，当前填写的内容将丢失。"
          cancelText="继续编辑"
          confirmText="放弃编辑"
          destructive
          onConfirm={onDiscard}
        />
      ),
    }
  } catch {
    return { default: InlineDiscard }
  }
})

function InlineDiscard({ open, onCancel, onDiscard }: DiscardProps) {
  if (!open) return null
  return (
    <div className="shrink-0 space-y-2 border-t p-3">
      <p role="alert" className="text-sm">
        {uiText("返回列表后，当前填写的内容将丢失。")}
      </p>
      <div className="flex gap-2">
        <Button type="button" variant="outline" onClick={onCancel}>
          {uiText("继续编辑")}
        </Button>
        <Button type="button" variant="destructive" onClick={onDiscard}>
          {uiText("放弃编辑")}
        </Button>
      </div>
    </div>
  )
}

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
        BackButton?: {
          show: () => void
          hide: () => void
          onClick: (handler: () => void) => void
          offClick: (handler: () => void) => void
        }
        isClosingConfirmationEnabled?: boolean
        enableClosingConfirmation?: () => void
        disableClosingConfirmation?: () => void
        HapticFeedback?: { impactOccurred: (style: string) => void }
      }
    }
  }
}

type ListFolder = "Inbox" | "Sent"
type ListAction = "initial" | "refresh" | { cursor: string }

// WebView 桥接可能在切后台或关闭时断开。原生 UI 失败不能中断页面或丢掉草稿。
function updateNativeUI(update: () => void) {
  try {
    update()
  } catch {
    // 仍可使用页内返回按钮和放弃确认框。
  }
}

// 客户端按钮和页面按钮共用返回逻辑。输入时只更新回调，不反复显隐原生按钮。
function useTelegramNavigation(showBack: boolean, protectDraft: boolean, onBack: () => void) {
  const back = useEffectEvent(onBack)
  useLayoutEffect(() => {
    if (!showBack) return
    const app = window.Telegram?.WebApp
    const button = app?.BackButton
    if (!button || !app?.isVersionAtLeast?.("6.1")) return
    const handleClick = () => back()
    updateNativeUI(() => button.onClick(handleClick))
    updateNativeUI(() => button.show())
    return () => {
      updateNativeUI(() => button.offClick(handleClick))
      updateNativeUI(() => button.hide())
    }
  }, [showBack])

  useLayoutEffect(() => {
    if (!protectDraft) return
    const app = window.Telegram?.WebApp
    if (!app?.isVersionAtLeast?.("6.2") || app.isClosingConfirmationEnabled) return
    updateNativeUI(() => app.enableClosingConfirmation?.())
    return () => updateNativeUI(() => app.disableClosingConfirmation?.())
  }, [protectDraft])
}

// 可选的客户端反馈失败不能改变已完成的发信或星标操作结果。
function impact(style: "medium" | "light") {
  try {
    window.Telegram?.WebApp?.HapticFeedback?.impactOccurred(style)
  } catch {
    // 部分旧版客户端暴露了接口但不支持调用。
  }
}

type View = { kind: "list" } | { kind: "read"; id: string } | { kind: "compose"; initial: Draft }
type Draft = {
  clientToken: string
  mailboxId: string
  to: string
  subject: string
  text: string
  inReplyTo?: string
  references?: string
}

const emptyDraft: Draft = { clientToken: "", mailboxId: "", to: "", subject: "", text: "" }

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

// 追加分页会保留已有邮件对象。只渲染新行，加载状态和刷新动画无需重新渲染整张列表。
const MiniAppMessageRow = memo(function MiniAppMessageRow({
  message,
  divider,
  onOpen,
}: {
  message: MailMessage
  divider: boolean
  onOpen: (id: string) => void
}) {
  const sender = senderLabel(message)
  return (
    <Button
      type="button"
      variant="ghost"
      className={`h-auto w-full flex-col items-stretch justify-start gap-0 whitespace-normal rounded-none px-3 py-3 text-left font-normal active:scale-100 ${
        divider ? "border-t border-border/50" : ""
      } ${!message.isRead ? "bg-brand-soft/25 hover:bg-brand-soft/35" : ""}`}
      onClick={() => onOpen(message.id)}
    >
      <div className="flex items-start gap-2.5">
        <span
          aria-hidden
          className={`mt-0.5 flex size-8 shrink-0 items-center justify-center rounded-lg text-xs font-semibold ${
            message.isRead ? "bg-brand-soft text-brand" : "bg-brand text-brand-foreground"
          }`}
        >
          {senderInitial(sender)}
        </span>
        <div className="min-w-0 flex-1 space-y-0.5">
          <div className="flex items-baseline gap-2">
            <span className="flex min-w-0 flex-1 items-center gap-1.5 text-sm">
              {!message.isRead ? (
                <span className="size-1.5 shrink-0 rounded-full bg-brand" />
              ) : null}
              <span className={message.isRead ? "truncate font-medium" : "truncate font-semibold"}>
                {sender}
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
  )
})

// WebView 使用系统选择器。输入正文和刷新列表时复用邮箱选项。
const MailboxOptions = memo(function MailboxOptions({ items }: { items: Mailbox[] }) {
  return items.map((item) => (
    <option key={item.id} value={item.id}>
      {item.address}
    </option>
  ))
})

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

// 复用主站的错误脱敏：服务端错误码/拼接的底层细节不原样展示；只有通用提示时用场景化兜底文案。
// 只存未翻译的源文案，渲染时再调用 uiText，这样切换语言后已显示的错误也会更新。
function errorMessage(error: unknown, fallback: string) {
  const message = safeErrorMessage(error, error instanceof ApiError ? error.status : undefined)
  return message === GENERIC_ERROR_MESSAGE ? fallback : message
}

export function MiniAppPage() {
  // 订阅界面语言，切换后整页重渲染以刷新 uiText 文案。
  useLanguage()
  const session = useAuthSession()
  const [mailGeneration, setMailGeneration] = useState<number | null>(null)
  // Mini App 绕过 AuthGuard，正文、草稿和列表都在本地状态里。会话变更时
  // 卸载整个邮箱，确保迟到的请求和下一次打开都无法复用旧账号内容。
  if (mailGeneration !== null && mailGeneration !== session.generation) {
    return <MiniAppError error="登录会话已失效，请重新登录" retry={() => setMailGeneration(null)} />
  }
  return <MiniAppSession onReady={setMailGeneration} />
}

function MiniAppError({ error, retry }: { error: string; retry: () => void }) {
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
        <Button type="button" className="mt-5 h-10 w-full" onClick={retry}>
          {uiText("重试")}
        </Button>
      </div>
    </div>
  )
}

// 输入留在搜索框内，提交时才查询服务器，避免每次键入都重绘长列表。
function MiniAppSearch({ query, onSearch }: { query: string; onSearch: (value: string) => void }) {
  const [value, setValue] = useState(query)
  const input = useRef<HTMLInputElement>(null)
  const clear = () => {
    setValue("")
    onSearch("")
    input.current?.focus()
  }
  return (
    <form
      role="search"
      className="mt-2"
      onSubmit={(event) => {
        event.preventDefault()
        const term = value.trim()
        setValue(term)
        onSearch(term)
        input.current?.blur()
      }}
    >
      <div className="flex items-center gap-1.5">
        <div className="relative min-w-0 flex-1">
          <Input
            ref={input}
            role="searchbox"
            value={value}
            placeholder={uiText("搜索当前文件夹")}
            aria-label={uiText("搜索邮件")}
            maxLength={256}
            enterKeyHint="search"
            autoComplete="off"
            className="pr-9"
            onChange={(event) => {
              setValue(event.target.value)
              if (!event.target.value) onSearch("")
            }}
            onKeyDown={(event) => {
              if (event.key === "Escape" && !event.nativeEvent.isComposing) clear()
            }}
          />
          {value ? (
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="absolute right-0 top-0 size-9 text-muted-foreground"
              aria-label={uiText("清除搜索")}
              onClick={clear}
            >
              <X className="size-4" />
            </Button>
          ) : null}
        </div>
        <Button
          type="submit"
          size="icon"
          variant="outline"
          className="size-9"
          aria-label={uiText("搜索")}
        >
          <Search className="size-4" />
        </Button>
      </div>
      {query && value.trim() !== query ? (
        <p className="mt-1 truncate text-xs text-muted-foreground">
          {uiText("当前搜索：{0}", [query])}
        </p>
      ) : null}
    </form>
  )
}

function MiniAppSession({ onReady }: { onReady: (generation: number) => void }) {
  const client = useQueryClient()
  const [authenticate] = useState(createMiniAppSession)
  const [view, setView] = useState<View>({ kind: "list" })
  const [mailboxes, setMailboxes] = useState<Mailbox[]>([])
  const [mailboxId, setMailboxId] = useState("")
  const [messages, setMessages] = useState<MailMessage[]>([])
  const [folder, setFolder] = useState<ListFolder>("Inbox")
  const [query, setQuery] = useState("")
  const [nextCursor, setNextCursor] = useState("")
  const [moreError, setMoreError] = useState("")
  const [listActivity, setListActivity] = useState<ListAction | null>("initial")
  const refreshing = listActivity === "refresh"
  const loadingMore = listActivity !== null && typeof listActivity === "object"
  const refreshSpin = useMinSpin(refreshing)
  // 刷新列表时仍可写信。迟到的列表响应只能更新列表提示，不能覆盖发送结果。
  const [listError, setListError] = useState("")
  const [error, setError] = useState("")
  const [booting, setBooting] = useState(true)
  const [bootAttempt, setBootAttempt] = useState(0)
  const [open, setOpen] = useState<MailMessage | null>(null)
  const [draft, setDraft] = useState(emptyDraft)
  const [confirmDiscard, setConfirmDiscard] = useState(false)
  const sendingRef = useRef(false)
  const [sending, setSending] = useState(false)
  const mainRef = useRef<HTMLElement | null>(null)
  const listScrollRef = useRef(0)
  const prevViewKindRef = useRef<View["kind"]>("list")

  useEffect(() => {
    const webApp = window.Telegram?.WebApp
    // 宿主桥接失效时，仍能用启动参数或 Cookie 加载邮箱。
    updateNativeUI(() => webApp?.ready())
    updateNativeUI(() => webApp?.expand())
    // 内置 Telegram SDK 仅识别 RGB/十六进制，6.9 之前的顶栏还只能使用主题键。
    const syncChromeColor = () => {
      try {
        if (!webApp?.isVersionAtLeast?.("6.1")) return
        const color = getComputedStyle(document.body).backgroundColor
        webApp.setHeaderColor?.(webApp.isVersionAtLeast("6.9") ? color : "bg_color")
        webApp.setBackgroundColor?.(color)
      } catch {
        // 客户端不支持配色时保留默认主题，不能阻断会话兑换和邮箱加载。
      }
    }
    syncChromeColor()
    updateNativeUI(() => webApp?.onEvent?.("themeChanged", syncChromeColor))
    let cancelled = false
    const boot = async () => {
      try {
        // 管理员关掉 Mini App 时不必再尝试换会话；读不到公开设置就按旧行为继续，
        // 避免一次网络抖动把入口直接判死。
        // 与站点标题共用在途请求。手动重试时重新检查开关，避免一直命中已关闭的缓存。
        const publicSettings = await client
          .fetchQuery({
            queryKey: ["public-settings"],
            queryFn: api.publicSettings,
            staleTime: bootAttempt ? 0 : 10_000,
            retry: false,
          })
          .catch(() => null)
        if (cancelled) return
        if (publicSettings?.telegramMiniAppEnabled === false) {
          // 只存源文案，渲染时（uiText(error)）再翻译。
          throw new Error("Telegram Mini App 已被管理员关闭。")
        }
        const initData = readTelegramInitData(
          window.location,
          () => window.Telegram?.WebApp?.initData
        )
        let generation = authSessionGeneration()
        if (initData) {
          try {
            const ready = await authenticate(client, initData, () => cancelled)
            if (cancelled || ready === undefined) return
            generation = ready
          } catch (err) {
            throw new Error(errorMessage(err, "Telegram 登录失败，请从机器人菜单重新打开。"), {
              cause: err,
            })
          }
        }
        if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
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
            errorMessage(
              err,
              initData ? "无法读取邮箱列表" : "没有拿到 Telegram 登录信息，请从机器人菜单重新打开。"
            ),
            { cause: err }
          )
        }
        if (cancelled) return
        if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
        // 没有 initData 时，邮箱接口验证了当前 Cookie。重试可能已经换了账号。
        if (!initData) startAuthSession(client)
        onReady(authSessionGeneration())
        setMailboxes(list.items)
        const stored = readStoredMailboxId()
        const preferred = list.items.find((item) => item.id === stored) || list.items[0]
        setMailboxId(preferred?.id || "")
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
      updateNativeUI(() => webApp?.offEvent?.("themeChanged", syncChromeColor))
    }
  }, [authenticate, bootAttempt, client, onReady])

  // 仅在写入期间保护星标。写入结束后发起的读请求可以看到其他客户端的更改。
  const pendingStars = useRef(new Map<string, { value: boolean }>())
  const [starring, setStarring] = useState<ReadonlySet<string>>(new Set())
  const listRequest = useRef<AbortController | null>(null)
  const loadMessages = useCallback(
    async (id: string, target: ListFolder, action: ListAction = "initial") => {
      const cursor = typeof action === "object" ? action.cursor : ""
      // 追加不能打断刷新或重复请求同一页。切换列表与刷新则可以抢占追加。
      if (!id || (cursor && listRequest.current)) return
      listRequest.current?.abort()
      const request = new AbortController()
      listRequest.current = request
      setListActivity(action)
      setMoreError("")
      setListError("")
      if (action === "initial") {
        setMessages([])
        setNextCursor("")
      }
      try {
        // 浅拷贝保留在途写入的引用，即使请求返回前写入失败，也能读到回滚值。
        const starsAtStart = new Map(pendingStars.current)
        const result = await api.messages(target, query, cursor, id, 50, "all", request.signal)
        if (request.signal.aborted) return
        const page = result.items.map((item) => {
          const star = pendingStars.current.get(item.id) ?? starsAtStart.get(item.id)
          return star ? { ...item, isStarred: star.value } : item
        })
        setMessages((current) => {
          if (!cursor) return page
          // 翻页有重叠时优先保留已有邮件的已读和星标状态。
          const seen = new Set(current.map((item) => item.id))
          return current.concat(
            page.filter((item) => {
              if (seen.has(item.id)) return false
              seen.add(item.id)
              return true
            })
          )
        })
        setNextCursor(result.nextCursor === cursor ? "" : result.nextCursor || "")
      } catch (err) {
        if (request.signal.aborted) return
        const message = errorMessage(err, "加载失败")
        if (cursor) setMoreError(message)
        else setListError(message)
      } finally {
        if (!request.signal.aborted) {
          listRequest.current = null
          setListActivity(null)
        }
      }
    },
    [query]
  )

  // 提交新视图后，短内容已经把 scrollTop 夹到了顶部。因此离开列表的
  // 事件里先记录旧位置，布局完成后只负责恢复位置或回到顶部。
  useLayoutEffect(() => {
    const el = mainRef.current
    const previous = prevViewKindRef.current
    prevViewKindRef.current = view.kind
    if (!el || previous === view.kind) return
    el.scrollTop = view.kind === "list" ? listScrollRef.current : 0
  }, [view.kind])

  useEffect(() => {
    if (mailboxId) writeStoredMailboxId(mailboxId)
  }, [mailboxId])

  useLayoutEffect(() => {
    if (!mailboxId) return
    if (mainRef.current) mainRef.current.scrollTop = 0
    void loadMessages(mailboxId, folder)
    return () => {
      listRequest.current?.abort()
    }
  }, [mailboxId, folder, loadMessages])

  const selectMailbox = (id: string) => {
    if (id === mailboxId) return
    setQuery("")
    setMailboxId(id)
  }

  const sendableMailboxes = useMemo(
    () => mailboxes.filter((item) => item.access !== "read"),
    [mailboxes]
  )
  const activeMailbox = mailboxes.find((item) => item.id === mailboxId)
  const draftMailbox = sendableMailboxes.find((item) => item.id === draft.mailboxId)

  const currentView = useRef(view)
  useLayoutEffect(() => {
    currentView.current = view
  }, [view])
  const detailRequest = useRef<AbortController | null>(null)
  useEffect(() => () => detailRequest.current?.abort(), [])
  const openMessage = useCallback(async (id: string) => {
    listScrollRef.current = mainRef.current?.scrollTop ?? 0
    // 刷新发起于打开之前，迟到的列表不能覆盖详情返回的已读和星标状态。
    listRequest.current?.abort()
    listRequest.current = null
    setListActivity(null)
    const star = pendingStars.current.get(id)
    detailRequest.current?.abort()
    const request = new AbortController()
    detailRequest.current = request
    setOpen(null)
    setListError("")
    setError("")
    setView({ kind: "read", id })
    try {
      // 与详情请求并行加载沙箱阅读器，列表和写信无需下载正文依赖。
      // 预加载失败时由 React.lazy 在实际渲染时处理。
      void loadMessageBody().catch(() => {})
      const message = await api.message(id, { signal: request.signal })
      if (request.signal.aborted) return
      const currentStar = pendingStars.current.get(id) ?? star
      const flags = { isRead: message.isRead, isStarred: currentStar?.value ?? message.isStarred }
      setOpen({ ...message, ...flags })
      setMessages((current) =>
        current.map((item) => (item.id === id ? { ...item, ...flags } : item))
      )
    } catch (err) {
      if (request.signal.aborted) return
      setListError(errorMessage(err, "打开邮件失败"))
      setView({ kind: "list" })
    } finally {
      if (detailRequest.current === request) detailRequest.current = null
    }
  }, [])

  const toggleStar = async (message: MailMessage) => {
    const { id, isStarred } = message
    if (pendingStars.current.has(id)) return
    const star = { value: !isStarred }
    pendingStars.current.set(id, star)
    setStarring(new Set(pendingStars.current.keys()))
    const update = (value: boolean) => {
      const patch = (item: MailMessage) => (item.id === id ? { ...item, isStarred: value } : item)
      setOpen((current) => current && patch(current))
      setMessages((current) => current.map(patch))
    }
    setError("")
    update(star.value)
    try {
      await api.star(id, star.value)
      if (mainRef.current) impact("light")
    } catch (err) {
      star.value = isStarred
      update(isStarred)
      const active = currentView.current
      if (active.kind === "read" && active.id === id) setError(errorMessage(err, "星标操作失败"))
    } finally {
      pendingStars.current.delete(id)
      setStarring(new Set(pendingStars.current.keys()))
    }
  }

  const startCompose = (message?: MailMessage, to?: string) => {
    // 从阅读页回复时沿用打开邮件前的位置。
    if (view.kind === "list") listScrollRef.current = mainRef.current?.scrollTop ?? 0
    // 和主站一样，一次写信共用一个幂等键。响应丢失后的重试由服务端重放，
    // 只有主动重新写信才生成新键，避免同一封邮件被投递两次。
    const clientToken = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
      byte.toString(16).padStart(2, "0")
    ).join("")
    const initial: Draft = {
      clientToken,
      mailboxId:
        sendableMailboxes.find((item) => item.id === mailboxId)?.id ||
        sendableMailboxes[0]?.id ||
        "",
      to: to ?? "",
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
    }
    setDraft(initial)
    setError(message && !to ? "无法确认回复地址，请核对后手动填写收件人。" : "")
    setView({ kind: "compose", initial })
  }

  const returnToList = () => {
    detailRequest.current?.abort()
    setConfirmDiscard(false)
    setDraft(emptyDraft)
    setOpen(null)
    setError("")
    setView({ kind: "list" })
  }

  // 回复自动填好的收件人和主题不算编辑。发送失败时保留重试机会。
  const hasDraftChanges =
    view.kind === "compose" &&
    (!!error ||
      !!draft.text ||
      draft.to !== view.initial.to ||
      draft.subject !== view.initial.subject ||
      draft.mailboxId !== view.initial.mailboxId)
  const handleBack = () => {
    if (sendingRef.current) return
    if (confirmDiscard) setConfirmDiscard(false)
    else if (hasDraftChanges) setConfirmDiscard(true)
    else returnToList()
  }
  useTelegramNavigation(view.kind !== "list", hasDraftChanges || sending, handleBack)

  const recipients = useMemo(() => splitEmails(draft.to), [draft.to])
  const sendDraft = async () => {
    const sender = sendableMailboxes.find((item) => item.id === draft.mailboxId)
    if (!sender || recipients.length === 0 || sendingRef.current || confirmDiscard) return
    sendingRef.current = true
    setError("")
    setSending(true)
    try {
      await api.send({
        clientToken: draft.clientToken,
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
      // 投递可以在离开页面后完成，但不能在列表清理后重新发起请求或触发震动。
      if (!mainRef.current) return
      impact("medium")
      selectMailbox(sender.id)
      returnToList()
      // 更换发件邮箱时由 mailboxId 的 effect 加载一次。
      if (sender.id === mailboxId) void loadMessages(sender.id, folder, "refresh")
    } catch (err) {
      setError(errorMessage(err, "发送失败"))
    } finally {
      sendingRef.current = false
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
      <MiniAppError
        error={error}
        retry={() => {
          setError("")
          setBooting(true)
          setBootAttempt((value) => value + 1)
        }}
      />
    )
  }

  const visibleError = view.kind === "list" ? listError : error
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
              disabled={sending}
              onClick={handleBack}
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
                <NativeSelect
                  value={mailboxId}
                  onChange={(event) => selectMailbox(event.currentTarget.value)}
                  className="h-8 max-w-[8.5rem] text-xs font-medium"
                  aria-label={uiText("选择邮箱")}
                >
                  <MailboxOptions items={mailboxes} />
                </NativeSelect>
              ) : null}
              <Button
                type="button"
                variant="outline"
                size="icon"
                className="size-8"
                disabled={listActivity === "initial" || refreshing}
                onClick={() => void loadMessages(mailboxId, folder, "refresh")}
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
            <MiniAppSearch key={mailboxId + folder} query={query} onSearch={setQuery} />
          </div>
        ) : null}
      </header>

      {visibleError ? (
        <p
          role="alert"
          className="mx-3 mt-2 shrink-0 rounded-lg border border-destructive/25 bg-destructive/5 px-3 py-2 text-xs leading-relaxed text-destructive"
        >
          {uiText(visibleError)}
        </p>
      ) : null}

      <main
        ref={mainRef}
        className="min-h-0 flex-1 overflow-y-scroll overscroll-contain px-3 py-3 [-ms-overflow-style:none] [scrollbar-gutter:stable] [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      >
        {view.kind === "list" ? (
          listActivity === "initial" || (refreshing && !messages.length && !nextCursor) ? (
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
          ) : messages.length === 0 && !nextCursor && listError ? (
            <Button
              type="button"
              variant="outline"
              className="w-full"
              onClick={() => void loadMessages(mailboxId, folder)}
            >
              {uiText("重试")}
            </Button>
          ) : messages.length === 0 && !nextCursor ? (
            <div className="flex flex-col items-center rounded-lg border border-dashed border-border/70 bg-card/60 px-4 py-16 text-center">
              <span className="flex size-11 items-center justify-center rounded-lg bg-muted text-muted-foreground">
                <Inbox className="size-4" />
              </span>
              <p className="mt-3 text-sm font-medium">
                {uiText(
                  query
                    ? "当前搜索没有匹配的邮件"
                    : folder === "Sent"
                      ? "已发送是空的"
                      : "收件箱是空的"
                )}
              </p>
            </div>
          ) : (
            <div className="overflow-hidden rounded-lg border border-border/60 bg-card shadow-sm">
              {messages.map((message, index) => (
                <MiniAppMessageRow
                  key={message.id}
                  message={message}
                  divider={index > 0}
                  onOpen={openMessage}
                />
              ))}
            </div>
          )
        ) : null}

        {view.kind === "list" && nextCursor ? (
          <div className="mt-3 space-y-2 text-center">
            {moreError ? (
              <p role="alert" className="text-xs text-destructive">
                {uiText(moreError)}
              </p>
            ) : null}
            <Button
              type="button"
              variant="outline"
              className="h-10 w-full"
              disabled={listActivity !== null}
              onClick={() => void loadMessages(mailboxId, folder, { cursor: nextCursor })}
            >
              {uiText(loadingMore ? "加载中…" : moreError ? "重试" : "加载更多")}
            </Button>
          </div>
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
                    disabled={starring.has(open.id) || activeMailbox?.access === "read"}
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
              <Suspense
                fallback={
                  <p role="status" className="p-3 text-sm">
                    {uiText("加载中…")}
                  </p>
                }
              >
                <MiniAppMessageBody
                  message={open}
                  sent={folder === "Sent" || open.folder === "Sent"}
                  onReply={sendableMailboxes.length ? (to) => startCompose(open, to) : undefined}
                />
              </Suspense>
            </article>
          )
        ) : null}

        {view.kind === "compose" ? (
          <div className="space-y-3.5 rounded-lg border border-border/60 bg-card p-3.5 shadow-sm">
            <label className="block text-xs font-medium text-muted-foreground">
              {uiText("发件人")}
              <span className="mt-1.5 flex items-center">
                <NativeSelect
                  value={draft.mailboxId}
                  disabled={sending}
                  onChange={(event) => {
                    const selected = event.currentTarget.value
                    setDraft((current) => ({ ...current, mailboxId: selected }))
                  }}
                  className="h-11 w-full text-sm text-foreground"
                  aria-label={uiText("选择发件人")}
                >
                  <MailboxOptions items={sendableMailboxes} />
                </NativeSelect>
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
                disabled={sending}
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
                disabled={sending}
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
                disabled={sending}
                onChange={(event) =>
                  setDraft((current) => ({ ...current, text: event.target.value }))
                }
              />
            </label>
          </div>
        ) : null}
      </main>

      {view.kind === "compose" ? (
        <Suspense
          fallback={
            <InlineDiscard open={confirmDiscard} onCancel={handleBack} onDiscard={returnToList} />
          }
        >
          <DiscardDialog open={confirmDiscard} onCancel={handleBack} onDiscard={returnToList} />
        </Suspense>
      ) : null}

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
            disabled={sending || confirmDiscard || recipients.length === 0 || !draftMailbox}
            onClick={() => void sendDraft()}
          >
            <Send className="size-4" /> {uiText(sending ? "发送中…" : "发送")}
          </Button>
        </div>
      ) : null}
    </div>
  )
}
