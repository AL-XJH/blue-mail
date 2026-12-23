import { errorMessage } from "@/lib/ui-errors"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Link, Navigate, useNavigate, useSearchParams } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, ArrowRight, UserPlus } from "lucide-react"
import { api } from "@/lib/api"
import type { PublicDomain } from "@/lib/api"
import { useMe } from "@/hooks/use-me"
import { startAuthSession } from "@/lib/auth-session"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"
import { AuthShell } from "@/components/auth-shell"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { useToast } from "@/hooks/use-toast"
import { PasswordInput } from "@/components/ui/password-input"
import { TurnstileBox } from "@/components/turnstile-box"
import { validatePasswordConfirm } from "@/lib/validation"

// 本地校验失败时请求还没发出去，Turnstile token 没有被消费，不能触发重置。
class RegisterValidationError extends Error {}

// 与后端邮箱前缀规则一致：字母、数字及 . _ % -，不能以点开头或结尾、不能连续点。
const LOCAL_PART_PATTERN = /^[A-Za-z0-9_%-]+(\.[A-Za-z0-9_%-]+)*$/

function validateLocalPart(localPart: string) {
  if (!LOCAL_PART_PATTERN.test(localPart))
    throw new RegisterValidationError(
      uiText("邮箱前缀只能包含字母、数字以及 . _ % - ，且不能以点开头或结尾")
    )
}

