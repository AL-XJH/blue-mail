import * as React from "react"
import { Button } from "@/components/ui/button"
import { uiText } from "@/lib/language"

const TURNSTILE_SCRIPT_URL = "https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit"
const TURNSTILE_SCRIPT_MARKER = "data-blue-mail-turnstile"
let scriptRetry = 0

declare global {
  interface Window {
    turnstile?: {
      render: (
        container: HTMLElement,
        options: {
          sitekey: string
          size?: "normal" | "compact" | "flexible"
          callback: (token: string) => void
          "expired-callback": () => void
          "error-callback": () => void
        }
      ) => string
      remove: (widgetId: string) => void
    }
  }
}

export function TurnstileBox({
  siteKey,
  onToken,
}: {
  siteKey: string
  onToken: (token: string) => void
}) {
  const ref = React.useRef<HTMLDivElement | null>(null)
  const [attempt, setAttempt] = React.useState(0)
  const [failed, setFailed] = React.useState(false)
  // 父组件重渲染时保持同一个控件，同时使用最新的回调。
  const onTokenRef = React.useRef(onToken)
  onTokenRef.current = onToken
  React.useEffect(() => {
    const container = ref.current
    if (!siteKey || !container) return
    setFailed(false)
    let cancelled = false
    let removeWidget: (() => void) | undefined
    let script: HTMLScriptElement | null = null
    let timer: number | undefined

    function stopWaiting() {
      window.clearTimeout(timer)
      script?.removeEventListener("load", render)
      script?.removeEventListener("error", handleScriptError)
    }

    function fail() {
      if (cancelled) return
      onTokenRef.current("")
      setFailed(true)
    }

    function render() {
      if (cancelled || !container) return
      const sdk = window.turnstile
      if (!sdk) {
        handleScriptError()
        return
      }
      stopWaiting()
      try {
        const widgetId = sdk.render(container, {
          sitekey: siteKey,
          size: "flexible",
          callback: (token: string) => {
            if (cancelled) return
            setFailed(false)
            onTokenRef.current(token)
          },
          "expired-callback": () => {
            if (!cancelled) onTokenRef.current("")
          },
          "error-callback": fail,
        })
        removeWidget = () => sdk.remove(widgetId)
      } catch {
        fail()
      }
    }

    function handleScriptError() {
      // 重试需要重新加载脚本，不能继续等待已失败的元素。
      stopWaiting()
      if (script?.isConnected) {
        script.remove()
        scriptRetry += 1
      }
      fail()
    }

    if (window.turnstile) {
      render()
    } else {
      const existing = document.querySelector<HTMLScriptElement>(
        `script[${TURNSTILE_SCRIPT_MARKER}]`
      )
      script = existing ?? document.createElement("script")
      script.addEventListener("load", render, { once: true })
      script.addEventListener("error", handleScriptError, { once: true })
      timer = window.setTimeout(render, 15_000)
      if (!existing) {
        script.setAttribute(TURNSTILE_SCRIPT_MARKER, "")
        // 移除脚本元素未必会取消请求。换一个地址才不会复用仍挂起的请求。
        script.src = scriptRetry
          ? `${TURNSTILE_SCRIPT_URL}&_retry=${scriptRetry}`
          : TURNSTILE_SCRIPT_URL
        script.async = true
        document.head.appendChild(script)
      }
    }
    return () => {
      cancelled = true
      stopWaiting()
      onTokenRef.current("")
      try {
        removeWidget?.()
      } catch {
        // 第三方控件可能已经移除，仍要清理容器以便重试。
      }
      container.replaceChildren()
    }
  }, [siteKey, attempt])
  return (
    <div className="w-full space-y-2">
      <div ref={ref} className="w-full" />
      {!siteKey ? (
        <p role="alert" className="text-sm leading-relaxed text-destructive dark:text-rose-300">
          {uiText("人机验证尚未配置，请联系管理员")}
        </p>
      ) : failed ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-destructive/25 bg-destructive/5 p-3">
          <p role="alert" className="text-sm leading-relaxed text-destructive dark:text-rose-300">
            {uiText("人机验证加载失败，请检查网络后重试")}
          </p>
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => setAttempt((value) => value + 1)}
          >
            {uiText("重新加载验证码")}
          </Button>
        </div>
      ) : null}
    </div>
  )
}
