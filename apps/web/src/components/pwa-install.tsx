import * as React from "react"
import { X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { observeResume } from "@/lib/observe-resume"

type InstallEvent = Event & {
  prompt: () => Promise<void>
  userChoice: Promise<{ outcome: "accepted" | "dismissed" }>
}

type InstallDialog = { replacement: InstallEvent | null }

const remindAfterKey = "blue-mail:pwa-remind-after"
const week = 7 * 24 * 60 * 60 * 1000

function activeReminder(current = 0) {
  let next = current
  try {
    const stored = Number(window.localStorage.getItem(remindAfterKey))
    if (Number.isFinite(stored) && stored > next) next = stored
  } catch {
    // 存储不可用时保留本页设置的截止时间。
  }
  return next > Date.now() ? next : 0
}

export function PwaInstall({ online }: { online: boolean }) {
  const [offer, setOffer] = React.useState<InstallEvent | "ios" | "error" | null>(null)
  const closed = React.useRef(false)
  const prompting = React.useRef<InstallDialog | null>(null)
  const [until, setUntil] = React.useState(activeReminder)

  // 暂停只隐藏入口。未使用的邀请留到期满，仍需用户亲自点击。
  React.useEffect(() => {
    if (!until) return
    let timer: number
    function expire() {
      const remaining = until - Date.now()
      if (remaining > 0) timer = window.setTimeout(expire, Math.min(remaining, week))
      else setUntil(activeReminder)
    }
    expire()
    return () => window.clearTimeout(timer)
  }, [until])

  function close() {
    closed.current = true
    prompting.current = null
    setOffer(null)
  }

  function dismiss() {
    const next = Date.now() + week
    setUntil(next)
    if (offer === "error") setOffer(null)
    try {
      window.localStorage.setItem(remindAfterKey, String(next))
    } catch {
      // 禁用存储时仍在当前页面生效。
    }
  }

  React.useLayoutEffect(() => {
    const display = window.matchMedia?.("(display-mode: standalone)")
    const navigator = window.navigator as Navigator & { standalone?: boolean }
    if (display?.matches || navigator.standalone) return
    // iOS Safari 不派发 beforeinstallprompt，只在浏览器中给出手动入口。
    if (navigator.standalone === false && navigator.userAgent.includes("Safari")) setOffer("ios")
    function receive(event: Event) {
      const invitation = event as InstallEvent
      if (typeof invitation.prompt !== "function") return
      // 暂停提醒期间仍需拦截浏览器默认提示。
      event.preventDefault()
      if (closed.current) return
      refresh()
      // 旧弹窗失败前浏览器可能已派发新事件。保留最后一次，仍需用户重新点击。
      if (prompting.current) prompting.current.replacement = invitation
      else setOffer(invitation)
    }
    function refresh() {
      if (display?.matches || navigator.standalone) close()
      else setUntil(activeReminder)
    }
    function storageChanged(event: StorageEvent) {
      if (event.key === remindAfterKey) refresh()
    }
    window.addEventListener("beforeinstallprompt", receive)
    window.addEventListener("appinstalled", close)
    window.addEventListener("storage", storageChanged)
    const stopObserving = observeResume(refresh)
    display?.addEventListener?.("change", refresh)
    return () => {
      prompting.current = null
      window.removeEventListener("beforeinstallprompt", receive)
      window.removeEventListener("appinstalled", close)
      window.removeEventListener("storage", storageChanged)
      stopObserving()
      display?.removeEventListener?.("change", refresh)
    }
  }, [])

  async function install(event: InstallEvent) {
    if (closed.current || prompting.current || !window.navigator.onLine) return
    if (activeReminder(until)) return setUntil(activeReminder)
    setOffer(null)
    const dialog: InstallDialog = { replacement: null }
    prompting.current = dialog
    try {
      // 每个事件只能用一次，且 prompt 必须在用户点击的同步调用栈内执行。
      await event.prompt()
      const choice = await event.userChoice
      if (prompting.current !== dialog) return
      if (choice.outcome === "accepted") close()
      else {
        setOffer(dialog.replacement)
        dismiss()
      }
    } catch {
      if (prompting.current === dialog) setOffer(dialog.replacement ?? "error")
    } finally {
      if (prompting.current === dialog) prompting.current = null
    }
  }

  if (!offer || !online || until) return null
  return (
    <section
      aria-label="安装 LapisMail"
      className="fixed inset-x-3 bottom-[max(0.75rem,env(safe-area-inset-bottom))] z-40 mx-auto flex w-fit max-w-[calc(100%-1.5rem)] items-center gap-2 rounded-lg border bg-card p-2 pl-3 text-sm text-card-foreground shadow-[var(--overlay-shadow)]"
    >
      <img src="/pwa-192.png" alt="" width={32} height={32} />
      {offer === "ios" ? (
        <div>
          <p className="font-medium">将 LapisMail 添加到主屏幕</p>
          <p className="text-xs text-muted-foreground">轻点“分享”，再选“添加到主屏幕”</p>
        </div>
      ) : offer === "error" ? (
        <p role="status">无法打开安装窗口，请尝试从浏览器菜单安装。</p>
      ) : (
        <>
          <span className="pr-1 font-medium">安装 LapisMail</span>
          <Button type="button" size="sm" onClick={() => void install(offer)}>
            安装
          </Button>
        </>
      )}
      <Button
        className="size-8"
        type="button"
        variant="ghost"
        size="icon"
        aria-label="暂不提示安装"
        title="7 天内不再提示"
        onClick={dismiss}
      >
        <X aria-hidden="true" />
      </Button>
    </section>
  )
}
