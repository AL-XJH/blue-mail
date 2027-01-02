import { CREDENTIAL_WRITE_KEY, PASSWORD_WRITE_KEY } from "@/lib/profile-cache"
import { clearQueryCacheSnapshot, refreshAfterWrite } from "@/lib/query-cache"
import { NewPasswordInput } from "@/components/new-password-input"
import { getInitialLanguage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { authSessionGeneration, credentialMutationOptions } from "@/lib/auth-session"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { safeExternalRedirectUrl } from "@/lib/safe-redirect"
import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  Camera,
  CircleUserRound,
  Copy,
  Gauge,
  KeyRound,
  Link2,
  LockKeyhole,
  Monitor,
  Save,
  ShieldCheck,
  Trash2,
  TriangleAlert,
} from "lucide-react"
import { api, type User } from "@/lib/api"
import { cn } from "@/lib/utils"
import { DisplayMode, useDisplayMode } from "@/lib/display-mode"
import { useShowSenderAvatars } from "@/lib/sender-avatars"
import { patchMe } from "@/hooks/use-me"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { PasswordInput } from "@/components/ui/password-input"
import { Input } from "@/components/ui/input"
import { OneTimeCodeInput } from "@/components/ui/one-time-code-input"
import { Badge } from "@/components/ui/badge"
import { UserAvatar } from "@/components/user-avatar"
import { StatusBadge } from "@/components/status-badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Switch } from "@/components/ui/switch"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Separator } from "@/components/ui/separator"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { toast } from "@/hooks/use-toast"
import { Field, profileActionIconClassName } from "@/components/profile-fields"
import { isMailOffline } from "@/lib/use-online"

function requireAvatarOnline() {
  if (isMailOffline()) throw new ApiError(0, "当前已离线，请联网后重试")
}

const LINUXDO_OAUTH_HOSTS: readonly string[] = ["connect.linux.do"]

// 只在生成双因素密钥后加载二维码库。分块不可用时仍可复制密钥手工绑定。
const TwoFactorQRCode = React.lazy(async () => {
  try {
    const { QRCodeSVG } = await import("qrcode.react")
    return {
      default: ({ value }: { value: string }) => <QRCodeSVG value={value} size={184} level="M" />,
    }
  } catch {
    return {
      default: () => (
        <p role="alert" className="text-sm text-black">
          {uiText("二维码加载失败，请复制密钥手动绑定")}
        </p>
      ),
    }
  }
})

