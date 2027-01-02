import { authApi } from "@/lib/auth-api"
import { StartupReady } from "@/components/route-startup"
import {
  type ComponentProps,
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
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { authSessionGeneration, startAuthSession, useAuthSession } from "@/lib/auth-session"
import { createMiniAppSession, readTelegramInitData } from "@/lib/miniapp-session"
import {
  ArrowLeft,
  Inbox,
  LoaderCircle,
  MailWarning,
  Paperclip,
  PencilLine,
  RotateCcw,
  Search,
  Send,
  Star,
  X,
} from "lucide-react"
import { api, type MailMessage, type Mailbox } from "@/lib/api"
import { useMiniAppExternal } from "@/hooks/use-miniapp-external"
import { availableMailFilters, externalMailFilter, type MailFilter } from "@/lib/mail-pagination"
import {
  checkedMailPage,
  externalMailScope,
  matchesMailDetail,
  validMailRow,
} from "@/lib/mail-validation"
import { isPlausibleRecipient, splitEmails } from "@/lib/compose-address"
import { withPrefix } from "@/lib/compose-subject"
import {
  MAX_RECIPIENTS_PER_MESSAGE,
  messageRecipientCount,
  normalizeRecipientPaste,
  visibleBccAddresses,
} from "@/lib/compose-recipients"
import { ApiError, errorMessage as safeErrorMessage } from "@/lib/ui-errors"
import { uiText, useLanguage } from "@/lib/language"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Textarea } from "@/components/ui/textarea"
import { NativeSelect } from "@/components/ui/native-select"

const loadMessageBody = () => import("@/components/miniapp-message-body")
const MiniAppMessageBody = lazy(loadMessageBody)
const loadSendReceipt = () => import("@/lib/compose-receipts")

// 写信时才预加载弹窗。分块下载失败不能让路由错误页卸载未发送的草稿。
const DiscardDialog = lazy(() =>
  import("@/components/confirm-dialog").then(
    ({ ConfirmDialog }) => ({ default: ConfirmDialog }),
    () => ({ default: InlineDiscard })
  )
)

