import { NewPasswordInput } from "@/components/new-password-input"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Link, Navigate, useLocation, useSearchParams } from "react-router-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, ArrowRight, AtSign, LockKeyhole, UserPlus } from "lucide-react"
import { api } from "@/lib/api"
import type { LinuxDoPendingRegistration, PublicDomain } from "@/lib/api"
import { useRetryAfter } from "@/hooks/use-retry-after"
import { useMe } from "@/hooks/use-me"
import { credentialMutationOptions, useAuthSubmission } from "@/lib/auth-session"
import { PENDING_REGISTRATION_KEY } from "@/lib/query-cache"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"
import { AuthShell, AuthSpinner } from "@/components/auth-shell"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { NativeSelect } from "@/components/ui/native-select"
import { toast } from "@/hooks/use-toast"
import { PasswordInput } from "@/components/ui/password-input"
import { TurnstileBox } from "@/components/turnstile-box"
import { newPasswordProblem, validatePasswordConfirm } from "@/lib/validation"

// 本地校验失败时请求还没发出去，Turnstile token 没有被消费，不能触发重置。
class RegisterValidationError extends Error {
  constructor(
    message: string,
    readonly field: string
  ) {
    super(message)
  }
}

// 与后端邮箱前缀规则一致：字母、数字及 . _ % -，不能以点开头或结尾、不能连续点。
const LOCAL_PART_MAX_LENGTH = 64
const LOCAL_PART_PATTERN = /^[A-Za-z0-9_%-]+(\.[A-Za-z0-9_%-]+)*$/

function validateLocalPart(localPart: string) {
  if (localPart.length > LOCAL_PART_MAX_LENGTH)
    throw new RegisterValidationError(
      uiText("邮箱前缀最多 {0} 个字符", [LOCAL_PART_MAX_LENGTH]),
      "localPart"
    )
  if (!LOCAL_PART_PATTERN.test(localPart))
    throw new RegisterValidationError(
      uiText("邮箱前缀只能包含字母、数字以及 . _ % - ，且不能以点开头或结尾"),
      "localPart"
    )
}

function RegistrationLoading({ message }: { message: string }) {
  return (
    <div role="status" aria-busy="true" className="space-y-4">
      <div aria-hidden="true" className="space-y-4">
        {["w-16", "w-20", "w-12", "w-24"].map((width) => (
          <div key={width} className="space-y-1.5">
            <div className={"skeleton-shimmer h-5 rounded-lg bg-muted " + width} />
            <div className="skeleton-shimmer h-11 w-full rounded-lg bg-muted" />
          </div>
        ))}
      </div>
      <p className="flex min-h-11 items-center justify-center gap-2 rounded-lg bg-brand-soft px-3 text-sm font-medium text-brand-strong">
        <AuthSpinner />
        {message}
      </p>
    </div>
  )
}

