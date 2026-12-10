import * as React from "react"

const TURNSTILE_SCRIPT_URL = "https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit"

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
  // 调用方几乎都传内联箭头函数，把 onToken 放进依赖数组会让每次父组件渲染都
  // 销毁并重建控件（已通过的 token 被清空、验证码反复闪烁）。用 ref 读最新回调。
  const onTokenRef = React.useRef(onToken)
  onTokenRef.current = onToken
  React.useEffect(() => {
    if (!siteKey || !ref.current) return
    let cancelled = false
    let widgetId = ""
    let script: HTMLScriptElement | null = null
    let timer = 0

    function stopWaiting() {
      if (timer) {
        window.clearTimeout(timer)
        timer = 0
      }
      if (script) {
        script.removeEventListener("load", render)
        script.removeEventListener("error", handleScriptError)
      }
    }

    function render() {
      if (cancelled || !ref.current || !window.turnstile) return
      stopWaiting()
      ref.current.innerHTML = ""
      widgetId = window.turnstile.render(ref.current, {
        sitekey: siteKey,
        size: "flexible",
        callback: (token: string) => onTokenRef.current(token),
        "expired-callback": () => onTokenRef.current(""),
        "error-callback": () => onTokenRef.current(""),
      })
    }
    // 脚本加载失败或被网络拦住时，以前只挂了 load —— 既不会重试也不会告诉
    // 调用方「验证码起不来」。用户看到的是一个永远空着的框。
    function fail() {
      if (cancelled || window.turnstile) return
      onTokenRef.current("")
    }

    function handleScriptError() {
      if (cancelled || window.turnstile) return
      // 失败的 <script> 留着会让下次挂载继续等一个不会来的 load。
      script?.remove()
      stopWaiting()
      fail()
    }

    function handleTimeout() {
      if (cancelled || window.turnstile) return
      // 超时后移除挂起的 <script>，否则下次挂载只会重新等待同一个不会触发的 load。
      script?.remove()
      stopWaiting()
      fail()
    }

    if (window.turnstile) {
      render()
    } else {
      const existing = document.querySelector<HTMLScriptElement>(
        `script[src="${TURNSTILE_SCRIPT_URL}"]`
      )
      if (existing) {
        script = existing
      } else {
        script = document.createElement("script")
        script.src = TURNSTILE_SCRIPT_URL
        script.async = true
        script.defer = true
        document.head.appendChild(script)
      }
      script.addEventListener("load", render, { once: true })
      script.addEventListener("error", handleScriptError, { once: true })
      timer = window.setTimeout(handleTimeout, 15000)
    }
    return () => {
      cancelled = true
      stopWaiting()
      onTokenRef.current("")
      if (widgetId && window.turnstile) window.turnstile.remove(widgetId)
    }
  }, [siteKey])
  return (
    <div className="w-full">
      <div ref={ref} className="w-full" />
    </div>
  )
}
