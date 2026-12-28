import { useCallback, useLayoutEffect, useRef, useState } from "react"
import { authSessionGeneration, useAuthSession } from "@/lib/auth-session"
import { safeExternalRedirectUrl } from "@/lib/safe-redirect"
import { errorMessage } from "@/lib/ui-errors"

type Provider = "gmail" | "outlook" | "drive"

export function oauthRedirectUrl(provider: Provider, raw: string) {
  const outlook = provider === "outlook"
  const host = outlook ? "login.microsoftonline.com" : "accounts.google.com"
  const path = outlook ? "/common/oauth2/v2.0/authorize" : "/o/oauth2/v2/auth"
  const target = safeExternalRedirectUrl(raw, [host])
  if (!target) return null
  const url = new URL(target)
  const states = url.searchParams.getAll("state")
  if (url.pathname !== path || url.hash || states.length !== 1 || !states[0].trim()) return null
  return url.href
}

// 授权地址只属于当次打开的表单和目标。关闭或更换配置时，迟到的结果不能导航，
// 也不能解锁随后发起的新请求。
export function useOAuthRedirect(scope: string | null) {
  const { generation } = useAuthSession()
  const active = useRef<AbortController | null>(null)
  const [pending, setPending] = useState(false)
  const cancel = useCallback(() => {
    active.current?.abort()
    active.current = null
    setPending(false)
  }, [])
  useLayoutEffect(() => cancel, [scope, generation, cancel])

  async function start(
    provider: Provider,
    authorize: (signal: AbortSignal) => Promise<string>,
    onError: (message: string) => void
  ) {
    if (!scope || active.current || generation !== authSessionGeneration()) return
    const controller = new AbortController()
    active.current = controller
    setPending(true)
    try {
      const raw = await authorize(controller.signal)
      if (controller.signal.aborted || generation !== authSessionGeneration()) return
      const url = oauthRedirectUrl(provider, raw)
      if (!url) {
        onError(
          provider === "drive"
            ? "Google Drive 授权地址无效，请联系管理员"
            : "授权地址无效，请联系管理员"
        )
        return
      }
      window.location.assign(url)
    } catch (error) {
      if (!controller.signal.aborted && generation === authSessionGeneration())
        onError(errorMessage(error))
    } finally {
      if (active.current === controller) {
        active.current = null
        setPending(false)
      }
    }
  }

  return { pending, start, cancel }
}