export function RegisterPage() {
  useUiLanguage()

  const me = useMe({ refetchOnMount: "always" })
  const qc = useQueryClient()
  const [params] = useSearchParams()
  const location = useLocation()
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  const linuxDoRegistration = params.get("linuxdo") === "complete"
  const { pending, beginSubmission, finishSubmission, completeSubmission, destination } =
    useAuthSubmission()
  const pendingLinuxDo = useQuery({
    queryKey: [PENDING_REGISTRATION_KEY],
    queryFn: ({ signal }) => api.linuxDoPendingRegistration(signal),
    staleTime: 0,
    enabled: linuxDoRegistration && !destination,
    gcTime: 0,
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
  // 只在首次加载时默认选中首项。后台刷新可能移除已选域名，不能替用户换地址。
  React.useEffect(() => {
    if (!domainId && firstDomainId) setDomainId(firstDomainId)
  }, [domainId, firstDomainId])

  const turnstileRequired = !!publicSettings.data?.turnstileEnabled
  const inviteCodeRequired =
    !linuxDoRegistration &&
    !!publicSettings.data?.inviteRegistrationEnabled &&
    !publicSettings.data.openRegistration
  const { remaining, waitForRetry } = useRetryAfter()
  const formRef = React.useRef<HTMLFormElement>(null)
  // 保留完整粘贴内容，不能按截短后的前缀注册另一个邮箱。
  const [localPartTooLong, setLocalPartTooLong] = React.useState(false)
  const identity = linuxDoRegistration ? pendingLinuxDo.data : undefined
  const formKey = linuxDoRegistration ? `linuxdo:${identity?.username}` : "register"
  const checkingIdentity = linuxDoRegistration && pendingLinuxDo.fetchStatus !== "idle"
  // Cookie 可能在另一标签页重新授权。换人后不沿用旧的输入、域名选择或验证结果。
  React.useLayoutEffect(() => {
    setDomainId("")
    setLocalPartTooLong(false)
    setTurnstileToken("")
  }, [formKey])
  const register = useMutation({
    ...credentialMutationOptions,
    mutationFn: ({ form, reviewed }: { form: FormData; reviewed?: LinuxDoPendingRegistration }) => {
      if (reviewed || linuxDoRegistration) {
        const current = qc.getQueryState([PENDING_REGISTRATION_KEY])
        if (
          !reviewed ||
          !linuxDoRegistration ||
          current?.status !== "success" ||
          current.fetchStatus !== "idle" ||
          current.isInvalidated ||
          current.data !== reviewed
        )
          throw new RegisterValidationError(uiText("注册信息已变化，请重新核对"), "localPart")
      }
      const password = String(form.get("password") || "")
      const confirmPassword = String(form.get("confirmPassword") || "")
      // 按表单从上到下的顺序校验：密码放在邮箱前缀、域名、邀请码之后。
      const checkPassword = () => {
        const problem = newPasswordProblem(password)
        if (problem) throw new RegisterValidationError(uiText(problem), "password")
        try {
          validatePasswordConfirm(password, confirmPassword, uiText("两次输入的密码不一致"))
        } catch (e) {
          throw new RegisterValidationError(
            e instanceof Error ? e.message : String(e),
            "confirmPassword"
          )
        }
      }

      if (domains.length && (!selectedDomain || form.get("domainId") !== domainId))
        throw new RegisterValidationError(uiText("请重新选择邮箱域名"), "domainId")
      if (linuxDoRegistration) {
        const localPart = String(form.get("localPart") || "").trim()
        if (!domainId || !selectedDomain || !localPart)
          throw new RegisterValidationError(uiText("请选择邮箱域名并填写邮箱前缀"), "localPart")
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
        if (!localPart) throw new RegisterValidationError(uiText("请输入邮箱前缀"), "localPart")
        validateLocalPart(localPart)
        if (inviteCodeRequired && !String(form.get("inviteCode") || "").trim())
          throw new RegisterValidationError(uiText("请输入邀请码"), "inviteCode")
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
      if (domains.length > 0)
        throw new RegisterValidationError(uiText("请选择邮箱域名"), "domainId")
      const email = String(form.get("email") || "").trim()
      if (!email) throw new RegisterValidationError(uiText("请输入邮箱"), "email")
      if (!/^[^\s@]+@[^\s@]+$/.test(email))
        throw new RegisterValidationError(uiText("邮箱格式不正确"), "email")
      if (inviteCodeRequired && !String(form.get("inviteCode") || "").trim())
        throw new RegisterValidationError(uiText("请输入邀请码"), "inviteCode")
      checkPassword()
      return api.register({
        email,
        displayName: String(form.get("displayName") || ""),
        password,
        turnstileToken,
        inviteCode: String(form.get("inviteCode") || ""),
      })
    },
    onSettled: finishSubmission,
    onSuccess: () => {
      // 注册已经创建会话。由目标页的 AuthGuard 验证身份，避免等待或重复提交注册。
      completeSubmission(qc, "/profile")
      toast({ title: uiText(linuxDoRegistration ? "Linux.do 账号注册成功" : "注册成功") })
    },
    onError: (e) => {
      if (e instanceof RegisterValidationError) {
        const field = formRef.current?.elements.namedItem(e.field)
        if (field instanceof HTMLElement) field.focus()
      } else {
        // 注册按 IP 限流，换邮箱或邀请码也不能提前重试。
        waitForRetry(e)
      }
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
  if (destination) return <Navigate to={destination} replace />
  if (!me.isError && me.data?.user && me.isFetchedAfterMount) return <Navigate to="/" replace />
  const registrationClosed =
    publicSettings.data &&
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
              state={location.state}
              className="rounded-sm font-medium text-brand-strong underline decoration-brand/40 underline-offset-4 transition-colors hover:decoration-current focus-visible:outline-2 focus-visible:outline-offset-4 focus-visible:outline-ring"
            >
              {uiText("返回登录")}
            </Link>
          </>
        )
      }
    >
      {/* 必须先确定注册方式、可用域名与验证码开关，加载失败不能当成无域名。 */}
      {publicSettings.isPending ? (
        <RegistrationLoading message={uiText("正在加载注册设置…")} />
      ) : !publicSettings.data ? (
        <div className="space-y-4">
          <p
            role="alert"
            className="rounded-lg border border-destructive/25 bg-destructive/5 p-3 text-center text-sm text-destructive dark:text-rose-300"
          >
            {uiText("无法加载注册设置，请重试")}
          </p>
          <Button
            type="button"
            variant="outline"
            className="h-11 w-full text-base"
            disabled={publicSettings.isFetching}
            onClick={() => void publicSettings.refetch()}
          >
            {uiText("重试")}
          </Button>
        </div>
      ) : linuxDoRegistration && pendingLinuxDo.isPending ? (
        <RegistrationLoading message={uiText("正在加载已验证的 Linux.do 账号...")} />
      ) : linuxDoRegistration && pendingLinuxDo.isError ? (
        <div className="space-y-5">
          <div
            role="alert"
            className="rounded-lg border border-destructive/25 bg-destructive/5 p-3 text-center text-sm leading-relaxed text-destructive [overflow-wrap:anywhere] dark:text-rose-300"
          >
            {uiText(errorMessage(pendingLinuxDo.error))}
          </div>
          {(!(pendingLinuxDo.error instanceof ApiError) ||
            ![401, 403].includes(pendingLinuxDo.error.status)) && (
            <Button
              type="button"
              className="h-11 w-full text-base"
              disabled={pendingLinuxDo.isFetching}
              onClick={() => void pendingLinuxDo.refetch()}
            >
              {uiText("重试")}
            </Button>
          )}
          <Button type="button" variant="outline" className="h-11 w-full text-base" asChild>
            <Link to="/login" state={location.state}>
              <ArrowLeft className="h-4 w-4" />
              {uiText("重新登录")}
            </Link>
          </Button>
        </div>
      ) : linuxDoRegistration && pendingLinuxDo.isSuccess && domains.length === 0 ? (
        <div className="space-y-5">
          <div className="flex flex-col items-center gap-3 rounded-lg border border-dashed bg-muted/30 px-4 py-7 text-center text-sm font-medium">
            <LockKeyhole aria-hidden="true" className="size-6 text-muted-foreground" />
            {uiText("当前没有可用于注册的邮箱域名")}
          </div>
          <Button type="button" variant="outline" className="h-11 w-full text-base" asChild>
            <Link to="/login" state={location.state}>
              <ArrowLeft className="h-4 w-4" />
              {uiText("返回登录")}
            </Link>
          </Button>
        </div>
      ) : !linuxDoRegistration && registrationClosed ? (
        <div className="space-y-4">
          <div className="flex flex-col items-center gap-3 rounded-lg border border-dashed bg-muted/30 px-4 py-7 text-center text-sm font-medium">
            <LockKeyhole aria-hidden="true" className="size-6 text-muted-foreground" />
            {uiText("当前未开放注册")}
          </div>
          <Button type="button" variant="outline" className="h-11 w-full text-base" asChild>
            <Link to="/login" state={location.state}>
              <ArrowLeft className="h-4 w-4" />
              {uiText("返回登录")}
            </Link>
          </Button>
        </div>
      ) : (
        <form
          key={formKey}
          ref={formRef}
          className="space-y-4"
          // 关闭浏览器原生校验：其提示跟随浏览器 locale，改在提交时用 uiText 校验。
          noValidate
          onSubmit={(e) => {
            e.preventDefault()
            if (pending || register.isPending || checkingIdentity || remaining > 0) return
            if (turnstileRequired && !turnstileToken) {
              toast({ title: uiText("请先完成人机验证"), variant: "destructive" })
              return
            }
            const values = new FormData(e.currentTarget)
            if (!beginSubmission()) return
            register.mutate({ form: values, reviewed: identity }, { onSettled: () => register.reset() })
          }}
        >
          {linuxDoRegistration && pendingLinuxDo.data && (
            <div className="rounded-lg border border-success-border bg-success-soft px-4 py-3 text-sm text-success-strong [overflow-wrap:anywhere]">
              {uiText("已验证 Linux.do 用户{0}", [" "])}
              <span className="font-medium text-foreground">@{pendingLinuxDo.data.username}</span>
            </div>
          )}
          {domains.length > 0 ? (
            <div className="space-y-1.5">
              <Label htmlFor="localPart" className="text-sm font-medium">
                {uiText("邮箱地址")}
              </Label>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,1.15fr)]">
                <Input
                  id="localPart"
                  name="localPart"
                  className="h-11 text-base aria-invalid:border-destructive aria-invalid:ring-destructive/20"
                  placeholder={uiText("邮箱前缀")}
                  aria-invalid={localPartTooLong}
                  aria-describedby={localPartTooLong ? "localPart-limit" : undefined}
                  onChange={(event) =>
                    setLocalPartTooLong(
                      event.currentTarget.value.trim().length > LOCAL_PART_MAX_LENGTH
                    )
                  }
                  required
                />
                <div className="relative min-w-0">
                  <AtSign
                    aria-hidden="true"
                    className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground"
                  />
                  <NativeSelect
                    name="domainId"
                    className="h-11 bg-muted/40 pl-9"
                    aria-label={uiText("邮箱域名")}
                    value={selectedDomain?.id ?? ""}
                    onChange={(event) => setDomainId(event.currentTarget.value)}
                    required
                  >
                    {!selectedDomain && (
                      <option value="" disabled>
                        {uiText("请选择邮箱域名")}
                      </option>
                    )}
                    {domains.map((d) => (
                      <option key={d.id} value={d.id}>
                        {d.name}
                      </option>
                    ))}
                  </NativeSelect>
                </div>
              </div>
              {domainId && !selectedDomain && (
                <p role="alert" className="text-xs leading-5 text-destructive dark:text-rose-300">
                  {uiText("原邮箱域名已不可用，请重新选择")}
                </p>
              )}
              {localPartTooLong ? (
                <p
                  id="localPart-limit"
                  aria-live="polite"
                  className="text-xs leading-5 text-destructive dark:text-rose-300"
                >
                  {uiText("邮箱前缀最多 {0} 个字符", [LOCAL_PART_MAX_LENGTH])}
                </p>
              ) : null}
            </div>
          ) : (
            <div className="space-y-1.5">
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
          <div className="space-y-1.5">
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
              <div className="space-y-1.5">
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
          <div className="space-y-1.5">
            <Label htmlFor="password" className="text-sm font-medium">
              {uiText("密码")}
            </Label>
            <NewPasswordInput id="password" name="password" className="h-11 text-base" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="confirmPassword" className="text-sm font-medium">
              {uiText("确认密码")}
            </Label>
            <PasswordInput
              id="confirmPassword"
              name="confirmPassword"
              autoComplete="new-password"
              minLength={10}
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
            className="group min-h-11 h-auto w-full whitespace-normal bg-brand-strong text-base font-semibold tabular-nums text-background hover:bg-brand-strong/90 active:bg-brand-strong/90 disabled:opacity-75"
            disabled={pending || register.isPending || checkingIdentity || remaining > 0}
          >
            {register.isPending && <AuthSpinner />}
            {remaining > 0
              ? uiText("{0} 秒后可重试", [remaining])
              : register.isPending
                ? uiText("注册中...")
                : linuxDoRegistration
                  ? uiText("完成注册")
                  : uiText("注册")}
            {!remaining && !register.isPending && (
              <ArrowRight
                aria-hidden="true"
                className="transition-transform motion-safe:group-hover:translate-x-0.5 motion-safe:group-focus-visible:translate-x-0.5"
              />
            )}
          </Button>
        </form>
      )}
    </AuthShell>
  )
}