function InlineDiscard({
  open,
  title,
  description,
  cancelText,
  confirmText,
  onOpenChange,
  onConfirm,
}: ComponentProps<typeof import("@/components/confirm-dialog").ConfirmDialog>) {
  if (!open) return null
  return (
    <section
      role="alert"
      className="shrink-0 space-y-3 border-t border-destructive/30 bg-card p-3 text-sm leading-6"
    >
      <p>
        {uiText(title)} {description && uiText(description)}
      </p>
      <div className="flex flex-wrap gap-2 [&>button]:h-11 [&>button]:flex-1">
        <Button type="button" onClick={() => onOpenChange(false)}>
          {uiText(cancelText || "取消")}
        </Button>
        <Button type="button" variant="destructive" onClick={() => onConfirm()}>
          {uiText(confirmText || "确认")}
        </Button>
      </div>
    </section>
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

const filterLabels: Record<MailFilter, string> = {
  all: "全部",
  unread: "未读",
  starred: "星标",
  attachments: "有附件",
}

type ListFolder = "Inbox" | "Sent"
type ListAction = "initial" | "refresh" | { cursor: string }

// WebView 桥接可能在切后台或关闭时断开。原生 UI 失败不能中断页面或丢掉草稿。
function tryNativeUI<T>(action: () => T): T | undefined {
  try {
    return action()
  } catch {
    // 仍可使用页内返回按钮和放弃确认框。
    return undefined
  }
}

// 客户端按钮和页面按钮共用返回逻辑。输入时只更新回调，不反复显隐原生按钮。
function useTelegramNavigation(showBack: boolean, protectDraft: boolean, onBack: () => void) {
  const back = useEffectEvent(onBack)
  useLayoutEffect(() => {
    if (!showBack) return
    const button = tryNativeUI(() => {
      const app = window.Telegram?.WebApp
      const button = app?.BackButton
      return button && app?.isVersionAtLeast?.("6.1") ? button : undefined
    })
    if (!button) return
    const handleClick = () => back()
    tryNativeUI(() => button.onClick(handleClick))
    tryNativeUI(() => button.show())
    return () => {
      tryNativeUI(() => button.offClick(handleClick))
      tryNativeUI(() => button.hide())
    }
  }, [showBack])

  useLayoutEffect(() => {
    if (!protectDraft) return
    const app = tryNativeUI(() => {
      const app = window.Telegram?.WebApp
      return app?.isVersionAtLeast?.("6.2") && !app.isClosingConfirmationEnabled ? app : undefined
    })
    if (!app) return
    tryNativeUI(() => app.enableClosingConfirmation?.())
    return () => {
      tryNativeUI(() => app.disableClosingConfirmation?.())
    }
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
  cc: string
  bcc: string
  subject: string
  text: string
  inReplyTo?: string
  references?: string
}

const emptyDraft: Draft = {
  clientToken: "",
  mailboxId: "",
  to: "",
  cc: "",
  bcc: "",
  subject: "",
  text: "",
}
const addressFields = ["to", "cc", "bcc"] as const
const addressLabels = { to: "收件人", cc: "抄送", bcc: "密送" }

function checkRecipients(to: string, cc: string, bcc: string) {
  const fields = { to: splitEmails(to), cc: splitEmails(cc), bcc: splitEmails(bcc) }
  const invalid = addressFields.find((field) => !fields[field].every(isPlausibleRecipient))
  const count = messageRecipientCount(fields)
  const problem = invalid
    ? uiText("请检查{0}地址格式。", [addressLabels[invalid]])
    : visibleBccAddresses(fields).length
      ? uiText("密送地址也出现在收件人或抄送中，其他人可见。请移除重复地址。")
      : count > MAX_RECIPIENTS_PER_MESSAGE
        ? uiText("每封邮件最多可填写 {0} 个收件地址。", [MAX_RECIPIENTS_PER_MESSAGE])
        : ""
  return { fields, invalid, problem, ready: count > 0 && !problem }
}

function formatStamp(value?: string, full = false) {
  if (!value) return ""
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ""
  const pad = (n: number) => String(n).padStart(2, "0")
  const year = date.getFullYear()
  const prefix = full || year !== new Date().getFullYear() ? `${year}/` : ""
  return `${prefix}${pad(date.getMonth() + 1)}/${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function senderLabel(message: MailMessage) {
  return message.fromName?.trim() || message.from
}

function senderInitial(label: string) {
  const first = label.trim().codePointAt(0)
  return first === undefined ? "?" : String.fromCodePoint(first).toUpperCase()
}

// 追加分页会保留已有邮件对象。只渲染新行，加载状态和刷新动画无需重新渲染整张列表。
const MiniAppMessageRow = memo(function MiniAppMessageRow({
  message,
  divider,
  onOpen,
}: {
  message: MailMessage
  divider: boolean
  onOpen: (message: MailMessage) => void
}) {
  const sender = senderLabel(message)
  return (
    <Button
      type="button"
      variant="ghost"
      className={`h-auto w-full flex-col items-stretch justify-start gap-0 whitespace-normal rounded-none border-0 px-3 py-3 text-left font-normal focus-visible:ring-inset focus-visible:ring-offset-0 active:translate-y-0 active:scale-100 ${
        divider ? "border-t border-border/75" : ""
      } ${!message.isRead ? "bg-brand-soft/50 hover:bg-brand-soft/80" : ""}`}
      onClick={() => onOpen(message)}
    >
      <div className="flex items-start gap-2.5">
        <span
          aria-hidden
          className={`mt-0.5 flex size-9 shrink-0 items-center justify-center rounded-lg text-sm font-semibold ${
            message.isRead ? "bg-muted text-muted-foreground" : "bg-brand-strong text-background"
          }`}
        >
          {senderInitial(sender)}
        </span>
        <div className="min-w-0 flex-1 space-y-1">
          <div className="flex items-baseline gap-2">
            <span className="flex min-w-0 flex-1 items-center gap-1.5 text-sm">
              {!message.isRead ? (
                <span className="size-1.5 shrink-0 rounded-full bg-brand" />
              ) : null}
              <span className={message.isRead ? "truncate font-medium" : "truncate font-semibold"}>
                {sender}
              </span>
              {message.isStarred ? <Star className="size-3 shrink-0 mail-star-active" /> : null}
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
          <p className="truncate text-[13px] leading-5 text-muted-foreground">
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
  // Mini App 跳过 AuthGuard，正文、草稿和列表都在本地状态里。会话变更时
  // 卸载整个邮箱，确保迟到的请求和下一次打开都无法复用旧账号内容。
  if (mailGeneration !== null && mailGeneration !== session.generation) {
    return <MiniAppError error="登录会话已失效，请重新登录" retry={() => setMailGeneration(null)} />
  }
  return <MiniAppSession onReady={setMailGeneration} />
}

function RetryLabel() {
  return (
    <>
      <RotateCcw aria-hidden="true" />
      <span className="truncate">{uiText("重试")}</span>
    </>
  )
}

function MiniAppError({ error, retry }: { error: string; retry: () => void }) {
  return (
    <div className="flex min-h-dvh items-center justify-center bg-background px-4">
      <StartupReady />
      <div
        role="alert"
        className="auth-card w-full min-w-0 max-w-sm rounded-lg border border-border/80 bg-card p-6 text-center"
      >
        <span className="mx-auto grid size-12 place-items-center rounded-lg border border-destructive/25 bg-destructive/10 text-destructive">
          <MailWarning aria-hidden="true" className="size-6" />
        </span>
        <p className="mt-3 text-base font-semibold">{uiText("打不开邮箱")}</p>
        <p className="mt-2 text-sm leading-6 text-pretty wrap-anywhere text-muted-foreground">
          {error ? uiText(error) : uiText("没有找到可用的邮箱。")}
        </p>
        <Button type="button" className="mt-5 h-11 w-full" onClick={retry}>
          <RetryLabel />
        </Button>
      </div>
    </div>
  )
}

// 输入留在搜索框内，提交时才查询服务器，避免每次键入都重绘长列表。
function MiniAppSearch({
  query,
  onSearch,
  filter,
  onFilter,
  local,
}: {
  local: boolean
  query: string
  onSearch: (value: string) => void
  filter: MailFilter
  onFilter: (value: MailFilter) => void
}) {
  const [value, setValue] = useState(query)
  const input = useRef<HTMLInputElement>(null)
  const beforeComposition = useRef<string | null>(null)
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
        if (beforeComposition.current !== null) return
        const term = value.trim()
        setValue(term)
        onSearch(term)
        input.current?.blur()
      }}
    >
      <div className="flex items-center gap-1.5">
        <NativeSelect
          aria-label={uiText("筛选邮件")}
          value={filter}
          className={`h-10 w-[5.25rem] shrink-0 px-2 text-sm ${filter === "all" ? "bg-card" : "border-brand/40 bg-brand-soft text-brand-strong"}`}
          onChange={(event) => onFilter(event.currentTarget.value as MailFilter)}
        >
          {availableMailFilters(local).map((value) => (
            <option key={value} value={value}>
              {uiText(filterLabels[value])}
            </option>
          ))}
        </NativeSelect>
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
            className="h-10 bg-card pr-10"
            onChange={(event) => {
              setValue(event.target.value)
              if (beforeComposition.current === null && !event.target.value) onSearch("")
            }}
            onCompositionStart={() => {
              beforeComposition.current = value
            }}
            onCompositionEnd={(event) => {
              const previous = beforeComposition.current
              beforeComposition.current = null
              if (previous !== null && !event.data) setValue(previous)
              else setValue(event.currentTarget.value)
            }}
            onKeyDown={(event) => {
              if (
                beforeComposition.current !== null ||
                event.nativeEvent.isComposing ||
                event.nativeEvent.keyCode === 229
              )
                return
              if (event.key === "Escape") clear()
            }}
          />
          {value ? (
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="absolute right-0 top-0 size-10"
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
          className="size-10 text-brand-strong"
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
  const publicSettingsQuery = useQuery({
    queryKey: ["public-settings"],
    queryFn: authApi.publicSettings,
    enabled: mailboxes.length > 0,
    staleTime: 10_000,
    retry: false,
    refetchOnReconnect: true,
  })
  const [mailboxId, setMailboxId] = useState("")
  const externalEnabled =
    mailboxes.length > 0 && publicSettingsQuery.data?.externalImapEnabled === true
  const [selection, setSelection] = useState<{ id: string; scope: string }>()
  const accountId = selection?.id ?? ""
  const [folderName, setFolderName] = useState("")
  const external = useMiniAppExternal(externalEnabled, mailboxes, selection, folderName)
  const remoteFolder = external.folder?.name
  const hasRemoteFolder = !!remoteFolder
  const externalAccount = external.account
  const { refreshFolders } = external
  const [requestedFilter, setFilter] = useState<MailFilter>("all")
  const local = !accountId || externalAccount?.storageMode === "local"
  const filter = externalMailFilter(requestedFilter, local ? "local" : "remote")
  const [rows, setRows] = useState<MailMessage[]>([])
  // 服务端负责整箱筛选。保留原页，读信后隐藏已读项，取消星标失败时原位恢复。
  const messages = useMemo(() => {
    if (filter === "unread") return rows.filter((item) => !item.isRead)
    if (filter === "starred") return rows.filter((item) => item.isStarred)
    return rows
  }, [filter, rows])
  const [folder, setFolder] = useState<ListFolder>("Inbox")
  const sentFolder = accountId ? external.folder?.role === "Sent" : folder === "Sent"
  const [query, setQuery] = useState("")
  const [nextCursor, setNextCursor] = useState("")
  const [moreError, setMoreError] = useState("")
  const [listActivity, setListActivity] = useState<ListAction | null>("initial")
  const refreshing = listActivity === "refresh"
  const loadingMore = listActivity !== null && typeof listActivity === "object"
  // 刷新列表时仍可写信。迟到的列表响应只能更新列表提示，不能覆盖发送结果。
  const [listError, setListError] = useState("")
  const [listStarError, setListStarError] = useState("")
  const [listReadError, setListReadError] = useState("")
  const [error, setError] = useState("")
  const [booting, setBooting] = useState(true)
  const [bootAttempt, setBootAttempt] = useState(0)
  const [open, setOpen] = useState<MailMessage | null>(null)
  const [draft, setDraft] = useState(emptyDraft)
  const [showCopies, setShowCopies] = useState(false)
  const [confirmDiscard, setConfirmDiscard] = useState(false)
  const sendingRef = useRef(false)
  const [sending, setSending] = useState(false)
  const mainRef = useRef<HTMLElement | null>(null)
  const listScrollRef = useRef(0)
  const prevViewKindRef = useRef<View["kind"]>("list")

  useEffect(() => {
    const webApp = window.Telegram?.WebApp
    // 宿主桥接失效时，仍能用启动参数或 Cookie 加载邮箱。
    tryNativeUI(() => webApp?.ready())
    tryNativeUI(() => webApp?.expand())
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
    tryNativeUI(() => webApp?.onEvent?.("themeChanged", syncChromeColor))
    let cancelled = false
    const boot = async () => {
      try {
        // 管理员关掉 Mini App 时不必再尝试换会话；读不到公开设置就按旧行为继续，
        // 避免一次网络抖动把入口直接判死。
        // 与站点标题共用在途请求。手动重试时重新检查开关，避免一直命中已关闭的缓存。
        const publicSettings = await client
          .fetchQuery({
            queryKey: ["public-settings"],
            queryFn: authApi.publicSettings,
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
      tryNativeUI(() => webApp?.offEvent?.("themeChanged", syncChromeColor))
    }
  }, [authenticate, bootAttempt, client, onReady])

  // 写入和回查期间保护星标。确认后发起的读请求可以看到其他客户端的更改。
  const pendingStars = useRef(new Map<string, { value: boolean; lookup: AbortController }>())
  const [starring, setStarring] = useState<ReadonlySet<string>>(new Set())
  const listRequest = useRef<{ controller: AbortController; readIds: Set<string> } | null>(null)
  const loadMessages = useCallback(
    async (id: string, target: ListFolder, action: ListAction = "initial") => {
      const cursor = typeof action === "object" ? action.cursor : ""
      // 追加不能打断刷新或重复请求同一页。切换列表与刷新则可以抢占追加。
      if (!id || (cursor && listRequest.current)) return
      if (accountId && (!remoteFolder || externalAccount?.mailboxId !== id)) return
      listRequest.current?.controller.abort()
      const request = new AbortController()
      const readIds = new Set<string>()
      listRequest.current = { controller: request, readIds }
      setListActivity(action)
      setMoreError("")
      setListError("")
      if (!cursor) {
        setListStarError("")
        setListReadError("")
      }
      if (action === "initial") {
        setRows([])
        setNextCursor("")
      }
      try {
        // 浅拷贝保留在途写入的引用，即使请求返回前写入失败，也能读到回滚值。
        const starsAtStart = new Map(pendingStars.current)
        const result =
          accountId && remoteFolder
            ? await api.externalMessages(
                accountId,
                remoteFolder,
                cursor,
                query,
                50,
                filter,
                request.signal
              )
            : await api.messages(target, query, cursor, id, 50, filter, request.signal)
        if (request.signal.aborted) return
        const page = checkedMailPage(result, cursor, id, accountId || undefined).items.map(
          (item) => {
            const star = pendingStars.current.get(item.id) ?? starsAtStart.get(item.id)
            if (!star && !readIds.has(item.id)) return item
            return {
              ...item,
              isStarred: star?.value ?? item.isStarred,
              isRead: item.isRead || readIds.has(item.id),
            }
          }
        )
        setRows((current) => {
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
        setNextCursor(result.nextCursor || "")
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
    [filter, query, accountId, remoteFolder, externalAccount?.mailboxId]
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
    if (accountId && !remoteFolder) {
      setRows([])
      setNextCursor("")
      setListActivity("initial")
      setListError("")
      return
    }
    void loadMessages(mailboxId, folder)
    return () => {
      listRequest.current?.controller.abort()
    }
  }, [mailboxId, folder, loadMessages, accountId, remoteFolder])

  const selectMailbox = (value: string) => {
    const account = external.accounts.find((item) => "external:" + item.id === value)
    const scope = externalMailScope(account)
    const id = account?.mailboxId ?? value
    if (
      !mailboxes.some((item) => item.id === id) ||
      (id === mailboxId && scope === selection?.scope)
    )
      return
    setSelection(account && scope ? { id: account.id, scope } : undefined)
    setFolderName("")
    if (accountId || account) setFolder("Inbox")
    setQuery("")
    setFilter("all")
    setMailboxId(id)
  }

  const sendableMailboxes = useMemo(
    () =>
      mailboxes.filter(
        (item) =>
          item.access !== "read" &&
          (!accountId || (external.canSend && item.id === externalAccount?.mailboxId))
      ),
    [mailboxes, accountId, external.canSend, externalAccount?.mailboxId]
  )
  const activeMailbox = useMemo(
    () => mailboxes.find((item) => item.id === mailboxId),
    [mailboxes, mailboxId]
  )
  const canOrganize =
    activeMailbox?.access !== "read" && (!accountId || (!!externalAccount && external.canOrganize))
  const canDownload = !accountId || external.canDownload
  const draftMailbox = sendableMailboxes.find((item) => item.id === draft.mailboxId)

  const currentView = useRef(view)
  useLayoutEffect(() => {
    currentView.current = view
  }, [view])
  const detailRequest = useRef<AbortController | null>(null)
  // 自有邮箱的未读详情可能写入已读状态。返回后只接收该回执，切换邮箱即取消。
  const pendingReads = useRef(new Map<string, AbortController>())
  useLayoutEffect(() => {
    const reads = pendingReads.current
    const stars = pendingStars.current
    setListStarError("")
    setListReadError("")
    setStarring((previous) => (previous.size ? new Set() : previous))
    return () => {
      detailRequest.current?.abort()
      for (const request of reads.values()) request.abort()
      reads.clear()
      for (const star of stars.values()) star.lookup.abort()
      stars.clear()
    }
  }, [mailboxId, accountId, externalAccount?.id, hasRemoteFolder])
  // 同一账号更换连接后可以复用 UID。关闭旧正文，不把星标、附件或回复带到新连接。
  useLayoutEffect(() => {
    if (accountId && !hasRemoteFolder && view.kind === "read") {
      setOpen(null)
      setView({ kind: "list" })
    }
  }, [accountId, hasRemoteFolder, view.kind])
  const reconcileRead = useCallback((id: string) => {
    // 同时刷新的列表可能是更早的快照，仅修正这一次请求。
    listRequest.current?.readIds.add(id)
    setRows((current) => current.map((item) => (item.id === id ? { ...item, isRead: true } : item)))
  }, [])
  const openMessage = useCallback(
    async ({ id, isRead }: MailMessage) => {
      listScrollRef.current = mainRef.current?.scrollTop ?? 0
      // 刷新发起于打开之前，迟到的列表不能覆盖详情返回的已读和星标状态。
      listRequest.current?.controller.abort()
      listRequest.current = null
      setListActivity(null)
      const star = pendingStars.current.get(id)
      detailRequest.current?.abort()
      pendingReads.current.get(id)?.abort()
      const request = new AbortController()
      if (!isRead && canOrganize && !accountId) pendingReads.current.set(id, request)
      detailRequest.current = request
      setOpen(null)
      setListError("")
      setListStarError("")
      setListReadError("")
      setError("")
      setView({ kind: "read", id })
      try {
        // 与详情请求并行加载沙箱阅读器，列表和写信无需下载正文依赖。
        // 预加载失败时由 React.lazy 在实际渲染时处理。
        void loadMessageBody().catch(() => {})
        const message = accountId
          ? await api.externalMessage(accountId, id, request.signal)
          : await api.message(id, { signal: request.signal })
        if (request.signal.aborted) return
        if (
          !matchesMailDetail(message, {
            id,
            mailboxId,
            externalAccountId: accountId || undefined,
          }) ||
          (accountId && !validMailRow(message))
        )
          throw new Error("无法确认邮件所属邮箱，请刷新后重试。")
        if (detailRequest.current !== request) {
          if (message.isRead) reconcileRead(id)
          return
        }
        const currentStar = pendingStars.current.get(id) ?? star
        const flags = { isRead: message.isRead, isStarred: currentStar?.value ?? message.isStarred }
        setOpen({ ...message, ...flags, attachments: canDownload ? message.attachments : [] })
        setRows((current) => current.map((item) => (item.id === id ? { ...item, ...flags } : item)))
        // 外部详情只读。按账号写回已读，不让慢速 IMAP 拖延正文显示。
        if (
          externalAccount &&
          canOrganize &&
          !message.isRead &&
          (externalAccount.storageMode === "local" || externalAccount.syncReadState)
        ) {
          pendingReads.current.set(id, request)
          try {
            const receipt = await api.markExternalRead(externalAccount.id, id, true)
            if (request.signal.aborted) return
            if (receipt?.ok !== true || receipt.read !== true) throw new Error("无法确认已读状态")
            reconcileRead(id)
            // 同一封镜像邮件可能出现在多个目录，只刷新目录计数，保留当前分页和滚动位置。
            void refreshFolders()
          } catch {
            if (!request.signal.aborted) {
              const active = currentView.current
              if (detailRequest.current === request && active.kind === "read" && active.id === id)
                setError("未能同步已读状态")
              else setListReadError("未能同步已读状态")
            }
          }
        }
      } catch (err) {
        if (request.signal.aborted || detailRequest.current !== request) return
        setListError(errorMessage(err, "打开邮件失败"))
        setView({ kind: "list" })
      } finally {
        if (pendingReads.current.get(id) === request) pendingReads.current.delete(id)
        if (detailRequest.current === request) detailRequest.current = null
      }
    },
    [mailboxId, accountId, externalAccount, canOrganize, canDownload, reconcileRead, refreshFolders]
  )

  const toggleStar = async (message: MailMessage) => {
    const { id, isStarred } = message
    if (!canOrganize || pendingStars.current.has(id)) return
    const generation = authSessionGeneration()
    const star = { value: !isStarred, lookup: new AbortController() }
    const isCurrent = () =>
      pendingStars.current.get(id) === star && generation === authSessionGeneration()
    const identity = { id, mailboxId, externalAccountId: accountId || undefined }
    pendingStars.current.set(id, star)
    setStarring(new Set(pendingStars.current.keys()))
    const update = (value: boolean) => {
      const patch = (item: MailMessage) =>
        item.id === id && matchesMailDetail(item, identity) ? { ...item, isStarred: value } : item
      setOpen((current) => current && patch(current))
      setRows((current) => current.map(patch))
    }
    setError("")
    update(star.value)
    try {
      if (accountId) await api.externalStar(accountId, id, star.value)
      else await api.star(id, star.value)
      if (isCurrent()) impact("light")
    } catch (err) {
      if (!isCurrent()) return
      let failure = errorMessage(err, "星标操作失败")
      // 写入可能已经生效。回查期间继续保护乐观值，不重发写入，也不触发自动已读。
      if (!(err instanceof ApiError) || [0, 408].includes(err.status) || err.status >= 500) {
        const { signal } = star.lookup
        const detail = await (
          accountId
            ? api.externalMessage(accountId, id, signal)
            : api.message(id, { markRead: false, signal })
        ).catch(() => undefined)
        if (!isCurrent()) return
        if (
          detail &&
          matchesMailDetail(detail, identity) &&
          typeof detail.isStarred === "boolean"
        ) {
          if (detail.isStarred === star.value) return
          failure = "星标操作失败"
        } else {
          failure = "未能确认星标状态，请刷新后核对。"
        }
      }
      star.value = isStarred
      update(isStarred)
      const active = currentView.current
      if (active.kind === "read" && active.id === id) setError(failure)
      else setListStarError(failure)
    } finally {
      if (pendingStars.current.get(id) === star) {
        pendingStars.current.delete(id)
        setStarring(new Set(pendingStars.current.keys()))
      }
    }
  }

  const startCompose = (message?: MailMessage, to?: string) => {
    // 写信时预取回执校验。弱网加载失败时，发送按钮仍可重试加载并保留草稿。
    void loadSendReceipt().catch(() => {})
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
      cc: "",
      bcc: "",
      subject: message ? withPrefix(message.subject, "Re:") : "",
      text: "",
      inReplyTo: message?.messageId,
      references:
        message && message.messageId
          ? [message.references, message.messageId].filter(Boolean).join(" ")
          : undefined,
    }
    setShowCopies(false)
    setDraft(initial)
    setError(message && !to ? "无法确认回复地址，请核对后手动填写收件人。" : "")
    setView({ kind: "compose", initial })
  }

  const returnToList = () => {
    if (view.kind === "read" && !pendingReads.current.has(view.id)) detailRequest.current?.abort()
    detailRequest.current = null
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
      addressFields.some((field) => draft[field] !== view.initial[field]) ||
      draft.subject !== view.initial.subject ||
      draft.mailboxId !== view.initial.mailboxId)
  const handleBack = () => {
    if (sendingRef.current) return
    if (confirmDiscard) setConfirmDiscard(false)
    else if (hasDraftChanges) setConfirmDiscard(true)
    else returnToList()
  }
  useTelegramNavigation(view.kind !== "list", hasDraftChanges || sending, handleBack)

  const recipients = useMemo(
    () => checkRecipients(draft.to, draft.cc, draft.bcc),
    [draft.to, draft.cc, draft.bcc]
  )
  const sendDraft = async () => {
    const sender = sendableMailboxes.find((item) => item.id === draft.mailboxId)
    if (!sender || !recipients.ready || sendingRef.current || confirmDiscard) return
    const generation = authSessionGeneration()
    const isCurrent = () => !!mainRef.current && generation === authSessionGeneration()
    sendingRef.current = true
    setError("")
    setSending(true)
    try {
      const { matchesSentMessage } = await loadSendReceipt().catch(() => {
        throw new Error("发送失败，请稍后重试。")
      })
      if (!isCurrent()) return
      const payload = {
        clientToken: draft.clientToken,
        mailboxId: sender.id,
        from: sender.address,
        ...recipients.fields,
        subject: draft.subject,
        text: draft.text,
        html: "",
        inReplyTo: draft.inReplyTo,
        references: draft.references,
        attachments: [],
      }
      const sent = await api.send(payload)
      // 同主站一样，只有发件邮箱和所有收件人都匹配时才能清空草稿。
      if (!matchesSentMessage(sent, payload))
        throw new Error("无法确认发送结果，请先检查已发送邮件。")
      // 投递可以在离开页面后完成，但不能在列表清理后重新发起请求或触发震动。
      if (!isCurrent()) return
      impact("medium")
      if (!accountId) selectMailbox(sender.id)
      returnToList()
      // 更换发件邮箱时由 mailboxId 的 effect 加载一次。
      if (sender.id === mailboxId) void loadMessages(sender.id, folder, "refresh")
    } catch (err) {
      if (isCurrent()) setError(errorMessage(err, "发送失败"))
    } finally {
      sendingRef.current = false
      setSending(false)
    }
  }

  if (booting) {
    return (
      <div className="flex min-h-dvh items-center justify-center bg-background px-4 text-foreground">
        <div
          role="status"
          className="flex flex-col items-center gap-3 text-sm text-muted-foreground"
        >
          <span className="flex size-11 items-center justify-center rounded-lg bg-brand-soft text-brand-strong">
            <LoaderCircle aria-hidden="true" className="size-5 motion-safe:animate-spin" />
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

  const visibleError = view.kind === "list" ? listError || listStarError || listReadError : error
  return (
    <div
      className="mx-auto flex max-w-3xl flex-col overflow-hidden bg-background text-foreground sm:border-x sm:border-border/70"
      // Telegram 的键盘/顶栏动画会让 100dvh 上下变化，底栏跟着抖；
      // 优先用客户端注入的稳定视口高度，老客户端退回 100dvh。
      style={{ height: "var(--tg-viewport-stable-height, 100dvh)" }}
    >
      <StartupReady waiting={listActivity === "initial"} />
      <header className="z-10 shrink-0 border-b border-border/80 bg-card pt-[max(env(safe-area-inset-top),var(--tg-content-safe-area-inset-top,0px))] shadow-[var(--control-shadow)]">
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
            <span className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-brand-soft text-brand-strong">
              {sentFolder ? (
                <Send aria-hidden="true" className="size-5" />
              ) : (
                <Inbox aria-hidden="true" className="size-5" />
              )}
            </span>
          )}
          <div className="min-w-0 flex-1">
            <h1 className="truncate text-base font-semibold leading-tight">
              {view.kind === "compose"
                ? uiText("写邮件")
                : view.kind === "read"
                  ? uiText("邮件详情")
                  : accountId
                    ? uiText("外部接入邮箱")
                    : sentFolder
                      ? uiText("已发送")
                      : uiText("收件箱")}
            </h1>
            {view.kind === "list" &&
            (mailboxes.length > 1 || external.accounts.length > 0 || accountId) ? (
              <NativeSelect
                value={accountId ? "external:" + (externalAccount?.id ?? "") : mailboxId}
                onChange={(event) => selectMailbox(event.currentTarget.value)}
                className="mt-1 h-10 w-full min-w-0 max-w-sm bg-muted/50 px-2 text-sm font-medium"
                aria-label={uiText("选择邮箱")}
              >
                <MailboxOptions items={mailboxes} />
                {accountId && !externalAccount && (
                  <option value="external:" disabled>
                    {uiText("外部邮箱不可用")}
                  </option>
                )}
                {external.accounts.length > 0 && (
                  <optgroup label={uiText("外部接入邮箱")}>
                    {external.accounts.map((item) => (
                      <option key={item.id} value={"external:" + item.id}>
                        {uiText("外部邮箱")} · {item.name || item.username || item.host}
                      </option>
                    ))}
                  </optgroup>
                )}
              </NativeSelect>
            ) : view.kind === "list" && activeMailbox ? (
              <p className="mt-0.5 truncate text-xs text-muted-foreground">
                {activeMailbox.address}
              </p>
            ) : null}
          </div>
          {view.kind === "list" ? (
            <div className="flex shrink-0 items-center">
              <Button
                type="button"
                variant="outline"
                size="icon"
                className="size-10"
                disabled={listActivity === "initial" || refreshing}
                onClick={() => {
                  if (publicSettingsQuery.isError) void publicSettingsQuery.refetch()
                  if (externalAccount) void refreshFolders()
                  void loadMessages(mailboxId, folder, "refresh")
                }}
                aria-label={uiText("刷新")}
              >
                <RefreshIcon active={refreshing} />
              </Button>
            </div>
          ) : null}
        </div>
        {/* 读信和写信期间保留同一列表的搜索输入，切换邮箱或文件夹时由 key 重置。 */}
        <div hidden={view.kind !== "list"} className="px-3 pb-2.5">
          {accountId ? (
            <NativeSelect
              aria-label={uiText("外部文件夹")}
              value={remoteFolder || ""}
              className="h-10 w-full min-w-0 bg-card px-3 text-sm font-medium"
              disabled={!remoteFolder}
              onChange={(event) => setFolderName(event.currentTarget.value)}
            >
              {external.folders.map((item) => (
                <option key={item.name} value={item.name}>
                  {item.displayName || item.name}
                  {item.unreadCount > 0 ? " · " + item.unreadCount : ""}
                </option>
              ))}
            </NativeSelect>
          ) : (
            <div className="flex rounded-lg border border-border/80 bg-muted/70 p-0.5">
              {(["Inbox", "Sent"] as ListFolder[]).map((item) => (
                <Button
                  key={item}
                  type="button"
                  variant="ghost"
                  aria-pressed={folder === item}
                  className={
                    folder === item
                      ? "flex-1 border-brand/20 bg-card px-3 text-brand-strong shadow-[var(--control-shadow)] hover:bg-card hover:text-brand-strong"
                      : "flex-1 px-3 text-muted-foreground"
                  }
                  onClick={() => setFolder(item)}
                >
                  {uiText(item === "Inbox" ? "收件箱" : "已发送")}
                </Button>
              ))}
            </div>
          )}
          <MiniAppSearch
            key={JSON.stringify([mailboxId, folder, accountId, remoteFolder])}
            local={local}
            query={query}
            onSearch={setQuery}
            filter={filter}
            onFilter={setFilter}
          />
        </div>
      </header>

      {(view.kind === "list" || (accountId && !externalAccount)) && external.error && (
        <div
          role="alert"
          className="mx-3 mt-2 flex shrink-0 flex-wrap items-center gap-2 rounded-lg border border-warning-border bg-warning-soft px-3 py-1.5 text-sm text-warning-strong"
        >
          <span className="min-w-0 flex-1 basis-32 wrap-anywhere">{uiText(external.error)}</span>
          <Button
            variant="outline"
            size="lg"
            className="ml-auto max-w-full shrink-0 px-3"
            onClick={external.retry}
          >
            <RetryLabel />
          </Button>
        </div>
      )}
      {visibleError ? (
        <p
          role="alert"
          className="mx-3 mt-2 shrink-0 rounded-lg border border-destructive/25 bg-destructive/5 px-3 py-2 text-sm leading-6 wrap-anywhere text-destructive"
        >
          {uiText(visibleError)}
        </p>
      ) : null}

      <main
        ref={mainRef}
        data-mail-reader-viewport
        className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-3 py-3 [-ms-overflow-style:none] [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      >
        {view.kind === "list" ? (
          accountId && external.error && !remoteFolder ? null : listActivity === "initial" ||
            (refreshing && !messages.length && !nextCursor) ? (
            <div
              role="status"
              aria-busy="true"
              className="overflow-hidden rounded-lg border border-border/80 bg-card shadow-[var(--panel-shadow)]"
            >
              <span className="sr-only">{uiText("加载中…")}</span>
              {[0, 1, 2, 3, 4].map((index) => (
                <div
                  key={index}
                  aria-hidden="true"
                  className={`flex items-start gap-2.5 px-3 py-3 ${index > 0 ? "border-t border-border/75" : ""}`}
                >
                  <Skeleton className="mt-0.5 size-9 shrink-0" />
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex h-5 items-center justify-between gap-3">
                      <Skeleton className="h-3 w-2/5" />
                      <Skeleton className="h-3 w-16" />
                    </div>
                    <div className="flex h-5 items-center">
                      <Skeleton className="h-3 w-3/4" />
                    </div>
                    <div className="flex h-5 items-center">
                      <Skeleton className="h-3 w-1/2" />
                    </div>
                  </div>
                </div>
              ))}
            </div>
          ) : messages.length === 0 && !nextCursor && listError ? (
            <Button
              type="button"
              variant="outline"
              size="lg"
              className="w-full"
              onClick={() => void loadMessages(mailboxId, folder)}
            >
              <RetryLabel />
            </Button>
          ) : messages.length === 0 && !nextCursor ? (
            <div className="flex flex-col items-center rounded-lg border border-dashed border-border/70 bg-card/60 px-4 py-16 text-center">
              <span className="grid size-12 place-items-center rounded-lg border border-brand/15 bg-brand-soft text-brand-strong">
                {query || filter !== "all" ? (
                  <Search aria-hidden="true" className="size-5" />
                ) : sentFolder ? (
                  <Send aria-hidden="true" className="size-5" />
                ) : (
                  <Inbox aria-hidden="true" className="size-5" />
                )}
              </span>
              <p className="mt-3 text-sm font-medium">
                {uiText(
                  filter !== "all"
                    ? "没有符合筛选条件的邮件"
                    : query
                      ? "当前搜索没有匹配的邮件"
                      : accountId
                        ? "当前文件夹为空"
                        : sentFolder
                          ? "已发送是空的"
                          : "收件箱是空的"
                )}
              </p>
              {filter !== "all" && (
                <Button
                  type="button"
                  variant="outline"
                  size="lg"
                  className="mt-3 max-w-full px-4"
                  onClick={() => setFilter("all")}
                >
                  <X aria-hidden="true" />
                  <span className="truncate">{uiText("清除筛选")}</span>
                </Button>
              )}
            </div>
          ) : messages.length > 0 ? (
            <div className="overflow-hidden rounded-lg border border-border/80 bg-card shadow-[var(--panel-shadow)]">
              {messages.map((message, index) => (
                <MiniAppMessageRow
                  key={message.id}
                  message={message}
                  divider={index > 0}
                  onOpen={openMessage}
                />
              ))}
            </div>
          ) : null
        ) : null}

        {view.kind === "list" && nextCursor ? (
          <div className="mt-3 space-y-2 text-center">
            {moreError ? (
              <p role="alert" className="text-sm wrap-anywhere text-destructive">
                {uiText(moreError)}
              </p>
            ) : null}
            <Button
              type="button"
              variant="outline"
              size="lg"
              className="w-full"
              disabled={listActivity !== null}
              onClick={() => void loadMessages(mailboxId, folder, { cursor: nextCursor })}
            >
              {loadingMore ? (
                <>
                  <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />
                  <span className="truncate">{uiText("加载中…")}</span>
                </>
              ) : moreError ? (
                <RetryLabel />
              ) : (
                <span className="truncate">{uiText("加载更多")}</span>
              )}
            </Button>
          </div>
        ) : null}

        {view.kind === "read" ? (
          !open ? (
            <div
              role="status"
              className="flex flex-col items-center gap-3 py-16 text-sm text-muted-foreground"
            >
              <span className="flex size-11 items-center justify-center rounded-lg bg-brand-soft text-brand-strong">
                <LoaderCircle aria-hidden="true" className="size-5 motion-safe:animate-spin" />
              </span>
              {uiText("加载中…")}
            </div>
          ) : (
            <article className="overflow-clip rounded-lg border border-border/80 bg-card shadow-[var(--panel-shadow)]">
              <div className="border-b border-border/60 px-3.5 py-3">
                <div className="flex items-start gap-2">
                  <h2 className="min-w-0 flex-1 wrap-anywhere text-lg font-semibold leading-snug">
                    {open.subject || uiText("(无主题)")}
                  </h2>
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    className="size-10 text-icon-muted mail-star-hover"
                    disabled={starring.has(open.id) || !canOrganize}
                    onClick={() => void toggleStar(open)}
                    aria-label={uiText("星标")}
                    aria-pressed={open.isStarred}
                  >
                    <Star className={open.isStarred ? "size-4 mail-star-active" : "size-4"} />
                  </Button>
                </div>
                <div className="mt-3 flex items-center gap-2">
                  <span className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-brand-soft text-sm font-semibold text-brand-strong">
                    {senderInitial(senderLabel(open))}
                  </span>
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm font-medium">{senderLabel(open)}</p>
                    <p className="truncate text-xs text-muted-foreground">{open.from}</p>
                  </div>
                  <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                    {formatStamp(open.receivedAt || open.sentAt, true)}
                  </span>
                </div>
              </div>
              <Suspense
                fallback={
                  <div role="status" className="min-h-44 space-y-3 p-4">
                    <span className="sr-only">{uiText("加载中…")}</span>
                    <Skeleton className="h-4 w-1/3" />
                    <Skeleton className="h-4 w-full" />
                    <Skeleton className="h-4 w-3/4" />
                  </div>
                }
              >
                <MiniAppMessageBody
                  message={open}
                  sent={sentFolder || open.folder === "Sent"}
                  onReply={sendableMailboxes.length ? (to) => startCompose(open, to) : undefined}
                />
              </Suspense>
            </article>
          )
        ) : null}

        {view.kind === "compose" ? (
          <div className="space-y-4 rounded-lg border border-border/80 bg-card p-3.5 shadow-[var(--panel-shadow)]">
            <label className="block text-sm font-medium text-foreground transition-colors focus-within:text-brand-strong">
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
                <span className="mt-1 block wrap-anywhere text-xs leading-5 font-normal text-muted-foreground">
                  {uiText("从 {0} 发出", [draftMailbox.address])}
                </span>
              ) : null}
            </label>
            <div className="space-y-2">
              {addressFields.map(
                (field) =>
                  (field === "to" || showCopies) && (
                    <div key={field}>
                      <div className="flex items-center justify-between gap-2">
                        <label htmlFor={`mini-${field}`} className="text-sm font-medium">
                          {uiText(addressLabels[field])}
                        </label>
                        {field === "to" && !draft.cc && !draft.bcc && (
                          <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            className="text-brand-strong"
                            disabled={sending}
                            aria-expanded={showCopies}
                            onClick={() => setShowCopies((value) => !value)}
                          >
                            {uiText(showCopies ? "收起抄送 / 密送" : "抄送 / 密送")}
                          </Button>
                        )}
                      </div>
                      <Input
                        id={`mini-${field}`}
                        name={field}
                        className="mt-1.5 h-11 px-2.5 text-base text-foreground"
                        value={draft[field]}
                        disabled={sending}
                        aria-invalid={recipients.invalid === field}
                        aria-describedby={recipients.problem ? "mini-recipient-problem" : undefined}
                        onChange={(event) => {
                          const value = event.currentTarget.value
                          setDraft((current) => ({ ...current, [field]: value }))
                        }}
                        onPaste={(event) => {
                          if (event.defaultPrevented || sending) return
                          const input = event.currentTarget
                          const text = event.clipboardData.getData("text/plain")
                          const start = input.selectionStart ?? input.value.length
                          const end = input.selectionEnd ?? start
                          const addresses = normalizeRecipientPaste(
                            text,
                            input.value.slice(0, start),
                            input.value.slice(end)
                          )
                          if (addresses === text) return
                          event.preventDefault()
                          if (!addresses) return
                          input.setRangeText(addresses, start, end, "end")
                          const value = input.value
                          setDraft((current) => ({ ...current, [field]: value }))
                        }}
                        inputMode="email"
                        autoComplete={field === "to" ? "email" : "off"}
                        autoCapitalize="none"
                        spellCheck={false}
                        placeholder="name@example.com"
                      />
                    </div>
                  )
              )}
              {recipients.problem && (
                <p
                  role="status"
                  id="mini-recipient-problem"
                  className="text-sm leading-6 text-destructive"
                >
                  {recipients.problem}
                </p>
              )}
            </div>
            <label className="block text-sm font-medium text-foreground transition-colors focus-within:text-brand-strong">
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
            <label className="block text-sm font-medium text-foreground transition-colors focus-within:text-brand-strong">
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
            <InlineDiscard
              open={confirmDiscard}
              onOpenChange={setConfirmDiscard}
              title="放弃这封邮件？"
              description="返回列表后，当前填写的内容将丢失。"
              cancelText="继续编辑"
              confirmText="放弃编辑"
              destructive
              onConfirm={returnToList}
            />
          }
        >
          <DiscardDialog
            open={confirmDiscard}
            onOpenChange={setConfirmDiscard}
            title="放弃这封邮件？"
            description="返回列表后，当前填写的内容将丢失。"
            cancelText="继续编辑"
            confirmText="放弃编辑"
            destructive
            onConfirm={returnToList}
          />
        </Suspense>
      ) : null}

      {view.kind === "list" && sendableMailboxes.length > 0 ? (
        <div className="shrink-0 border-t border-border/60 bg-background/95 px-3 pt-2.5 pb-[calc(0.75rem+max(env(safe-area-inset-bottom),var(--tg-safe-area-inset-bottom,0px)))] backdrop-blur">
          <Button
            type="button"
            className="h-auto min-h-11 w-full wrap-anywhere whitespace-normal text-base"
            onClick={() => startCompose()}
          >
            <PencilLine className="size-4" /> {uiText("写信")}
          </Button>
        </div>
      ) : null}

      {view.kind === "compose" ? (
        <div className="shrink-0 border-t border-border/60 bg-background/95 px-3 pt-2.5 pb-[calc(0.75rem+max(env(safe-area-inset-bottom),var(--tg-safe-area-inset-bottom,0px)))] backdrop-blur">
          <Button
            type="button"
            className="h-auto min-h-11 w-full wrap-anywhere whitespace-normal text-base"
            disabled={sending || confirmDiscard || !recipients.ready || !draftMailbox}
            onClick={() => void sendDraft()}
          >
            {sending ? (
              <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />
            ) : (
              <Send className="size-4" />
            )}{" "}
            {uiText(sending ? "发送中…" : "发送")}
          </Button>
        </div>
      ) : null}
    </div>
  )
}
