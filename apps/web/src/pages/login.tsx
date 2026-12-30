import { authApi } from "@/lib/auth-api"
import { StartupReady } from "@/components/route-startup"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Link, Navigate, useLocation, useSearchParams } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowRight, KeyRound, Link2, LockKeyhole } from "lucide-react"
import { credentialMutationOptions, useAuthSubmission } from "@/lib/auth-session"
import { displaySiteTitle } from "@/lib/constants"
import { safeInternalRedirectPath } from "@/lib/safe-redirect"
import { useRetryAfter } from "@/hooks/use-retry-after"
import { useMe } from "@/hooks/use-me"
import { AuthShell, AuthSpinner } from "@/components/auth-shell"
import { TurnstileBox } from "@/components/turnstile-box"
import { PasswordInput } from "@/components/ui/password-input"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { OneTimeCodeInput } from "@/components/ui/one-time-code-input"
import { Label } from "@/components/ui/label"
import { toast } from "@/hooks/use-toast"

export function LoginPage() {
  useUiLanguage()

  const me = useMe({ refetchOnMount: "always" })
  const qc = useQueryClient()
  const location = useLocation()
  const [params, setParams] = useSearchParams()
  const publicSettings = useQuery({
    queryKey: ["public-settings"],
    queryFn: authApi.publicSettings,
  })
  const [turnstileToken, setTurnstileToken] = React.useState("")
  // Turnstile token 是一次性的：密码错/请求失败后旧 token 已被消费，必须换一个新的
  // widget，否则用户看到「验证成功」，但下一次提交必然带失效 token 被人机验证拒绝。
  const [turnstileResetKey, setTurnstileResetKey] = React.useState(0)
  const { remaining, waitForRetry, resetWait } = useRetryAfter()
  const emailRef = React.useRef<HTMLInputElement>(null)
  const codeRef = React.useRef<HTMLInputElement>(null)
  const [challengeToken, setChallengeToken] = React.useState("")
  const { pending, beginSubmission, finishSubmission, completeSubmission, destination } =
    useAuthSubmission()
  const completeLogin = () => {
    // 此时验证码已经消费。交给目标页的 AuthGuard 校验 /me，失败时只重试身份查询。
    completeSubmission(qc, returnTo)
  }
  const login = useMutation({
    ...credentialMutationOptions,
    mutationFn: (form: FormData) =>
      challengeToken
        ? authApi.login({ challengeToken, twoFactorCode: String(form.get("twoFactorCode") || "") })
        : authApi.login({
            email: String(form.get("email") || ""),
            password: String(form.get("password") || ""),
            turnstileToken,
          }),
    onSuccess: (data) => {
      if (data.twoFactorRequired && data.challengeToken) {
        setChallengeToken(data.challengeToken)
        toast({ title: uiText("请输入双因素验证码") })
        return
      }
      completeLogin()
    },
    onError: (e) => {
      // token 已被后端消费/拒绝；换一个 widget，清掉旧 token，下一次提交才可能过。
      if (publicSettings.data?.turnstileEnabled) {
        setTurnstileToken("")
        setTurnstileResetKey((key) => key + 1)
      }
      toast({ title: uiText("登录失败"), description: errorMessage(e), variant: "destructive" })
    },
  })
  const linuxDoTwoFactorRequired = params.get("linuxdo") === "2fa"
  const linuxDoTwoFactor = useMutation({
    ...credentialMutationOptions,
    mutationFn: (form: FormData) =>
      authApi.linuxDoTwoFactor(String(form.get("twoFactorCode") || "")),
    onSuccess: completeLogin,
    onError: (e) =>
      toast({ title: uiText("验证失败"), description: errorMessage(e), variant: "destructive" }),
  })
  React.useEffect(() => {
    const result = params.get("linuxdo")
    if (!result || result === "2fa") return
    const messages: Record<string, string> = {
      cancelled: "已取消 Linux.do 授权",
      state: "授权状态无效或已过期，请重新登录",
      code: "Linux.do 未返回授权码",
      upstream: "无法验证 Linux.do 账号，请稍后重试",
      configuration: "Linux.do SSO 配置已变更或当前不可用",
      ineligible: "该 Linux.do 账号未激活或已被禁言",
      disabled: "对应的本站账号已停用",
      unbound: "该 Linux.do 账号尚未绑定，请先使用本站账号登录后绑定",
      session: "登录会话创建失败，请稍后重试",
      lookup: "无法查询 Linux.do 绑定，请稍后重试",
      registration: "无法开始账号注册，请稍后重试",
    }
    const message = Object.prototype.hasOwnProperty.call(messages, result) ? messages[result] : ""
    toast({
      title: uiText("Linux.do 登录失败"),
      description: uiText(message || "Linux.do 登录未完成"),
      variant: "destructive",
    })
    setParams({}, { replace: true, state: location.state })
  }, [params, setParams, location.state])
  const requestedPath = typeof location.state?.from === "string" ? location.state.from : ""
  const returnTo = safeInternalRedirectPath(requestedPath, window.location.origin) ?? "/"
  const turnstileRequired = !!publicSettings.data?.turnstileEnabled
  // 同样不能相信 hydrate 回来的 me：等挂载后的校验完成再跳转。
  if (destination) return <Navigate to={destination} replace />
  if (!me.isError && me.data?.user && me.isFetchedAfterMount)
    return <Navigate to={returnTo} replace />
  const verifying = !!challengeToken || linuxDoTwoFactorRequired
  const submitting = pending || login.isPending || linuxDoTwoFactor.isPending
  // 设置尚在加载时仍可填写账号密码，等验证码开关明确后再提交。加载失败时保留
  // 旧站点的密码登录入口，服务端仍负责校验 Turnstile。已有双因素挑战无需等待。
  const loadingSettings =
    !verifying &&
    !publicSettings.data &&
    publicSettings.isFetching &&
    publicSettings.failureCount === 0
  const submitDisabled = submitting || remaining > 0 || loadingSettings
  function leaveChallenge() {
    resetWait()
    setChallengeToken("")
    if (linuxDoTwoFactorRequired) setParams({}, { replace: true, state: location.state })
  }
  function submitLabel() {
    if (loadingSettings) return uiText("正在加载登录设置…")
    if (remaining > 0) return uiText("{0} 秒后可重试", [remaining])
    if (submitting) return uiText("登录中...")
    return verifying ? uiText("验证登录") : uiText("登录")
  }
  return (
    <AuthShell
      siteTitle={displaySiteTitle(publicSettings.data?.siteTitle)}
      icon={verifying ? <KeyRound className="h-4 w-4" /> : <LockKeyhole className="h-4 w-4" />}
      heading={verifying ? uiText("双因素验证") : uiText("账号登录")}
      footer={
        !verifying && (
          <>
            <span>{uiText("没有账号？")}</span>
            <Link
              to="/register"
              state={{ from: returnTo }}
              className="rounded-sm font-medium text-brand-strong underline decoration-brand/40 underline-offset-4 transition-colors hover:decoration-current focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-ring"
            >
              {uiText("注册账号")}
            </Link>
          </>
        )
      }
    >
      <StartupReady
        waiting={
          (!me.isUnauthorized && !me.isError && !me.isFetchedAfterMount && !me.isPaused) ||
          loadingSettings
        }
      />
      <form
        className="space-y-4"
        // 关闭浏览器原生校验：其提示跟随浏览器 locale，改在提交时用 uiText 校验。
        noValidate
        onSubmit={async (e) => {
          e.preventDefault()
          if (submitDisabled) return
          const values = new FormData(e.currentTarget)
          if (verifying) {
            if (!/^\d{6}$/.test(String(values.get("twoFactorCode") || "").trim())) {
              toast({ title: uiText("请输入 6 位双因素验证码"), variant: "destructive" })
              return
            }
          } else if (
            !String(values.get("email") || "").trim() ||
            !String(values.get("password") || "")
          ) {
            toast({ title: uiText("请输入邮箱和密码"), variant: "destructive" })
            return
          } else if (!/^[^\s@]+@[^\s@]+$/.test(String(values.get("email") || "").trim())) {
            // noValidate 关掉了原生校验；格式明显不对时不发请求，省一次限流与 Turnstile token。
            toast({ title: uiText("邮箱格式不正确"), variant: "destructive" })
            return
          }
          if (!verifying && turnstileRequired && !turnstileToken) {
            toast({ title: uiText("请先完成人机验证"), variant: "destructive" })
            return
          }
          if (!beginSubmission()) return
          const mutation = linuxDoTwoFactorRequired ? linuxDoTwoFactor : login
          try {
            await mutation.mutateAsync(values)
          } catch (error) {
            // 错误提示由 mutation 负责。离开表单后不再改焦点或路由。
            if (!verifying) {
              if (emailRef.current?.value === values.get("email")) waitForRetry(error)
              return
            }
            if (!codeRef.current) return
            // 普通验证码错误也返回 401。仅在后端明确作废挑战时回到第一步。
            if (
              error instanceof ApiError &&
              error.status === 401 &&
              (error.message === "验证已过期，请重新登录" ||
                error.message === "验证码错误次数过多，请重新登录")
            ) {
              leaveChallenge()
              return
            }
            waitForRetry(error)
            codeRef.current.focus()
            codeRef.current.select()
          } finally {
            mutation.reset()
            finishSubmission()
          }
        }}
      >
        {!challengeToken && !linuxDoTwoFactorRequired ? (
          <>
            <div className="space-y-1.5">
              <Label htmlFor="email" className="text-sm font-medium">
                {uiText("邮箱")}
              </Label>
              <Input
                ref={emailRef}
                onChange={resetWait}
                id="email"
                name="email"
                type="email"
                autoComplete="username"
                required
                maxLength={254}
                className="h-11 text-base"
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="password" className="text-sm font-medium">
                {uiText("密码")}
              </Label>
              <PasswordInput
                id="password"
                name="password"
                autoComplete="current-password"
                required
                maxLength={256}
                className="h-11 text-base"
              />
            </div>
          </>
        ) : (
          <div className="space-y-1.5">
            <Label htmlFor="twoFactorCode" className="text-sm font-medium">
              {uiText("双因素验证码")}
            </Label>
            <OneTimeCodeInput
              ref={codeRef}
              autoFocus
              id="twoFactorCode"
              name="twoFactorCode"
              required
              className="h-14 bg-brand-soft/40 text-center font-mono text-2xl font-semibold tracking-[0.35em] tabular-nums md:text-2xl"
            />
          </div>
        )}
        {!verifying && publicSettings.isError && (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-destructive/25 bg-destructive/5 p-3">
            <p role="alert" className="text-sm leading-relaxed text-destructive dark:text-rose-300">
              {uiText("登录设置加载失败，验证码或第三方登录可能不可用")}
            </p>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={publicSettings.isFetching || submitting}
              onClick={() => void publicSettings.refetch()}
            >
              {uiText("重试")}
            </Button>
          </div>
        )}
        {!verifying && turnstileRequired && (
          <TurnstileBox
            key={turnstileResetKey}
            siteKey={publicSettings.data?.turnstileSiteKey || ""}
            onToken={setTurnstileToken}
          />
        )}
        <Button
          className="group min-h-11 h-auto w-full whitespace-normal bg-brand-strong text-base font-semibold tabular-nums text-background hover:bg-brand-strong/90 active:bg-brand-strong/90 disabled:opacity-75"
          disabled={submitDisabled}
        >
          {(loadingSettings || submitting) && <AuthSpinner />}
          {submitLabel()}
          {!submitDisabled && (
            <ArrowRight
              aria-hidden="true"
              className="transition-transform motion-safe:group-hover:translate-x-0.5 motion-safe:group-focus-visible:translate-x-0.5"
            />
          )}
        </Button>
        {verifying && (
          <Button
            type="button"
            variant="ghost"
            className="w-full"
            disabled={submitting}
            onClick={() => {
              if (submitting) return
              leaveChallenge()
            }}
          >
            {uiText("返回登录")}
          </Button>
        )}
      </form>
      {!challengeToken && !linuxDoTwoFactorRequired && publicSettings.data?.linuxDoSSOEnabled && (
        <>
          <div className="my-5 flex items-center gap-3 text-xs text-muted-foreground">
            <div className="h-px flex-1 bg-border" />
            <span>{uiText("或")}</span>
            <div className="h-px flex-1 bg-border" />
          </div>
          <Button
            type="button"
            variant="outline"
            className="h-11 w-full text-base"
            disabled={submitting}
            onClick={() => window.location.assign("/api/auth/linuxdo/start")}
          >
            <Link2 aria-hidden="true" className="text-brand-strong" />
            {uiText("使用 Linux.do 登录")}
          </Button>
        </>
      )}
    </AuthShell>
  )
}
