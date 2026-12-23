import { errorMessage } from "@/lib/ui-errors"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Link, Navigate, useLocation, useSearchParams } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowRight, KeyRound, Link2, LockKeyhole } from "lucide-react"
import { api } from "@/lib/api"
import { startAuthSession } from "@/lib/auth-session"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"
import { useMe } from "@/hooks/use-me"
import { AuthShell } from "@/components/auth-shell"
import { TurnstileBox } from "@/components/turnstile-box"
import { PasswordInput } from "@/components/ui/password-input"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { useToast } from "@/hooks/use-toast"

export function LoginPage() {
  useUiLanguage()

  const me = useMe()
  const qc = useQueryClient()
  const { toast } = useToast()
  const location = useLocation()
  const [params, setParams] = useSearchParams()
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  const [turnstileToken, setTurnstileToken] = React.useState("")
  // Turnstile token 是一次性的：密码错/请求失败后旧 token 已被消费，必须换一个新的
  // widget，否则用户看到「验证成功」，但下一次提交必然带失效 token 被人机验证拒绝。
  const [turnstileResetKey, setTurnstileResetKey] = React.useState(0)
  const [challengeToken, setChallengeToken] = React.useState("")
  // 同步锁：isPending 生效前的连点不会重复发登录请求。
  const submittingRef = React.useRef(false)
  const login = useMutation({
    mutationFn: (form: FormData) =>
      challengeToken
        ? api.login({ challengeToken, twoFactorCode: String(form.get("twoFactorCode") || "") })
        : api.login({
            email: String(form.get("email") || ""),
            password: String(form.get("password") || ""),
            turnstileToken,
          }),
    onSuccess: async (data) => {
      if (data.twoFactorRequired && data.challengeToken) {
        setChallengeToken(data.challengeToken)
        toast({ title: uiText("请输入双因素验证码") })
        return
      }
      // 换账号登录：先把上一个人留下的缓存快照和内存数据清掉
      startAuthSession(qc)
      // #60：会话已建立，/me 瞬时失败不应报「登录失败」。
      await qc
        .fetchQuery({ queryKey: ["me"], queryFn: api.me, staleTime: 0 })
        .catch(() => undefined)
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
    mutationFn: (form: FormData) => api.linuxDoTwoFactor(String(form.get("twoFactorCode") || "")),
    onSuccess: async () => {
      setParams({}, { replace: true })
      startAuthSession(qc)
      // #60：会话已建立，/me 瞬时失败不应报「登录失败」。
      await qc
        .fetchQuery({ queryKey: ["me"], queryFn: api.me, staleTime: 0 })
        .catch(() => undefined)
    },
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
    setParams({}, { replace: true })
  }, [params, setParams, toast])
  const requestedPath =
    typeof location.state === "object" && location.state !== null && "from" in location.state
      ? String((location.state as { from?: unknown }).from || "")
      : ""
  const returnTo =
    requestedPath.startsWith("/") && !requestedPath.startsWith("//") ? requestedPath : "/"
  const turnstileRequired = !!publicSettings.data?.turnstileEnabled
  // 同样不能相信 hydrate 回来的 me：等挂载后的校验完成再跳转。
  if (!me.isError && me.data?.user && me.isFetchedAfterMount)
    return <Navigate to={returnTo} replace />
  const verifying = !!challengeToken || linuxDoTwoFactorRequired
  return (
    <AuthShell
      siteTitle={publicSettings.data?.siteTitle || DEFAULT_SITE_TITLE}
      icon={verifying ? <KeyRound className="h-4 w-4" /> : <LockKeyhole className="h-4 w-4" />}
      heading={verifying ? uiText("双因素验证") : uiText("账号登录")}
      footer={
        !verifying && (
          <>
            <span>{uiText("没有账号？")}</span>
            <Link
              to="/register"
              className="font-medium text-foreground underline decoration-border underline-offset-4 transition-colors hover:decoration-foreground"
            >
              {uiText("注册账号")}
            </Link>
          </>
        )
      }
    >
      <form
        className="space-y-4"
        // 关闭浏览器原生校验：其提示跟随浏览器 locale，改在提交时用 uiText 校验。
        noValidate
        onSubmit={(e) => {
          e.preventDefault()
          const values = new FormData(e.currentTarget)
          if (challengeToken || linuxDoTwoFactorRequired) {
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
          if (linuxDoTwoFactorRequired) {
            linuxDoTwoFactor.mutate(new FormData(e.currentTarget))
            return
          }
          if (!challengeToken && turnstileRequired && !turnstileToken) {
            toast({ title: uiText("请先完成人机验证"), variant: "destructive" })
            return
          }
          if (submittingRef.current || login.isPending) return
          submittingRef.current = true
          login.mutate(new FormData(e.currentTarget), {
            onSettled: () => {
              submittingRef.current = false
            },
          })
        }}
      >
        {!challengeToken && !linuxDoTwoFactorRequired ? (
          <>
            <div className="space-y-2">
              <Label htmlFor="email" className="text-sm font-medium">
                {uiText("邮箱")}
              </Label>
              <Input
                id="email"
                name="email"
                type="email"
                autoComplete="username"
                required
                maxLength={254}
                className="h-11 text-base"
              />
            </div>
            <div className="space-y-2">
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
          <div className="space-y-2">
            <Label htmlFor="twoFactorCode" className="text-sm font-medium">
              {uiText("双因素验证码")}
            </Label>
            <Input
              id="twoFactorCode"
              name="twoFactorCode"
              inputMode="numeric"
              autoComplete="one-time-code"
              minLength={6}
              maxLength={6}
              required
              className="h-11 text-center text-lg tracking-[0.35em]"
            />
          </div>
        )}
        {!challengeToken && !linuxDoTwoFactorRequired && turnstileRequired && (
          <TurnstileBox
            key={turnstileResetKey}
            siteKey={publicSettings.data?.turnstileSiteKey || ""}
            onToken={setTurnstileToken}
          />
        )}
        <Button
          className="mt-1 h-11 w-full text-base"
          disabled={login.isPending || linuxDoTwoFactor.isPending}
        >
          {login.isPending || linuxDoTwoFactor.isPending
            ? uiText("登录中...")
            : challengeToken || linuxDoTwoFactorRequired
              ? uiText("验证登录")
              : uiText("登录")}
          {!login.isPending && !linuxDoTwoFactor.isPending && <ArrowRight className="h-4 w-4" />}
        </Button>
        {(challengeToken || linuxDoTwoFactorRequired) && (
          <Button
            type="button"
            variant="ghost"
            className="w-full"
            onClick={() => {
              // #61：LinuxDo 2FA（?linuxdo=2fa）同样需要退出入口。
              setChallengeToken("")
              if (linuxDoTwoFactorRequired) setParams({}, { replace: true })
            }}
          >
            {uiText("返回登录")}
          </Button>
        )}
      </form>
      {!challengeToken && !linuxDoTwoFactorRequired && publicSettings.data?.linuxDoSSOEnabled && (
        <>
          <div className="my-4 flex items-center gap-3 text-xs text-muted-foreground">
            <div className="h-px flex-1 bg-border/60" />
            <span>{uiText("或")}</span>
            <div className="h-px flex-1 bg-border/60" />
          </div>
          <Button
            type="button"
            variant="outline"
            className="h-11 w-full text-base"
            onClick={() => window.location.assign("/api/auth/linuxdo/start")}
          >
            <Link2 className="h-4 w-4" />
            {uiText("使用 Linux.do 登录")}
          </Button>
        </>
      )}
    </AuthShell>
  )
}