export function RegisterPage() {
  useUiLanguage()

  const me = useMe()
  const qc = useQueryClient()
  const navigate = useNavigate()
  const [params] = useSearchParams()
  const { toast } = useToast()
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  const linuxDoRegistration = params.get("linuxdo") === "complete"
  const pendingLinuxDo = useQuery({
    queryKey: ["linuxdo-pending-registration"],
    queryFn: api.linuxDoPendingRegistration,
    enabled: linuxDoRegistration,
    retry: false,
  })
  const [turnstileToken, setTurnstileToken] = React.useState("")
  // Turnstile token 是一次性的：注册被 4xx 拒绝后旧 token 已被后端消费，必须
  // 换一个 widget，否则用户改完前缀再点只会看到「人机验证失败」，刷新才好。
  const [turnstileResetKey, setTurnstileResetKey] = React.useState(0)
  const [domainId, setDomainId] = React.useState("")
  const domains: PublicDomain[] = React.useMemo(
    () =>
      linuxDoRegistration
        ? pendingLinuxDo.data?.domains || []
        : publicSettings.data?.mailboxDomains || [],
    [linuxDoRegistration, pendingLinuxDo.data?.domains, publicSettings.data?.mailboxDomains]
  )
  const selectedDomain = domains.find((d) => d.id === domainId)
  const firstDomainId = domains[0]?.id || ""
  // 有可用域名时默认选中第一个：否则 Radix 渲染的隐藏必填下拉会让表单提交
  // 被浏览器静默拦下，用户点「注册」没有任何反应。
  // 域名被停用/删除或后台刷新后，已选中的旧值也要回落到当前第一个可用域名，
  // 否则 selectedDomain 为空，提交会落进「请选择邮箱域名」兜底。
  React.useEffect(() => {
    if (!firstDomainId) {
      if (domainId) setDomainId("")
      return
    }
    if (!domains.some((d) => d.id === domainId)) setDomainId(firstDomainId)
  }, [domainId, domains, firstDomainId])

  const turnstileRequired = !!publicSettings.data?.turnstileEnabled
  const inviteCodeRequired =
    !linuxDoRegistration &&
    !!publicSettings.data?.inviteRegistrationEnabled &&
    !publicSettings.data.openRegistration
  // isPending 要等重新渲染才生效，连点时第二次 submit 仍会触发；用同步 ref 锁防重复注册。
  const submittingRef = React.useRef(false)
  // 注册成功后 fetchQuery(["me"]) 会触发重渲染，下方 Navigate to="/" 会抢在 navigate("/profile") 前生效。
  const justRegisteredRef = React.useRef(false)
  // 输入框靠 maxLength 截断，达到上限时明确提示，避免用户以为整串都提交了。
  const LOCAL_PART_MAX_LENGTH = 64
  const [localPartAtLimit, setLocalPartAtLimit] = React.useState(false)
  const register = useMutation({
    mutationFn: (form: FormData) => {
      const password = String(form.get("password") || "")
      const confirmPassword = String(form.get("confirmPassword") || "")
      // 按表单从上到下的顺序校验：密码放在邮箱前缀、域名、邀请码之后。
      const checkPassword = () => {
        if (password.length < 10)
          throw new RegisterValidationError(uiText("密码至少需要 10 个字符"))
        // 与后端规则一致，避免白白消耗一次 Turnstile token 和限流额度。
        if (/^\d+$/.test(password)) throw new RegisterValidationError(uiText("密码不能全部是数字"))
        try {
          validatePasswordConfirm(password, confirmPassword, uiText("两次输入的密码不一致"))
        } catch (e) {
          throw new RegisterValidationError(e instanceof Error ? e.message : String(e))
        }
      }

      if (linuxDoRegistration) {
        const localPart = String(form.get("localPart") || "").trim()
        if (!domainId || !selectedDomain || !localPart)
          throw new RegisterValidationError(uiText("请选择邮箱域名并填写邮箱前缀"))
        validateLocalPart(localPart)
        checkPassword()
        return api.linuxDoRegister({
          domainId,
          localPart,
          displayName: String(form.get("displayName") || ""),
          password,
          turnstileToken,
        })
      }

      if (domainId && selectedDomain) {
        const localPart = String(form.get("localPart") || "").trim()
        if (!localPart) throw new RegisterValidationError(uiText("请输入邮箱前缀"))
        validateLocalPart(localPart)
        if (inviteCodeRequired && !String(form.get("inviteCode") || "").trim())
          throw new RegisterValidationError(uiText("请输入邀请码"))
        checkPassword()
        return api.register({
          email: `${localPart}@${selectedDomain.name}`,
          displayName: String(form.get("displayName") || ""),
          password,
          turnstileToken,
          domainId,
          localPart,
          inviteCode: String(form.get("inviteCode") || ""),
        })
      }

      // Fallback: no domains available, use email directly
      if (domains.length > 0) throw new RegisterValidationError(uiText("请选择邮箱域名"))
      if (!String(form.get("email") || "").trim())
        throw new RegisterValidationError(uiText("请输入邮箱"))
      if (inviteCodeRequired && !String(form.get("inviteCode") || "").trim())
        throw new RegisterValidationError(uiText("请输入邀请码"))
      checkPassword()
      return api.register({
        email: String(form.get("email") || ""),
        displayName: String(form.get("displayName") || ""),
        password,
        turnstileToken,
        inviteCode: String(form.get("inviteCode") || ""),
      })
    },
    onSuccess: async () => {
      justRegisteredRef.current = true
      startAuthSession(qc)
      // #22：账号已创建，/me 瞬时失败不能落到 onError 报「注册失败」。
      await qc
        .fetchQuery({ queryKey: ["me"], queryFn: api.me, staleTime: 0 })
        .catch(() => undefined)
      toast({ title: uiText(linuxDoRegistration ? "Linux.do 账号注册成功" : "注册成功") })
      navigate("/profile", { replace: true })
    },
    onError: (e) => {
      // token 已被后端消费；换 widget + 清 token，改完前缀才能重试。
      if (turnstileRequired && !(e instanceof RegisterValidationError)) {
        setTurnstileToken("")
        setTurnstileResetKey((key) => key + 1)
      }
      toast({
        title: uiText(e instanceof RegisterValidationError ? "请检查输入" : "注册失败"),
        description: errorMessage(e),
        variant: "destructive",
      })
    },
  })
  if (!justRegisteredRef.current && !me.isError && me.data?.user && me.isFetchedAfterMount)
    return <Navigate to="/" replace />
  const registrationClosed =
    publicSettings.isSuccess &&
    !publicSettings.data.openRegistration &&
    !publicSettings.data.inviteRegistrationEnabled
  return (
    <AuthShell
      siteTitle={publicSettings.data?.siteTitle || DEFAULT_SITE_TITLE}
      icon={<UserPlus className="h-4 w-4" />}
      heading={linuxDoRegistration ? uiText("补全 Linux.do 注册信息") : uiText("注册账号")}
      footer={
        !linuxDoRegistration &&
        !registrationClosed && (
          <>
            <span>{uiText("已有账号？")}</span>
            <Link
              to="/login"
              className="font-medium text-foreground underline decoration-border underline-offset-4 transition-colors hover:decoration-foreground"
            >
              {uiText("返回登录")}
            </Link>
          </>
        )
      }
    >
      {linuxDoRegistration && pendingLinuxDo.isLoading ? (
        <div className="rounded-lg bg-muted/40 px-4 py-3 text-center text-sm text-muted-foreground">
          {uiText("正在加载已验证的 Linux.do 账号...")}
        </div>
      ) : linuxDoRegistration && pendingLinuxDo.isError ? (
        <div className="space-y-5">
          <div className="rounded-lg bg-muted/40 px-4 py-3 text-center text-sm text-muted-foreground">
            {uiText(errorMessage(pendingLinuxDo.error))}
          </div>
          <Button type="button" variant="outline" className="h-11 w-full text-base" asChild>
            <Link to="/login">
              <ArrowLeft className="h-4 w-4" />
              {uiText("重新登录")}
            </Link>
          </Button>
        </div>
      ) : linuxDoRegistration && pendingLinuxDo.isSuccess && domains.length === 0 ? (
        <div className="space-y-5">
          <div className="rounded-lg bg-muted/40 px-4 py-3 text-center text-sm text-muted-foreground">
            {uiText("当前没有可用于注册的邮箱域名")}
          </div>
          <Button type="button" variant="outline" className="h-11 w-full text-base" asChild>
            <Link to="/login">
              <ArrowLeft className="h-4 w-4" />
              {uiText("返回登录")}
            </Link>
          </Button>
        </div>
      ) : !linuxDoRegistration && registrationClosed ? (
        <div className="space-y-4">
          <div className="rounded-lg bg-muted/40 px-4 py-3 text-center text-sm text-muted-foreground">
            {uiText("当前未开放注册")}
          </div>
          <Button type="button" variant="outline" className="h-11 w-full text-base" asChild>
            <Link to="/login">
              <ArrowLeft className="h-4 w-4" />
              {uiText("返回登录")}
            </Link>
          </Button>
        </div>
      ) : (
        <form
          className="space-y-4"
          // 关闭浏览器原生校验：其提示跟随浏览器 locale，改在提交时用 uiText 校验。
          noValidate
          onSubmit={(e) => {
            e.preventDefault()
            if (turnstileRequired && !turnstileToken) {
              toast({ title: uiText("请先完成人机验证"), variant: "destructive" })
              return
            }
            if (submittingRef.current || register.isPending) return
            submittingRef.current = true
            register.mutate(new FormData(e.currentTarget), {
              onSettled: () => {
                submittingRef.current = false
              },
            })
          }}
        >
          {linuxDoRegistration && pendingLinuxDo.data && (
            <div className="rounded-lg bg-muted/40 px-4 py-3 text-sm text-muted-foreground">
              {uiText("已验证 Linux.do 用户{0}", [" "])}
              <span className="font-medium text-foreground">@{pendingLinuxDo.data.username}</span>
            </div>
          )}
          {domains.length > 0 ? (
            <div className="space-y-2">
              <Label htmlFor="localPart" className="text-sm font-medium">
                {uiText("邮箱地址")}
              </Label>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-[minmax(0,1fr)_150px]">
                <Input
                  id="localPart"
                  name="localPart"
                  className="h-11 text-base"
                  placeholder={uiText("邮箱前缀")}
                  maxLength={LOCAL_PART_MAX_LENGTH}
                  aria-describedby={localPartAtLimit ? "localPart-limit" : undefined}
                  onChange={(event) =>
                    setLocalPartAtLimit(event.currentTarget.value.length >= LOCAL_PART_MAX_LENGTH)
                  }
                  required
                />
                <Select value={domainId} onValueChange={setDomainId} required>
                  <SelectTrigger className="h-11" aria-label={uiText("邮箱域名")}>
                    <SelectValue placeholder={uiText("选择域名")} />
                  </SelectTrigger>
                  <SelectContent>
                    {domains.map((d) => (
                      <SelectItem key={d.id} value={d.id}>
                        {d.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              {localPartAtLimit ? (
                <p
                  id="localPart-limit"
                  aria-live="polite"
                  className="text-xs text-muted-foreground"
                >
                  {uiText("邮箱前缀最多 {0} 个字符，超出部分不会保存", [LOCAL_PART_MAX_LENGTH])}
                </p>
              ) : null}
            </div>
          ) : (
            <div className="space-y-2">
              <Label htmlFor="email" className="text-sm font-medium">
                {uiText("邮箱")}
              </Label>
              <Input
                id="email"
                name="email"
                type="email"
                autoComplete="username"
                maxLength={254}
                required
                className="h-11 text-base"
              />
            </div>
          )}
          <div className="space-y-2">
            <Label htmlFor="displayName" className="text-sm font-medium">
              {uiText("显示名称")}
            </Label>
            <Input
              id="displayName"
              name="displayName"
              autoComplete="name"
              maxLength={80}
              defaultValue={linuxDoRegistration ? pendingLinuxDo.data?.displayName : ""}
              className="h-11 text-base"
            />
          </div>
          {!linuxDoRegistration &&
            publicSettings.data?.inviteRegistrationEnabled &&
            !publicSettings.data.openRegistration && (
              <div className="space-y-2">
                <Label htmlFor="inviteCode" className="text-sm font-medium">
                  {uiText("邀请码")}
                </Label>
                <Input
                  id="inviteCode"
                  name="inviteCode"
                  autoComplete="off"
                  required
                  className="h-11 font-mono text-base uppercase"
                  placeholder={uiText("请输入邀请码")}
                />
              </div>
            )}
          <div className="space-y-2">
            <Label htmlFor="password" className="text-sm font-medium">
              {uiText("密码")}
            </Label>
            <PasswordInput
              id="password"
              name="password"
              autoComplete="new-password"
              minLength={10}
              maxLength={256}
              required
              className="h-11 text-base"
            />
          </div>
          <div className="space-y-2">
            <Label htmlFor="confirmPassword" className="text-sm font-medium">
              {uiText("确认密码")}
            </Label>
            <PasswordInput
              id="confirmPassword"
              name="confirmPassword"
              autoComplete="new-password"
              minLength={10}
              maxLength={256}
              required
              className="h-11 text-base"
            />
          </div>
          {turnstileRequired && (
            <TurnstileBox
              key={turnstileResetKey}
              siteKey={publicSettings.data?.turnstileSiteKey || ""}
              onToken={setTurnstileToken}
            />
          )}
          <Button
            className="mt-1 h-11 w-full text-base"
            disabled={
              register.isPending ||
              publicSettings.isLoading ||
              (linuxDoRegistration && pendingLinuxDo.isLoading)
            }
          >
            {register.isPending
              ? uiText("注册中...")
              : linuxDoRegistration
                ? uiText("完成注册")
                : uiText("注册")}
            {!register.isPending && <ArrowRight className="h-4 w-4" />}
          </Button>
        </form>
      )}
    </AuthShell>
  )
}