export default function ProfileOverview({
  user,
  profile,
  password,
  passwordFormRef,
  twoFactorAvailable,
  showRemoteImages,
  updatePreferences,
  onCopy,
}: {
  user: User
  profile: {
    mutate: (form: FormData, onSuccess: (displayName: string) => void) => void
    isPending: boolean
  }
  password: { mutate: (form: FormData) => void; isPending: boolean }
  passwordFormRef: React.RefObject<HTMLFormElement | null>
  twoFactorAvailable: boolean
  showRemoteImages: boolean
  updatePreferences: {
    mutate: (payload: { showRemoteImages: boolean }) => void
    isPending: boolean
  }
  onCopy: (text: string) => void
}) {
  useUiLanguage()
  const [showSenderAvatars, setShowSenderAvatars] = useShowSenderAvatars()
  const qc = useQueryClient()
  const credentialPending = useIsMutating({ mutationKey: CREDENTIAL_WRITE_KEY }) > 0
  const [displayMode, onDisplayModeChange] = useDisplayMode()
  const avatarInputRef = React.useRef<HTMLInputElement>(null)
  const displayNameRef = React.useRef<HTMLInputElement>(null)
  // 切换标签再返回时也要等上一笔头像写入结束，避免上传和移除乱序覆盖。
  const avatarKey = ["profile-avatar", user.id]
  const avatarPending = useIsMutating({ mutationKey: avatarKey }) > 0
  const uploadAvatar = useMutation({
    mutationKey: avatarKey,
    networkMode: "always",
    mutationFn: (file: File) => {
      requireAvatarOnline()
      return api.updateAvatar(file)
    },
    onSuccess: ({ avatarUrl }) => {
      patchMe(qc, user.id, { user: { avatarUrl } })
      toast({ title: uiText("头像已更新") })
    },
    onError: (error) =>
      toast({
        title: uiText("头像上传失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  const [confirmRemoveAvatar, setConfirmRemoveAvatar] = React.useState<string | null>(null)
  React.useEffect(() => setConfirmRemoveAvatar(null), [user.avatarUrl])
  const removeAvatar = useMutation({
    mutationKey: avatarKey,
    networkMode: "always",
    mutationFn: (avatarUrl: string) => {
      requireAvatarOnline()
      const current = qc.getQueryData<{ user: User }>(["me"])?.user
      if (current?.id !== user.id || current.avatarUrl !== avatarUrl)
        throw new ApiError(0, "头像已变化，请重新确认")
      return api.deleteAvatar()
    },
    onSuccess: () => {
      patchMe(qc, user.id, { user: { avatarUrl: undefined } })
      toast({ title: uiText("头像已移除") })
    },
    onError: (error) =>
      toast({
        title: uiText("移除头像失败"),
        description: errorMessage(error),
        variant: "destructive",
      }),
  })
  // 绑定密钥只属于这次打开的资料页。离开后解绑观察者，即使立即返回也不能
  // 看到旧请求的密钥。同时等在途写入结束，避免两次生成互相覆盖服务端密钥。
  const twoFactorKey = [...CREDENTIAL_WRITE_KEY, "two-factor"]
  const twoFactorBusy = useIsMutating({ mutationKey: twoFactorKey }) > 0 || password.isPending
  const setupTwoFactor = useMutation({
    mutationKey: twoFactorKey,
    ...credentialMutationOptions,
    mutationFn: api.setupTwoFactor,
  })
  const setTwoFactor = useMutation({
    mutationKey: twoFactorKey,
    ...credentialMutationOptions,
    onMutate: authSessionGeneration,
    mutationFn: ({ form, enabled }: { form: FormData; enabled: boolean }) =>
      api.setTwoFactor(
        user.id,
        enabled,
        String(form.get("code") || ""),
        String(form.get("currentPassword") || "")
      ),
    onSuccess: (enabled, _, generation) => {
      if (generation !== authSessionGeneration()) return
      patchMe(qc, user.id, { user: { twoFactorEnabled: enabled } })
      toast({ title: uiText(enabled ? "双因素认证已启用" : "双因素认证已关闭") })
    },
    onError: (error, _, generation) => {
      if (generation !== authSessionGeneration()) return
      // 服务端可能在提交后读取用户资料时失败。只回查身份，不重发一次性验证码。
      if (!(error instanceof ApiError) || error.status === 0 || error.status >= 500) {
        toast({ title: uiText("无法确认双因素认证状态，请核对最新设置"), variant: "destructive" })
        return refreshAfterWrite(qc, ["me"])
      }
      toast({
        title: uiText(user.twoFactorEnabled ? "关闭失败" : "启用失败"),
        description: errorMessage(error),
        variant: "destructive",
      })
    },
    onSettled: (): void => setTwoFactor.reset(),
  })
  function twoFactorLocked() {
    return (
      twoFactorBusy ||
      !!qc.isMutating({ mutationKey: twoFactorKey }) ||
      !!qc.isMutating({ mutationKey: PASSWORD_WRITE_KEY })
    )
  }
  function submitTwoFactor(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (twoFactorLocked()) return
    setTwoFactor.mutate({
      form: new FormData(event.currentTarget),
      enabled: !user.twoFactorEnabled,
    })
  }
  // 二维码可能长时间显示。只在当前组件保留绑定信息，立即解除对含密码的 mutation 的订阅。
  const [pendingSetup, setPendingSetup] =
    React.useState<Awaited<ReturnType<typeof api.setupTwoFactor>>>()
  const [setupPassword, setSetupPassword] = React.useState("")
  React.useEffect(() => {
    if (user.twoFactorEnabled || !twoFactorAvailable) {
      setPendingSetup(undefined)
      setSetupPassword("")
    }
  }, [pendingSetup, twoFactorAvailable, user.twoFactorEnabled])

  return (
    <div className="@container space-y-4 sm:space-y-5">
      <Card>
        <CardHeader className="p-4 @lg:p-5">
          <CardTitle className="flex items-center gap-2 leading-5">
            <CircleUserRound aria-hidden="true" className="size-4 text-brand-strong" />
            {uiText("账户信息")}
          </CardTitle>
        </CardHeader>
        <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5 space-y-6">
          <div className="flex items-center gap-3 @lg:gap-4">
            <UserAvatar
              src={user.avatarUrl}
              name={user.displayName}
              className="size-14 ring-1 ring-brand/15 @lg:size-16"
              imageClassName="object-cover"
              fallbackClassName="bg-brand-soft text-xl font-semibold text-brand-strong"
            />
            <div className="min-w-0 flex-1 space-y-2">
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className={cn("min-w-0 max-w-full", profileActionIconClassName)}
                  aria-busy={uploadAvatar.isPending}
                  onClick={() => avatarInputRef.current?.click()}
                  disabled={avatarPending}
                >
                  <ActionLabel
                    icon={Camera}
                    pendingText={uploadAvatar.isPending ? uiText("上传中...") : undefined}
                  >
                    {uiText("上传头像")}
                  </ActionLabel>
                </Button>
                {user.avatarUrl && (
                  <>
                    <Button
                      type="button"
                      variant="destructive"
                      size="sm"
                      className="min-w-0 max-w-full"
                      aria-busy={removeAvatar.isPending}
                      onClick={() => setConfirmRemoveAvatar(user.avatarUrl || null)}
                      disabled={avatarPending}
                    >
                      <ActionLabel
                        icon={Trash2}
                        pendingText={removeAvatar.isPending ? uiText("移除中...") : undefined}
                      >
                        {uiText("移除头像")}
                      </ActionLabel>
                    </Button>
                    <ConfirmDialog
                      open={!!confirmRemoveAvatar && confirmRemoveAvatar === user.avatarUrl}
                      title="移除头像？"
                      description="移除后将显示默认头像，需要重新上传才能恢复。"
                      confirmText="移除"
                      destructive
                      pending={avatarPending}
                      onOpenChange={(open) => {
                        if (!open) setConfirmRemoveAvatar(null)
                      }}
                      onConfirm={() => {
                        if (!confirmRemoveAvatar || qc.isMutating({ mutationKey: avatarKey }))
                          return
                        removeAvatar.mutate(confirmRemoveAvatar, {
                          onSettled: () => setConfirmRemoveAvatar(null),
                        })
                      }}
                    />
                  </>
                )}
              </div>
              <p className="text-xs leading-5 text-muted-foreground">
                {uiText("支持 JPG、PNG、WebP、GIF，最大 2 MB")}
              </p>
            </div>
            <Input
              ref={avatarInputRef}
              type="file"
              accept="image/jpeg,image/png,image/webp,image/gif"
              className="hidden"
              onChange={(event) => {
                const file = event.target.files?.[0]
                if (file && !avatarPending) uploadAvatar.mutate(file)
                event.currentTarget.value = ""
              }}
            />
          </div>
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault()
              if (profile.isPending) return
              const input = displayNameRef.current
              const submitted = input?.value
              profile.mutate(new FormData(e.currentTarget), (displayName) => {
                if (input && displayNameRef.current === input && input.value === submitted)
                  input.value = displayName
              })
            }}
          >
            <div className="grid gap-4 @lg:grid-cols-2">
              <Field label={uiText("用户名")}>
                <Input
                  className="bg-muted/60 text-muted-foreground shadow-none"
                  value={user.email}
                  readOnly
                />
              </Field>
              <Field label={uiText("显示名称")}>
                <Input
                  ref={displayNameRef}
                  name="displayName"
                  defaultValue={user.displayName}
                  maxLength={80}
                  required
                />
              </Field>
            </div>
            <div className="flex justify-end">
              <Button
                className="h-10 w-full min-w-0 max-w-full @sm:h-9 @sm:w-auto"
                aria-busy={profile.isPending}
                disabled={profile.isPending}
              >
                <ActionLabel
                  icon={Save}
                  pendingText={profile.isPending ? uiText("保存中...") : undefined}
                >
                  {uiText("保存资料")}
                </ActionLabel>
              </Button>
            </div>
          </form>

          <Separator />

          <div className="grid grid-cols-2 gap-4 @lg:grid-cols-[1fr_1fr_1.5fr]">
            <div className="min-w-0">
              <div className="text-xs text-muted-foreground">{uiText("角色")}</div>
              <div className="mt-1">
                <Badge>{user.role === "admin" ? uiText("超级管理员") : uiText("普通用户")}</Badge>
              </div>
            </div>
            <div className="min-w-0">
              <div className="text-xs text-muted-foreground">{uiText("账号状态")}</div>
              <div className="mt-1">
                <StatusBadge tone={user.disabled ? "muted" : "success"}>
                  {user.disabled ? uiText("已停用") : uiText("正常")}
                </StatusBadge>
              </div>
            </div>
            <div className="col-span-full min-w-0 @lg:col-span-1">
              <div className="text-xs text-muted-foreground">{uiText("创建时间")}</div>
              <div className="mt-1 text-sm tabular-nums text-foreground/90">
                {new Date(user.createdAt).toLocaleString(getInitialLanguage())}
              </div>
            </div>
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="p-4 @lg:p-5">
          <CardTitle className="flex items-center gap-2 leading-5">
            <Gauge aria-hidden="true" className="size-4 text-brand-strong" />
            {uiText("账号配额")}
          </CardTitle>
        </CardHeader>
        <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5">
          <div className="grid grid-cols-2 gap-2 @min-[41rem]:grid-cols-5">
            <LimitBadge label={uiText("附件上限")} value={user.limits?.maxAttachmentMb} unit="MB" />
            <LimitBadge label={uiText("SMTP 每日")} value={user.limits?.smtpDailyLimit} unit="封" />
            <LimitBadge
              label={uiText("SMTP 每分钟")}
              value={user.limits?.smtpMinuteLimit}
              unit="封"
            />
            <LimitBadge
              label={uiText("IMAP 每分钟")}
              value={user.limits?.imapMinuteLimit}
              unit="次"
            />
            <LimitBadge
              label={uiText("POP3 每分钟")}
              value={user.limits?.pop3MinuteLimit}
              unit="次"
            />
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="p-4 @lg:p-5">
          <CardTitle className="flex items-center gap-2 leading-5">
            <Monitor aria-hidden="true" className="size-4 text-brand-strong" />
            {uiText("界面设置")}
          </CardTitle>
        </CardHeader>
        <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5 space-y-3">
          <Field label={uiText("显示模式")}>
            <Select
              value={displayMode}
              onValueChange={(value) => onDisplayModeChange(value as DisplayMode)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="detailed">{uiText("详细")}</SelectItem>
                <SelectItem value="compact">{uiText("简洁")}</SelectItem>
              </SelectContent>
            </Select>
          </Field>
          <div className="flex items-center justify-between gap-4 rounded-lg border border-border/70 bg-muted/20 p-3 transition-colors focus-within:border-brand/50">
            <div className="space-y-1">
              <div className="text-sm font-medium">{uiText("默认显示远程图片")}</div>
              <p className="text-xs leading-5 text-muted-foreground">
                {uiText(
                  "打开邮件时直接加载发件人的图片；关闭时默认拦截，点「显示远程图片」才加载。"
                )}
              </p>
            </div>
            <Switch
              checked={showRemoteImages}
              onCheckedChange={(checked) => updatePreferences.mutate({ showRemoteImages: checked })}
              disabled={updatePreferences.isPending}
            />
          </div>
          <div className="flex items-center justify-between gap-4 rounded-lg border border-border/70 bg-muted/20 p-3 transition-colors focus-within:border-brand/50">
            <div className="space-y-1">
              <div className="text-sm font-medium">{uiText("显示发件人图标")}</div>
              <p className="text-xs leading-5 text-muted-foreground">
                {uiText(
                  "用本地品牌图标替换发件人首字母；不加载任何第三方图片，未知品牌仍显示首字母。"
                )}
              </p>
            </div>
            <Switch
              checked={showSenderAvatars}
              onCheckedChange={(checked) => setShowSenderAvatars(checked)}
            />
          </div>
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="p-4 @lg:p-5">
          <CardTitle className="flex items-center gap-2 leading-5">
            <ShieldCheck aria-hidden="true" className="size-4 text-brand-strong" />
            {uiText("双因素认证")}
          </CardTitle>
        </CardHeader>
        <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5 space-y-4">
          <div className="flex items-center justify-between rounded-lg bg-muted/30 px-3 py-2.5">
            <div className="flex items-center gap-2 text-sm text-muted-foreground">
              <KeyRound className="h-4 w-4" />
              {uiText("认证状态")}
            </div>
            <StatusBadge tone={user.twoFactorEnabled ? "success" : "muted"}>
              {user.twoFactorEnabled ? uiText("已启用") : uiText("未启用")}
            </StatusBadge>
          </div>

          {!user.twoFactorEnabled && !twoFactorAvailable && (
            <p className="text-sm text-muted-foreground">
              {uiText("站点未启用双因素认证，暂时无法开启。")}
            </p>
          )}

          {!user.twoFactorEnabled && twoFactorAvailable && !pendingSetup && (
            <form
              className="flex flex-col gap-2 @sm:flex-row"
              onSubmit={(event) => {
                event.preventDefault()
                if (twoFactorLocked() || !setupPassword) return
                setupTwoFactor.mutate(setupPassword, {
                  onSuccess: (setup) => {
                    setPendingSetup(setup)
                    toast({ title: uiText("双因素密钥已生成") })
                  },
                  onSettled: setupTwoFactor.reset,
                  onError: (error) =>
                    toast({
                      title: uiText("生成失败"),
                      description: errorMessage(error),
                      variant: "destructive",
                    }),
                })
                setSetupPassword("")
              }}
            >
              <Input
                type="password"
                disabled={twoFactorBusy}
                value={setupPassword}
                onChange={(event) => setSetupPassword(event.target.value)}
                placeholder={uiText("当前登录密码")}
                aria-label={uiText("当前登录密码")}
                autoComplete="current-password"
                required
              />
              <Button type="submit" disabled={twoFactorBusy || !setupPassword}>
                {setupTwoFactor.isPending ? uiText("生成中...") : uiText("启用双因素认证")}
              </Button>
            </form>
          )}

          {!user.twoFactorEnabled && twoFactorAvailable && pendingSetup && (
            <form className="space-y-4" onSubmit={submitTwoFactor}>
              <div className="grid gap-4 @min-[38rem]:grid-cols-[220px_minmax(0,1fr)]">
                <div className="mx-auto flex w-full max-w-[220px] items-center justify-center self-start rounded-lg border bg-white p-4">
                  <React.Suspense
                    fallback={
                      <div
                        role="status"
                        className="grid size-[184px] place-items-center text-sm text-black"
                      >
                        {uiText("加载中...")}
                      </div>
                    }
                  >
                    <TwoFactorQRCode value={pendingSetup.otpauthUrl} />
                  </React.Suspense>
                </div>
                <div className="space-y-4">
                  <Field label={uiText("密钥")}>
                    <div className="flex gap-2">
                      <Input value={pendingSetup.secret} readOnly />
                      <Button
                        type="button"
                        variant="outline"
                        onClick={() => onCopy(pendingSetup.secret)}
                      >
                        <Copy className="h-4 w-4" />
                        {uiText("复制")}
                      </Button>
                    </div>
                  </Field>
                  <Field label={uiText("绑定地址")}>
                    <div className="flex gap-2">
                      <Input value={pendingSetup.otpauthUrl} readOnly />
                      <Button
                        type="button"
                        variant="outline"
                        onClick={() => onCopy(pendingSetup.otpauthUrl)}
                      >
                        <Copy className="h-4 w-4" />
                        {uiText("复制")}
                      </Button>
                    </div>
                  </Field>
                </div>
              </div>
              <Field label={uiText("当前登录密码")}>
                <Input
                  name="currentPassword"
                  type="password"
                  autoComplete="current-password"
                  required
                />
              </Field>
              <Field label={uiText("验证码")}>
                <OneTimeCodeInput name="code" required />
              </Field>
              <div className="flex justify-end gap-2">
                <Button
                  type="button"
                  variant="outline"
                  disabled={twoFactorBusy}
                  onClick={() => setPendingSetup(undefined)}
                >
                  {uiText("取消")}
                </Button>
                <Button disabled={twoFactorBusy}>
                  {setTwoFactor.isPending ? uiText("启用中...") : uiText("确认启用")}
                </Button>
              </div>
            </form>
          )}

          {user.twoFactorEnabled && (
            <form className="space-y-4" onSubmit={submitTwoFactor}>
              <Field label={uiText("当前验证码")}>
                <OneTimeCodeInput name="code" required />
              </Field>
              <Field label={uiText("当前密码")}>
                <PasswordInput name="currentPassword" autoComplete="current-password" required />
              </Field>
              <div className="flex justify-end">
                <Button variant="destructive" disabled={twoFactorBusy}>
                  {setTwoFactor.isPending ? uiText("关闭中...") : uiText("关闭双因素认证")}
                </Button>
              </div>
            </form>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="p-4 @lg:p-5">
          <CardTitle className="flex items-center gap-2 leading-5">
            <LockKeyhole aria-hidden="true" className="size-4 text-brand-strong" />
            {uiText("修改密码")}
          </CardTitle>
          <p className="flex items-start gap-2 rounded-lg border border-warning-border bg-warning-soft px-3 py-2 text-sm leading-6 text-warning-strong">
            <TriangleAlert aria-hidden="true" className="mt-1 size-4 shrink-0" />
            {uiText("改密后将退出其他会话，撤销所有 API Token，并解除 Linux.do 和 Telegram 绑定。")}
          </p>
        </CardHeader>
        <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5">
          <form
            ref={passwordFormRef}
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault()
              if (qc.isMutating({ mutationKey: CREDENTIAL_WRITE_KEY })) return
              password.mutate(new FormData(e.currentTarget))
            }}
          >
            <fieldset className="space-y-4" disabled={password.isPending}>
              <Field label={uiText("当前密码")}>
                <PasswordInput name="currentPassword" autoComplete="current-password" required />
              </Field>
              <div className="grid gap-4 @lg:grid-cols-2">
                <Field label={uiText("新密码")}>
                  <NewPasswordInput id="profile-new-password" name="newPassword" />
                </Field>
                <Field label={uiText("确认新密码")}>
                  <PasswordInput
                    name="confirmPassword"
                    autoComplete="new-password"
                    minLength={10}
                    required
                  />
                </Field>
              </div>
              <div className="flex justify-end">
                <Button disabled={credentialPending}>
                  {password.isPending ? uiText("更新中...") : uiText("更新密码")}
                </Button>
              </div>
            </fieldset>
          </form>
        </CardContent>
      </Card>

      <LinuxDoAuthSection
        twoFactorEnabled={user.twoFactorEnabled}
        passwordPending={password.isPending}
      />
    </div>
  )
}

function LinuxDoAuthSection({
  twoFactorEnabled,
  passwordPending,
}: {
  twoFactorEnabled: boolean
  passwordPending: boolean
}) {
  useUiLanguage()

  const sectionRef = React.useRef<HTMLDivElement>(null)
  const [nearViewport, setNearViewport] = React.useState(false)
  React.useEffect(() => {
    const element = sectionRef.current
    if (!element || typeof IntersectionObserver === "undefined") {
      setNearViewport(true)
      return
    }
    const observer = new IntersectionObserver(
      ([entry]) => {
        if (!entry.isIntersecting) return
        setNearViewport(true)
        observer.disconnect()
      },
      { rootMargin: "200px 0px" }
    )
    observer.observe(element)
    return () => observer.disconnect()
  }, [])

  const qc = useQueryClient()
  const mutationKey = [...CREDENTIAL_WRITE_KEY, "linuxdo"]
  const busy = useIsMutating({ mutationKey }) > 0 || passwordPending
  const queryKey = ["linuxdo-identity"]
  const identity = useQuery({
    queryKey,
    queryFn: api.linuxDoIdentity,
    enabled: nearViewport,
  })
  const write = {
    mutationKey,
    ...credentialMutationOptions,
    onMutate: () => ({ generation: authSessionGeneration(), before: identity.data }),
  }
  const link = useMutation({
    ...write,
    mutationFn: (form: FormData) =>
      api.startLinuxDoLink({
        currentPassword: String(form.get("currentPassword") || ""),
        twoFactorCode: String(form.get("twoFactorCode") || ""),
      }),
    onError: (error, _, context) => {
      if (context?.generation !== authSessionGeneration()) return
      toast({
        title: uiText("无法开始绑定"),
        description: errorMessage(error),
        variant: "destructive",
      })
    },
  })
  const unlink = useMutation({
    ...write,
    mutationFn: (form: FormData) =>
      api.unlinkLinuxDo({
        currentPassword: String(form.get("currentPassword") || ""),
        twoFactorCode: String(form.get("twoFactorCode") || ""),
      }),
    onSuccess: (_, _form, context) => {
      if (context.generation !== authSessionGeneration()) return
      if (context.before !== qc.getQueryData(queryKey)) {
        // 另一端可能已经重新绑定，迟到的删除回执不能把新身份标成未绑定。
        clearQueryCacheSnapshot()
        return refreshAfterWrite(qc, queryKey)
      }
      void qc.cancelQueries({ queryKey })
      qc.setQueryData(queryKey, { linked: false })
      clearQueryCacheSnapshot()
      toast({ title: uiText("Linux.do 账号已解除绑定") })
    },
    onError: (error, _, context) => {
      if (context?.generation !== authSessionGeneration()) return
      void refreshAfterWrite(qc, queryKey)
      toast({
        title: uiText("解除绑定失败"),
        description: errorMessage(error),
        variant: "destructive",
      })
    },
  })
  function redirectToLinuxDo(data: { url: string }) {
    const target = safeExternalRedirectUrl(data?.url, LINUXDO_OAUTH_HOSTS)
    if (!target) {
      toast({
        title: uiText("无法开始绑定"),
        description: uiText("授权地址无效，请联系管理员"),
        variant: "destructive",
      })
      return
    }
    window.location.assign(target)
  }
  const confirmed = identity.isSuccess && typeof identity.data?.linked === "boolean"
  const failed = identity.isError || (identity.isSuccess && !confirmed)
  const linked = confirmed && identity.data?.linked === true
  const disabled = busy || !nearViewport || !confirmed || identity.isFetching
  return (
    <Card ref={sectionRef}>
      <CardHeader className="p-4 @lg:p-5">
        <CardTitle className="flex items-center gap-2 leading-5">
          <Link2 aria-hidden="true" className="size-4 text-brand-strong" />
          Linux.do SSO
        </CardTitle>
      </CardHeader>
      <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5 space-y-5">
        <div className="flex flex-col gap-3 rounded-lg bg-muted/30 p-3 @sm:flex-row @sm:items-center @sm:justify-between">
          <div className="min-w-0">
            <div className="flex items-center gap-2 text-sm font-medium">
              {uiText("Linux.do 账号")}
            </div>
            {linked && identity.data?.username && (
              <div className="mt-1 truncate text-xs text-muted-foreground">
                @{identity.data?.username}
              </div>
            )}
          </div>
          <StatusBadge tone={failed ? "danger" : linked ? "success" : "muted"}>
            {failed
              ? uiText("绑定状态未知")
              : !confirmed
                ? uiText("加载中")
                : linked
                  ? uiText("已绑定")
                  : uiText("未绑定")}
          </StatusBadge>
        </div>
        {failed && (
          <Button
            variant="outline"
            disabled={identity.isFetching}
            onClick={() => void identity.refetch()}
          >
            {uiText("重试加载绑定状态")}
          </Button>
        )}
        {confirmed && (
          <form
            key={JSON.stringify([linked, identity.data?.username, twoFactorEnabled])}
            className="space-y-4"
            onSubmit={(event) => {
              event.preventDefault()
              const latest = qc.getQueryState(queryKey)
              if (
                disabled ||
                latest?.status !== "success" ||
                latest.fetchStatus !== "idle" ||
                latest.isInvalidated ||
                latest.data !== identity.data ||
                qc.isMutating({ mutationKey }) ||
                qc.isMutating({ mutationKey: PASSWORD_WRITE_KEY })
              )
                return
              const form = new FormData(event.currentTarget)
              if (linked) unlink.mutate(form, { onSettled: unlink.reset })
              // 用户离开页面后，迟到的授权地址不能再把当前页面带走。
              else
                link.mutate(form, {
                  onSuccess: (data, _, context) => {
                    if (
                      context?.generation === authSessionGeneration() &&
                      context.before === qc.getQueryData(queryKey)
                    )
                      redirectToLinuxDo(data)
                  },
                  onSettled: link.reset,
                })
            }}
          >
            <div className={cn("grid gap-4", twoFactorEnabled && "@lg:grid-cols-2")}>
              <Field label={uiText("当前密码")}>
                <PasswordInput name="currentPassword" autoComplete="current-password" required />
              </Field>
              {twoFactorEnabled && (
                <Field label={uiText("双因素验证码")}>
                  <OneTimeCodeInput name="twoFactorCode" required />
                </Field>
              )}
            </div>
            <div className="flex justify-end">
              <Button
                type="submit"
                variant={linked ? "destructive" : "default"}
                disabled={disabled}
              >
                <Link2 className="h-4 w-4" />
                {link.isPending
                  ? uiText("正在跳转...")
                  : unlink.isPending
                    ? uiText("解除中...")
                    : linked
                      ? uiText("解除绑定")
                      : uiText("绑定 Linux.do")}
              </Button>
            </div>
          </form>
        )}
      </CardContent>
    </Card>
  )
}

function LimitBadge({ label, value, unit }: { label: string; value?: number; unit: string }) {
  useUiLanguage()

  return (
    <div className="min-w-0 rounded-lg bg-muted/50 px-3 py-2.5 @max-[41rem]:first:col-span-full @max-[41rem]:first:flex @max-[41rem]:first:items-baseline @max-[41rem]:first:justify-between">
      <div className="text-xs text-muted-foreground">{uiText(label)}</div>
      <div className="mt-1 flex flex-wrap items-baseline gap-x-1">
        <span className="min-w-0 wrap-anywhere text-base font-semibold tabular-nums tracking-tight">
          {value !== undefined && value > 0 ? value : uiText("不限")}
        </span>
        {value !== undefined && value > 0 && (
          <span className="text-xs text-muted-foreground">{uiText(unit)}</span>
        )}
      </div>
    </div>
  )
}
