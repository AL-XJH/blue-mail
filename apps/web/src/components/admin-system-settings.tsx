import { adminApi } from "@/lib/admin-api"
import { domainListState } from "@/lib/admin-cache"
import { setSiteIcon } from "@/lib/site-icon"
import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { authSessionGeneration } from "@/lib/auth-session"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { refreshAfterWrite } from "@/lib/query-cache"
import { displaySiteTitle } from "@/lib/constants"
import * as React from "react"
import { useIsMutating, useQuery, useQueryClient } from "@tanstack/react-query"
import { Download, Languages, Save, Send, Trash2, Upload } from "lucide-react"
import type {
  Domain,
  MailTemplate,
  SmtpTestOverrides,
  TranslateTestOverrides,
  SystemSettings,
  SystemSettingsPayload,
} from "@/lib/api-types"
import { cn, formatBytes, formatDateTime } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Separator } from "@/components/ui/separator"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import { Field, SelectField } from "@/components/admin-form-fields"
import { AdminRetryAlert, Empty } from "@/components/admin-fields"
import { usePageVisible } from "@/hooks/use-page-visible"
import { RootErrorBoundary } from "@/components/route-error-page"

const RegistrationInvitesPanel = React.lazy(() => import("@/components/admin-registration-invites"))
const loadAboutProject = () => import("@/components/admin-about")
const MailTemplatesPanel = React.lazy(() => import("@/components/admin-mail-templates"))
const MaildirSyncHealthCard = React.lazy(() => import("@/components/admin-maildir-health"))
const faviconKey = ["admin", "favicon"]
const logoPackKey = ["admin", "sender-logo-pack"]
const EMPTY_MAIL_TEMPLATES: MailTemplate[] = []
const mailDraftFields = [
  "mailRefreshSeconds",
  "translateAiBaseUrl",
  "translateAiModel",
  "translateAiPrompt",
] as const
type MailDraft = Partial<Record<(typeof mailDraftFields)[number], string>>

export default function SystemSettingsSection({
  settings: latestSettings,
}: {
  settings?: SystemSettings
}) {
  useUiLanguage()

  const [settings, setSettings] = React.useState<SystemSettings>()
  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const canSettingsView = hasPermission(user, "admin.settings.view")
  const canUpdateSettings = hasPermission(user, "admin.settings.update")
  // Invite codes and the Linux.do registration group are restricted to real super
  // administrators server-side, because both can grant permission groups. Gating on
  // identity rather than a permission keeps the UI from offering actions that always
  // return 403.
  const isSuperAdmin = user?.role === "admin"
  const canTestSMTP = hasPermission(user, "admin.settings.test_smtp")
  const canViewTemplates = hasPermission(user, "admin.templates.view")
  const canUpdateTemplates = hasPermission(user, "admin.templates.update")
  const canResetTemplates = hasPermission(user, "admin.templates.reset")
  const [settingsTab, setSettingsTab] = React.useState<
    | "base"
    | "smtp"
    | "storage"
    | "mail"
    | "telegram"
    | "externalImap"
    | "templates"
    | "security"
    | "about"
  >("base")
  const [templatesVisited, setTemplatesVisited] = React.useState(false)
  // 模板查询只在「模板」标签激活时启用；切走后 TanStack 缓存仍保留数据，
  // 隐藏挂载的 MailTemplatesPanel 继续拿到原 props，不会丢未保存编辑。
  const templates = useQuery({
    queryKey: ["admin", "mail-templates"],
    queryFn: adminApi.mailTemplates,
    enabled: canViewTemplates && settingsTab === "templates",
  })
  // 有未保存修改时待确认切换的目标标签（替代原生 window.confirm）。
  const [pendingSettingsTab, setPendingSettingsTab] = React.useState<typeof settingsTab | null>(
    null
  )
  const [smtpRequireTls, setSmtpRequireTls] = React.useState(false)
  const [allowInsecureHttp, setAllowInsecureHttp] = React.useState(true)
  const [openRegistration, setOpenRegistration] = React.useState(false)
  const [inviteRegistrationEnabled, setInviteRegistrationEnabled] = React.useState(false)
  const [twoFactorEnabled, setTwoFactorEnabled] = React.useState(false)
  const [turnstileEnabled, setTurnstileEnabled] = React.useState(false)
  const [linuxDoSSOEnabled, setLinuxDoSSOEnabled] = React.useState(false)
  const [linuxDoRegistrationEnabled, setLinuxDoRegistrationEnabled] = React.useState(false)
  const [linuxDoRegistrationGroupIds, setLinuxDoRegistrationGroupIds] = React.useState<string[]>([])
  // 后端允许 admin.permission_groups.view 或 admin.users.view 读分组列表；
  // 以前拿「Linux.do 注册开关」当权限门，只有 admin.settings.view 的委派账号
  // 一进设置页就会打出一条必然 403 的请求。
  const settingsPermissionGroups = useQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: ({ signal }) => adminApi.permissionGroups(signal),
    enabled:
      settingsTab === "security" &&
      isSuperAdmin &&
      linuxDoRegistrationEnabled &&
      (isSuperAdmin ||
        hasPermission(user, "admin.permission_groups.view") ||
        hasPermission(user, "admin.users.view")),
  })
  const [catchAllEnabled, setCatchAllEnabled] = React.useState(false)
  const [mailAutoRefresh, setMailAutoRefresh] = React.useState(true)
  const [userMailboxApplyEnabled, setUserMailboxApplyEnabled] = React.useState(false)
  const [userMailboxDomainIds, setUserMailboxDomainIds] = React.useState<string[]>([])
  const [externalImapEnabled, setExternalImapEnabled] = React.useState(false)
  const [externalImapAllowPrivateHosts, setExternalImapAllowPrivateHosts] = React.useState(false)
  const [mailTranslateEnabled, setMailTranslateEnabled] = React.useState(true)
  const [mailTranslateAuto, setMailTranslateAuto] = React.useState(false)
  const [telegramTranslateEnabled, setTelegramTranslateEnabled] = React.useState(true)
  const [translateProvider, setTranslateProvider] = React.useState("builtin")
  const [translateAiThinking, setTranslateAiThinking] =
    React.useState<SystemSettings["translateAiThinking"]>("default")
  const [telegramMiniAppEnabled, setTelegramMiniAppEnabled] = React.useState(true)
  const [telegramSummaryEnabled, setTelegramSummaryEnabled] = React.useState(false)
  const [summaryAiThinking, setSummaryAiThinking] =
    React.useState<SystemSettings["summaryAiThinking"]>("off")
  const faviconInput = React.useRef<HTMLInputElement>(null)
  // 上传和删除在页面重新挂载后仍互斥，离线操作不排队重放。
  const faviconBusy = useIsMutating({ mutationKey: faviconKey }) > 0
  const logoPackBusy = useIsMutating({ mutationKey: logoPackKey }) > 0
  const favicon = useCredentialMutation({
    mutationKey: faviconKey,
    mutationFn: ({ file, generation }: { file?: File; generation: number }) => {
      if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      return file ? adminApi.uploadFavicon(file) : adminApi.deleteFavicon()
    },
    onSuccess: (_, { file, generation }) => {
      if (generation !== authSessionGeneration()) return
      setSiteIcon(Boolean(file))
      toast({ title: uiText(file ? "网站图标已更新" : "网站图标已移除") })
    },
    onError: (error, { file, generation }) => {
      if (generation !== authSessionGeneration()) return
      toast({
        title: uiText(file ? "图标上传失败" : "移除图标失败"),
        description: errorMessage(error),
      })
    },
  })
  function changeFavicon(file?: File) {
    if (canUpdateSettings && !qc.isMutating({ mutationKey: faviconKey }))
      favicon.mutate({ file, generation: me.generation })
  }
  const logoPack = useQuery({
    queryKey: logoPackKey,
    queryFn: adminApi.senderLogoPack,
    enabled: canSettingsView && settingsTab === "base",
  })
  const [logoPackConfirmOpen, setLogoPackConfirmOpen] = React.useState(false)
  const [faviconDeleteConfirmOpen, setFaviconDeleteConfirmOpen] = React.useState(false)
  const logoPackUpdate = useCredentialMutation({
    mutationKey: logoPackKey,
    mutationFn: (generation: number) => {
      if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      return adminApi.updateSenderLogoPack()
    },
    onSettled: (_, __, generation) => {
      if (generation === authSessionGeneration()) void refreshAfterWrite(qc, logoPackKey)
    },
    onSuccess: (result, generation) => {
      if (generation !== authSessionGeneration()) return
      toast({
        title: uiText("品牌图标库已更新"),
        description: uiText("{0} · {1} 个文件 · {2} · {3}s", [
          result.version,
          result.files,
          formatBytes(result.bytes),
          (result.durationMs / 1000).toFixed(1),
        ]),
      })
    },
    onError: (error, generation) => {
      if (generation !== authSessionGeneration()) return
      toast({ title: uiText("图标库更新失败"), description: errorMessage(error) })
    },
  })
  const [mailDraft, setMailDraft] = React.useState<MailDraft>()
  const applySettingsState = React.useCallback((value?: SystemSettings, draft?: MailDraft) => {
    setMailDraft(draft)
    setSettings(value)
    if (!value) return
    setSmtpRequireTls(value.smtpRequireTls)
    setAllowInsecureHttp(value.allowInsecureHttp)
    setOpenRegistration(value.openRegistration)
    setInviteRegistrationEnabled(value.inviteRegistrationEnabled)
    setTwoFactorEnabled(value.twoFactorEnabled)
    setTurnstileEnabled(value.turnstileEnabled)
    setLinuxDoSSOEnabled(value.linuxDoSSOEnabled)
    setLinuxDoRegistrationEnabled(value.linuxDoRegistrationEnabled)
    setLinuxDoRegistrationGroupIds(value.linuxDoRegistrationGroupIds || [])
    setCatchAllEnabled(value.catchAllEnabled)
    setMailAutoRefresh(value.mailAutoRefresh)
    setUserMailboxApplyEnabled(value.userMailboxApplyEnabled)
    setUserMailboxDomainIds(value.userMailboxDomainIds || [])
    setExternalImapEnabled(value.externalImapEnabled)
    setExternalImapAllowPrivateHosts(value.externalImapAllowPrivateHosts)
    setMailTranslateEnabled(value.mailTranslateEnabled)
    setMailTranslateAuto(value.mailTranslateAuto ?? false)
    setTelegramTranslateEnabled(value.telegramTranslateEnabled)
    setTranslateProvider(value.translateProvider || "builtin")
    setTranslateAiThinking(value.translateAiThinking || "default")
    setTelegramMiniAppEnabled(value.telegramMiniAppEnabled ?? true)
    setTelegramSummaryEnabled(value.telegramSummaryEnabled ?? false)
    setSummaryAiThinking(value.summaryAiThinking || "off")
  }, [])
  const selectTab = React.useCallback(
    (tab: typeof settingsTab) => {
      if (tab === "templates") setTemplatesVisited(true)
      applySettingsState(latestSettings)
      setSettingsTab(tab)
    },
    [applySettingsState, latestSettings]
  )
  // 测试发送要读「屏幕上这份未保存的 SMTP 配置」，字段是非受控的，只能从表单里取。
  const settingsFormRef = React.useRef<HTMLFormElement>(null)
  // 仅在切换选项或保存失败时读取普通字段。保存中 fieldset 已禁用，FormData 读不到这些值。
  function readMailDraft() {
    const form = settingsFormRef.current
    if (!form || settingsTab !== "mail") return
    const draft = { ...mailDraft }
    for (const name of mailDraftFields) {
      const field = form.elements.namedItem(name)
      if (field instanceof HTMLInputElement || field instanceof HTMLTextAreaElement) {
        draft[name] = field.value
      }
    }
    return draft
  }
  // 服务端在锁内合并部分 POST。只传实际改动，避免读后再写覆盖并发修改，
  // 也避免保存前刷新共享查询导致输入框提前重挂载。
  function settingsChanges(form: FormData, base: SystemSettings) {
    const controls = {
      smtpRequireTls,
      allowInsecureHttp,
      openRegistration,
      inviteRegistrationEnabled,
      twoFactorEnabled,
      turnstileEnabled,
      linuxDoSSOEnabled,
      linuxDoRegistrationEnabled,
      linuxDoRegistrationGroupIds,
      catchAllEnabled,
      mailAutoRefresh,
      userMailboxApplyEnabled,
      userMailboxDomainIds,
      externalImapEnabled,
      externalImapAllowPrivateHosts,
      mailTranslateEnabled,
      mailTranslateAuto,
      telegramTranslateEnabled,
      translateProvider,
      translateAiThinking,
      telegramMiniAppEnabled,
      telegramSummaryEnabled,
      summaryAiThinking,
    } satisfies Partial<SystemSettingsPayload>
    const changes: Partial<SystemSettingsPayload> = {}
    for (const name of Object.keys(controls) as (keyof typeof controls)[]) {
      const value = controls[name]
      const same = Array.isArray(value)
        ? JSON.stringify(value) === JSON.stringify(base[name] ?? [])
        : value === base[name]
      if (!same) Object.assign(changes, { [name]: value })
    }
    for (const name of [
      "publicHostname",
      "publicBaseUrl",
      "siteTitle",
      "smtpHost",
      "smtpPort",
      "smtpUsername",
      "maildirRoot",
      "turnstileSiteKey",
      "linuxDoClientId",
      "reservedMailboxPrefixes",
      "externalImapGmailClientId",
      "externalImapOutlookClientId",
      "translateAiBaseUrl",
      "translateAiModel",
      "translateAiPrompt",
      "summaryAiBaseUrl",
      "summaryAiModel",
    ] as const) {
      const value = form.get(name)
      const original = name === "siteTitle" ? displaySiteTitle(base.siteTitle) : base[name]
      if (typeof value === "string" && value !== original) changes[name] = value
    }
    for (const name of [
      "maildirScanSeconds",
      "sessionTtlHours",
      "mailRefreshSeconds",
      "externalImapSyncSeconds",
    ] as const) {
      const value = form.get(name)
      if (value !== null && Number(value) !== base[name]) changes[name] = Number(value)
    }
    // 空密码表示保留。删除只走显式的 clearSecrets。
    for (const name of [
      "smtpPassword",
      "turnstileSecretKey",
      "linuxDoClientSecret",
      "externalImapSecretKey",
      "externalImapGmailClientSecret",
      "externalImapOutlookClientSecret",
      "translateAiKey",
      "summaryAiKey",
    ] as const) {
      const value = form.get(name)
      if (typeof value === "string" && value) changes[name] = value
    }
    const clearSecrets = form.getAll("clearSecrets").map(String)
    if (clearSecrets.length) changes.clearSecrets = clearSecrets
    return changes
  }
  function hasSettingsChanges(form: HTMLFormElement) {
    const data = new FormData(form)
    // 隐藏的草稿只参与未保存判断，不进入实际提交或数值校验。
    for (const [name, value] of Object.entries(mailDraft ?? {})) {
      if (!data.has(name)) data.set(name, value)
    }
    return settings && Object.keys(settingsChanges(data, settings)).length > 0
  }
  const saving = React.useRef(false)
  const [savedRevision, setSavedRevision] = React.useState(0)
  const save = useCredentialMutation({
    mutationFn: adminApi.updateSystemSettings,
    onSettled: () => {
      saving.current = false
    },
    onSuccess: (updated, changes) => {
      const key = ["admin", "settings"]
      void qc.cancelQueries({ queryKey: key, exact: true })
      qc.setQueryData(key, updated)
      applySettingsState(updated)
      setSavedRevision((value) => value + 1)
      void refreshAfterWrite(qc, ["admin", "maildir-sync", "health"])
      void refreshAfterWrite(qc, ["dns-records"])
      void refreshAfterWrite(qc, ["public-settings"])
      if (changes.publicBaseUrl !== undefined || changes.publicHostname !== undefined) {
        void refreshAfterWrite(qc, ["admin", "domain-certificate"])
      }
      if (
        changes.userMailboxApplyEnabled !== undefined ||
        changes.userMailboxDomainIds !== undefined ||
        changes.reservedMailboxPrefixes !== undefined
      ) {
        void refreshAfterWrite(qc, ["mailbox-apply-options"])
      }
      toast({ title: uiText("系统设置已保存") })
    },
    onError: (e) => {
      // 保存失败时开关停留在未持久化的位置会被当成「已生效」。回滚到当前
      // 服务端快照（不用 invalidate：那会重挂表单、丢掉其它标签的未保存编辑）。
      applySettingsState(settings, readMailDraft())
      toast({ title: uiText("保存失败"), description: errorMessage(e) })
    },
  })
  // 后台回读时保持正在编辑的表单及其差异基准，避免重挂载丢失输入，
  // 也避免把其他标签的新值当成本地修改。保存期间禁用的字段不会进入 FormData。
  const syncSettings = React.useEffectEvent(() => {
    const form = settingsFormRef.current
    if (
      latestSettings &&
      settings &&
      (saving.current || save.isPending || (form && hasSettingsChanges(form)))
    )
      return
    applySettingsState(latestSettings)
  })
  React.useLayoutEffect(() => {
    syncSettings()
  }, [latestSettings])
  // 更换已有密钥时，服务端返回的设置状态与脱敏提示可能完全相同。
  // 每次保存成功都重建设置字段，防止明文仍留在输入框并在下次保存时重发。
  const formKey = React.useMemo(
    () => JSON.stringify([savedRevision, settings]),
    [savedRevision, settings]
  )
  const tabs = React.useMemo<{ key: typeof settingsTab; label: string }[]>(
    () => [
      ...(canSettingsView
        ? [
            { key: "base" as const, label: "基础" },
            { key: "smtp" as const, label: "SMTP" },
            { key: "storage" as const, label: "存储" },
            { key: "mail" as const, label: "邮件" },
            { key: "telegram" as const, label: "Telegram 全站设置" },
            { key: "externalImap" as const, label: "外部 IMAP" },
          ]
        : []),
      ...(canViewTemplates ? [{ key: "templates" as const, label: "模板" }] : []),
      ...(canSettingsView ? [{ key: "security" as const, label: "安全" }] : []),
      { key: "about", label: "关于" },
    ],
    [canSettingsView, canViewTemplates]
  )
  React.useEffect(() => {
    if (tabs.some((tab) => tab.key === settingsTab)) return
    selectTab(tabs[0]?.key || "about")
  }, [settingsTab, tabs, selectTab])
  return (
    <form
      ref={settingsFormRef}
      onSubmit={(event) => {
        event.preventDefault()
        // Portal 内的独立表单也会沿 React 树冒泡，只有设置表单自己可以触发持久化。
        if (event.target !== event.currentTarget) return
        if (
          !canUpdateSettings ||
          !settings ||
          saving.current ||
          save.isPending ||
          settingsTab === "templates" ||
          settingsTab === "about"
        )
          return
        const form = new FormData(event.currentTarget)
        const problem = numericSettingProblem(form)
        if (problem) {
          toast({ title: uiText("设置未保存"), description: problem })
          return
        }
        const changes = settingsChanges(form, settings)
        // 关闭开关只会卸载目录，已编辑的选择仍可能随表单提交。
        if (
          changes.userMailboxDomainIds !== undefined ||
          (changes.userMailboxApplyEnabled && userMailboxDomainIds.length > 0)
        ) {
          const issue = applicationDomainProblem(domainListState(qc), userMailboxDomainIds)
          if (issue) {
            toast({
              title: uiText("设置未保存"),
              description: userMailboxApplyEnabled
                ? issue
                : uiText("请重新打开自助申请，核对开放域名后再保存"),
            })
            return
          }
        }
        saving.current = true
        save.mutate(changes)
      }}
      className="space-y-6"
    >
      <div className="flex flex-nowrap items-center gap-1 overflow-x-auto rounded-lg border border-border/70 bg-muted/40 p-1">
        {tabs.map((tab) => (
          <Button
            key={tab.key}
            type="button"
            variant={settingsTab === tab.key ? "default" : "ghost"}
            className={cn(
              "shrink-0 whitespace-nowrap",
              settingsTab !== tab.key && "text-muted-foreground hover:text-foreground"
            )}
            aria-pressed={settingsTab === tab.key}
            disabled={save.isPending}
            size="sm"
            onClick={(event) => {
              if (settingsTab === tab.key || saving.current) return
              // 与保存使用同一份差异，包含受控开关、下拉框和显式清除密钥。
              const form = event.currentTarget.form
              if (form && hasSettingsChanges(form)) {
                setPendingSettingsTab(tab.key)
                return
              }
              selectTab(tab.key)
            }}
          >
            {uiText(tab.label)}
          </Button>
        ))}
        <ConfirmDialog
          open={pendingSettingsTab !== null}
          title={uiText("当前标签有未保存的修改，切换会丢弃这些修改，继续？")}
          confirmText="丢弃并切换"
          destructive
          onOpenChange={(nextOpen) => {
            if (!nextOpen) setPendingSettingsTab(null)
          }}
          onConfirm={() => {
            if (pendingSettingsTab) selectTab(pendingSettingsTab)
            setPendingSettingsTab(null)
          }}
        />
      </div>

      {/* 设置字段仍随快照重挂载，避免未控输入框停在上一次的值；模板面板放到这个
          容器外面，否则保存设置触发的重挂载会把未保存的模板正文静默丢掉。 */}
      <fieldset key={formKey} disabled={save.isPending || !settings} className="min-w-0 space-y-6">
        {settingsTab === "base" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("站点信息")}</CardTitle>
              </CardHeader>
              <CardContent className="grid gap-4 md:grid-cols-2">
                <Field
                  name="siteTitle"
                  label={uiText("网站标题")}
                  defaultValue={displaySiteTitle(settings?.siteTitle)}
                  maxLength={80}
                />
                <Field
                  name="publicHostname"
                  label={uiText("公网主机名")}
                  defaultValue={settings?.publicHostname || ""}
                  placeholder="mail.example.com"
                />
                <Field
                  name="publicBaseUrl"
                  label={uiText("访问地址")}
                  defaultValue={settings?.publicBaseUrl || ""}
                  placeholder="https://mail.example.com"
                  required={false}
                />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("运行参数")}</CardTitle>
              </CardHeader>
              <CardContent className="grid gap-4 md:grid-cols-2">
                <Field
                  name="sessionTtlHours"
                  label={uiText("登录有效期小时")}
                  type="number"
                  min={1}
                  max={8760}
                  step={1}
                  defaultValue={String(settings?.sessionTtlHours || 168)}
                />
                <Field
                  name="maildirScanSeconds"
                  label={uiText("Maildir 扫描秒数")}
                  type="number"
                  min={1}
                  max={86400}
                  defaultValue={String(settings?.maildirScanSeconds || 5)}
                />
                <SwitchRow
                  label={uiText("允许 HTTP 调试")}
                  description={uiText("允许通过 HTTP 访问站点，仅用于本地调试。")}
                  checked={allowInsecureHttp}
                  onCheckedChange={setAllowInsecureHttp}
                  className="md:col-span-2"
                />
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("品牌图标库")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <p className="text-sm text-muted-foreground">
                  {logoPack.data?.installed
                    ? uiText("当前 {0}，{1} 个文件，{2}，更新于 {3}", [
                        logoPack.data.installed.version,
                        logoPack.data.installed.files,
                        formatBytes(logoPack.data.installed.bytes),
                        formatDateTime(logoPack.data.installed.appliedAt),
                      ])
                    : logoPack.data
                      ? uiText("目录内 {0} 个文件，尚未记录版本", [logoPack.data.files])
                      : logoPack.fetchStatus === "paused"
                        ? uiText("等待网络连接后读取图标库状态。")
                        : logoPack.isFetching
                          ? uiText("正在读取图标库状态...")
                          : logoPack.isError
                            ? uiText("未能读取图标库状态")
                            : uiText("尚未读取图标库状态")}
                </p>
                {logoPack.error ? (
                  <AdminRetryAlert
                    disabled={logoPack.isFetching || logoPack.fetchStatus === "paused"}
                    aria-busy={logoPack.isFetching}
                    onClick={() => void logoPack.refetch({ cancelRefetch: false })}
                  >
                    {logoPack.fetchStatus === "paused"
                      ? uiText("等待网络连接后重新读取图标库状态。")
                      : errorMessage(logoPack.error)}
                  </AdminRetryAlert>
                ) : null}
                {canUpdateSettings && (
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      type="button"
                      variant="outline"
                      className="min-w-0 max-w-full"
                      disabled={logoPackBusy}
                      onClick={() => setLogoPackConfirmOpen(true)}
                    >
                      <ActionLabel
                        icon={Download}
                        pendingText={logoPackBusy ? uiText("正在下载并解压...") : undefined}
                      >
                        {uiText("从 GitHub 下载并应用")}
                      </ActionLabel>
                    </Button>
                    <ConfirmDialog
                      open={logoPackConfirmOpen}
                      title={uiText("下载并应用图标包？")}
                      description={uiText(
                        "将覆盖同名图标，并删除新包中不存在的旧图标，此操作无法撤销。"
                      )}
                      confirmText={uiText("下载并应用")}
                      destructive
                      pending={logoPackBusy}
                      onOpenChange={setLogoPackConfirmOpen}
                      onConfirm={() => {
                        setLogoPackConfirmOpen(false)
                        if (!qc.isMutating({ mutationKey: logoPackKey }))
                          logoPackUpdate.mutate(me.generation)
                      }}
                    />
                  </div>
                )}
              </CardContent>
            </Card>
            {canUpdateSettings && (
              <Card>
                <CardHeader>
                  <CardTitle>{uiText("网站图标")}</CardTitle>
                </CardHeader>
                <CardContent>
                  <div className="flex flex-wrap items-center gap-2">
                    <Input
                      ref={faviconInput}
                      disabled={faviconBusy}
                      type="file"
                      accept=".ico,image/x-icon,image/vnd.microsoft.icon"
                      className="hidden"
                      aria-label={uiText("选择 ICO 文件")}
                      onChange={(event) => {
                        const file = event.currentTarget.files?.[0]
                        if (file) changeFavicon(file)
                        event.currentTarget.value = ""
                      }}
                    />
                    <Button
                      type="button"
                      variant="outline"
                      className="min-w-0 max-w-full"
                      disabled={faviconBusy}
                      onClick={() => faviconInput.current?.click()}
                    >
                      <ActionLabel
                        icon={Upload}
                        pendingText={faviconBusy ? uiText("处理中...") : undefined}
                      >
                        {uiText("上传 ICO")}
                      </ActionLabel>
                    </Button>
                    <Button
                      type="button"
                      variant="destructive"
                      size="icon"
                      aria-label={uiText("移除网站图标")}
                      title={uiText("移除网站图标")}
                      disabled={faviconBusy}
                      onClick={() => setFaviconDeleteConfirmOpen(true)}
                    >
                      <Trash2 aria-hidden="true" />
                    </Button>
                    <ConfirmDialog
                      open={faviconDeleteConfirmOpen}
                      title={uiText("移除网站图标？")}
                      description={uiText("移除后将恢复为默认图标。")}
                      confirmText={uiText("移除")}
                      destructive
                      pending={faviconBusy}
                      onOpenChange={setFaviconDeleteConfirmOpen}
                      onConfirm={() => {
                        setFaviconDeleteConfirmOpen(false)
                        changeFavicon()
                      }}
                    />
                  </div>
                </CardContent>
              </Card>
            )}
          </div>
        )}

        {settingsTab === "smtp" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <div className="flex flex-wrap items-center justify-between gap-3 wrap-anywhere">
                  <CardTitle>{uiText("发信服务器")}</CardTitle>
                  {canTestSMTP && (
                    <TestSMTPDialog
                      disabled={!settings}
                      overrides={() =>
                        smtpTestOverrides(settingsFormRef.current, settings, smtpRequireTls)
                      }
                    />
                  )}
                </div>
              </CardHeader>
              <CardContent className="space-y-4">
                <div className="rounded-lg border border-border/70 bg-muted/30 p-4 text-sm text-muted-foreground">
                  <div className="font-medium text-foreground">
                    {uiText("当前默认：内置 Postfix")}
                  </div>
                  <div>
                    {uiText(
                      "Host 填 127.0.0.1、端口 25、用户名/密码留空、强制 TLS 关闭。这里的“强制 TLS”仅用于外部 SMTP 中继（587 STARTTLS 或 465 TLS）。"
                    )}
                  </div>
                </div>
                <div className="grid gap-4 md:grid-cols-2">
                  <Field
                    name="smtpHost"
                    label={uiText("发信主机")}
                    defaultValue={settings?.smtpHost || ""}
                    placeholder="127.0.0.1"
                    maxLength={253}
                    required={false}
                  />
                  <Field
                    name="smtpPort"
                    label={uiText("发信端口")}
                    type="number"
                    min={1}
                    max={65535}
                    step={1}
                    defaultValue={settings?.smtpPort || "25"}
                  />
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("中继认证")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-4">
                <div className="grid gap-4 md:grid-cols-2">
                  <Field
                    name="smtpUsername"
                    label={uiText("中继用户名（内置 Postfix 留空）")}
                    defaultValue={settings?.smtpUsername || ""}
                    autoComplete="off"
                    required={false}
                  />
                  <SecretField
                    name="smtpPassword"
                    autoComplete="new-password"
                    isSet={settings?.smtpPasswordSet}
                    hint={settings?.smtpPasswordHint}
                    label={
                      settings?.smtpPasswordSet
                        ? uiText("中继密码")
                        : uiText("中继密码（内置 Postfix 留空）")
                    }
                    type="password"
                    required={false}
                  />
                  <SwitchRow
                    label={uiText("外部中继强制 TLS")}
                    description={uiText("外部中继使用 STARTTLS（587）或 TLS（465）。")}
                    checked={smtpRequireTls}
                    onCheckedChange={setSmtpRequireTls}
                    className="md:col-span-2"
                  />
                </div>
              </CardContent>
            </Card>
          </div>
        )}

        {settingsTab === "storage" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("存储设置")}</CardTitle>
              </CardHeader>
              <CardContent>
                <div className="rounded-lg bg-muted/30 p-4">
                  <Field
                    name="maildirRoot"
                    label={uiText("Maildir 根目录")}
                    defaultValue={settings?.maildirRoot || ""}
                    required={false}
                  />
                </div>
              </CardContent>
            </Card>
            {canSettingsView && <MaildirHealthSection fallbackRoot={settings?.maildirRoot || ""} />}
          </div>
        )}

        {settingsTab === "mail" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("收件设置")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("无人收件")}
                  description={uiText("发往本域不存在地址的邮件仍会收下，不直接退信。")}
                  checked={catchAllEnabled}
                  onCheckedChange={setCatchAllEnabled}
                />
                <Separator className="my-2" />
                <SwitchRow
                  label={uiText("用户自助申请邮箱")}
                  description={uiText("允许用户在自己可用的域名下创建邮箱。")}
                  checked={userMailboxApplyEnabled}
                  onCheckedChange={setUserMailboxApplyEnabled}
                />
                {userMailboxApplyEnabled && (
                  <div className="space-y-5 rounded-lg bg-muted/30 p-4">
                    <ApplicationDomains
                      selected={userMailboxDomainIds}
                      onChange={setUserMailboxDomainIds}
                    />
                    <div className="space-y-2">
                      <Label>{uiText("禁止前缀")}</Label>
                      <Textarea
                        name="reservedMailboxPrefixes"
                        defaultValue={settings?.reservedMailboxPrefixes || ""}
                        className="min-h-28 font-mono text-sm"
                      />
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("列表刷新")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("自动刷新")}
                  description={uiText("邮件列表按设定间隔自动刷新。")}
                  checked={mailAutoRefresh}
                  onCheckedChange={(enabled) => {
                    setMailDraft(readMailDraft())
                    setMailAutoRefresh(enabled)
                  }}
                />
                {mailAutoRefresh && (
                  <div className="rounded-lg bg-muted/30 p-4">
                    <Field
                      name="mailRefreshSeconds"
                      label={uiText("刷新间隔秒数")}
                      type="number"
                      min={5}
                      max={3600}
                      defaultValue={
                        mailDraft?.mailRefreshSeconds ?? String(settings?.mailRefreshSeconds || 30)
                      }
                    />
                  </div>
                )}
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("邮件翻译")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("启用邮件翻译")}
                  description={uiText("在邮件详情中提供翻译入口。")}
                  checked={mailTranslateEnabled}
                  onCheckedChange={(enabled) => {
                    setMailDraft(readMailDraft())
                    setMailTranslateEnabled(enabled)
                  }}
                />
                {mailTranslateEnabled && (
                  <div className="space-y-5 rounded-lg bg-muted/30 p-4">
                    <SwitchRow
                      bare
                      label={uiText("外文邮件自动翻译")}
                      description={uiText("打开邮件详情时自动翻译为界面语言；默认关闭。")}
                      checked={mailTranslateAuto}
                      onCheckedChange={setMailTranslateAuto}
                    />
                    <SelectField
                      label="翻译引擎"
                      value={translateProvider}
                      onValueChange={(provider) => {
                        setMailDraft(readMailDraft())
                        setTranslateProvider(provider)
                      }}
                      items={[
                        ["builtin", "内置免费接口（无需配置）"],
                        ["ai", "AI 翻译（OpenAI 兼容接口）"],
                      ]}
                    />
                    {translateProvider === "ai" && (
                      <div className="space-y-5">
                        <Field
                          name="translateAiBaseUrl"
                          label="AI 接口地址"
                          placeholder="https://api.openai.com/v1"
                          defaultValue={
                            mailDraft?.translateAiBaseUrl ?? settings?.translateAiBaseUrl ?? ""
                          }
                          required={false}
                        />
                        <SecretField
                          name="translateAiKey"
                          label="AI API Key"
                          isSet={settings?.translateAiKeySet}
                          hint={settings?.translateAiKeyHint}
                          type="password"
                        />
                        <Field
                          name="translateAiModel"
                          label="模型名"
                          placeholder="gpt-4o-mini"
                          defaultValue={
                            mailDraft?.translateAiModel ?? settings?.translateAiModel ?? ""
                          }
                          required={false}
                        />
                        <SelectField
                          label="思考模式"
                          value={translateAiThinking}
                          onValueChange={(value) =>
                            setTranslateAiThinking(value as SystemSettings["translateAiThinking"])
                          }
                          items={[
                            ["default", "接口默认"],
                            ["on", "开启思考"],
                            ["off", "关闭思考"],
                          ]}
                        />
                        <div className="space-y-2">
                          <Label>{uiText("翻译提示词")}</Label>
                          <Textarea
                            name="translateAiPrompt"
                            defaultValue={
                              mailDraft?.translateAiPrompt ?? settings?.translateAiPrompt ?? ""
                            }
                            placeholder={uiText("留空使用默认提示词")}
                            className="min-h-28 font-mono text-sm"
                          />
                        </div>
                      </div>
                    )}
                    <div className="flex flex-wrap items-center justify-between gap-2 wrap-anywhere">
                      <p className="text-sm text-muted-foreground">
                        {uiText(
                          "内置引擎走公共免费接口，可能限流；AI 引擎用自己的模型，质量与速度更稳。AI 未配置好时会自动退回内置引擎。"
                        )}
                      </p>
                      <TestTranslateButton
                        disabled={!settings}
                        overrides={() =>
                          translateTestOverrides(
                            settingsFormRef.current,
                            settings,
                            translateProvider,
                            translateAiThinking
                          )
                        }
                      />
                    </div>
                  </div>
                )}
              </CardContent>
            </Card>
          </div>
        )}

        {settingsTab === "telegram" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("Telegram Mini App")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("启用 Mini App")}
                  description={uiText(
                    "关闭后 /tg 不再接受 initData 换会话，机器人菜单按钮也退回默认；已登录的普通网页会话不受影响。"
                  )}
                  checked={telegramMiniAppEnabled}
                  onCheckedChange={setTelegramMiniAppEnabled}
                />
                <p className="text-sm leading-relaxed text-muted-foreground">
                  {uiText(
                    "启用前需要在 BotFather 里为机器人配置 Mini App 域名（例如 mail.example.com），否则 Telegram 会拒绝打开 /tg。"
                  )}
                </p>
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>{uiText("推送翻译")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("Telegram 推送自动翻译")}
                  description={uiText(
                    "推送到 Telegram 的通知自动翻译。需先在「邮件」页开启「启用邮件翻译」。"
                  )}
                  checked={telegramTranslateEnabled}
                  onCheckedChange={setTelegramTranslateEnabled}
                />
              </CardContent>
            </Card>

            <Card>
              <CardHeader>
                <CardTitle>{uiText("AI 摘要")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-4">
                <SwitchRow
                  label={uiText("启用推送摘要")}
                  description={uiText(
                    "在 Telegram 推送卡片上显示「摘要」按钮。摘要使用下面这套独立的 AI 配置，与邮件翻译互不影响。"
                  )}
                  checked={telegramSummaryEnabled}
                  onCheckedChange={setTelegramSummaryEnabled}
                />
                {telegramSummaryEnabled && (
                  <div className="space-y-5 rounded-lg bg-muted/30 p-4">
                    <Field
                      name="summaryAiBaseUrl"
                      label="摘要 AI 接口地址"
                      placeholder="https://api.openai.com/v1"
                      defaultValue={settings?.summaryAiBaseUrl || ""}
                      required={false}
                    />
                    <SecretField
                      name="summaryAiKey"
                      label="摘要 API Key"
                      isSet={settings?.summaryAiKeySet}
                      hint={settings?.summaryAiKeyHint}
                      type="password"
                    />
                    <Field
                      name="summaryAiModel"
                      label="摘要模型名"
                      placeholder="gpt-4o-mini"
                      defaultValue={settings?.summaryAiModel || ""}
                      required={false}
                    />
                    <SelectField
                      label="思考模式"
                      value={summaryAiThinking}
                      onValueChange={(value) =>
                        setSummaryAiThinking(value as SystemSettings["summaryAiThinking"])
                      }
                      items={[
                        ["default", "接口默认"],
                        ["on", "开启思考"],
                        ["off", "关闭思考"],
                      ]}
                    />
                    <p className="text-sm text-muted-foreground">
                      {uiText(
                        "接口地址留空时使用默认 OpenAI 兼容端点；摘要只取正文前 6000 字，输出 2-4 行中文要点。"
                      )}
                    </p>
                  </div>
                )}
              </CardContent>
            </Card>
          </div>
        )}

        {settingsTab === "externalImap" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("接入开关")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("启用外部 IMAP")}
                  description={uiText(
                    "允许用户接入外部邮箱；关闭后用户端隐藏入口，相关后端接口也会返回禁用。"
                  )}
                  checked={externalImapEnabled}
                  onCheckedChange={setExternalImapEnabled}
                />
              </CardContent>
            </Card>
            {externalImapEnabled && (
              <>
                <Card>
                  <CardHeader>
                    <CardTitle>{uiText("同步与加密")}</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    <div className="grid gap-4 md:grid-cols-2">
                      <SecretField
                        name="externalImapSecretKey"
                        isSet={settings?.externalImapSecretSet}
                        hint={settings?.externalImapSecretHint}
                        label={uiText("密码加密密钥")}
                        type="password"
                        required={!settings?.externalImapSecretSet}
                      />
                      <Field
                        name="externalImapSyncSeconds"
                        label={uiText("后台同步间隔秒数")}
                        type="number"
                        min={30}
                        max={86400}
                        defaultValue={String(settings?.externalImapSyncSeconds || 300)}
                      />
                    </div>
                    <SwitchRow
                      bare
                      label={uiText("允许 localhost / 内网 / link-local IMAP 主机")}
                      description={uiText("仅用于调试；开启后可能访问内网地址。")}
                      checked={externalImapAllowPrivateHosts}
                      onCheckedChange={setExternalImapAllowPrivateHosts}
                    />
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader>
                    <CardTitle>Gmail OAuth2</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    <p className="text-xs text-muted-foreground">
                      {uiText("回调地址：{0}/api/external-imap-oauth/gmail/callback", [
                        (settings?.publicBaseUrl || "${BLUE_MAIL_PUBLIC_BASE_URL}").replace(
                          /\/$/,
                          ""
                        ),
                      ])}
                    </p>
                    <div className="grid gap-4 md:grid-cols-2">
                      <Field
                        name="externalImapGmailClientId"
                        label={uiText("Gmail 客户端 ID")}
                        defaultValue={settings?.externalImapGmailClientId || ""}
                        required={false}
                      />
                      <SecretField
                        name="externalImapGmailClientSecret"
                        isSet={settings?.externalImapGmailClientSecretSet}
                        hint={settings?.externalImapGmailClientSecretHint}
                        label="Gmail Client Secret"
                        type="password"
                        required={false}
                      />
                    </div>
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader>
                    <CardTitle>Microsoft 365 / Outlook OAuth2</CardTitle>
                  </CardHeader>
                  <CardContent className="space-y-4">
                    <p className="text-xs text-muted-foreground">
                      {uiText("回调地址：{0}/api/external-imap-oauth/outlook/callback", [
                        (settings?.publicBaseUrl || "${BLUE_MAIL_PUBLIC_BASE_URL}").replace(
                          /\/$/,
                          ""
                        ),
                      ])}
                    </p>
                    <div className="grid gap-4 md:grid-cols-2">
                      <Field
                        name="externalImapOutlookClientId"
                        label={uiText("Outlook 客户端 ID")}
                        defaultValue={settings?.externalImapOutlookClientId || ""}
                        required={false}
                      />
                      <SecretField
                        name="externalImapOutlookClientSecret"
                        isSet={settings?.externalImapOutlookClientSecretSet}
                        hint={settings?.externalImapOutlookClientSecretHint}
                        label="Outlook Client Secret"
                        type="password"
                        required={false}
                      />
                    </div>
                  </CardContent>
                </Card>
              </>
            )}
          </div>
        )}

        {settingsTab === "security" && (
          <div className="space-y-6">
            <Card>
              <CardHeader>
                <CardTitle>{uiText("注册设置")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("开放注册")}
                  description={uiText("允许访客自行注册普通账号。")}
                  checked={openRegistration}
                  onCheckedChange={setOpenRegistration}
                />
                <SwitchRow
                  label={uiText("邀请码注册")}
                  description={uiText(
                    "普通注册关闭时，用户可凭有效邀请码注册；两者都关闭时不允许普通账号注册。"
                  )}
                  checked={inviteRegistrationEnabled}
                  onCheckedChange={setInviteRegistrationEnabled}
                />
              </CardContent>
            </Card>
            {isSuperAdmin && (
              <Card>
                <CardContent className="pt-6">
                  <React.Suspense
                    fallback={<Empty state="loading" text={uiText("正在加载邀请码...")} />}
                  >
                    <RegistrationInvitesPanel />
                  </React.Suspense>
                </CardContent>
              </Card>
            )}
            <Card>
              <CardHeader>
                <CardTitle>{uiText("登录保护")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <SwitchRow
                  label={uiText("双因素认证 (2FA)")}
                  description={uiText("登录时要求输入动态验证码，作为密码之外的第二重验证。")}
                  checked={twoFactorEnabled}
                  onCheckedChange={setTwoFactorEnabled}
                />
                <SwitchRow
                  label="Cloudflare Turnstile"
                  description={uiText("注册与登录前进行 Cloudflare 人机验证。")}
                  checked={turnstileEnabled}
                  onCheckedChange={setTurnstileEnabled}
                />
                {turnstileEnabled && (
                  <div className="grid gap-4 rounded-lg bg-muted/30 p-4 md:grid-cols-2">
                    <Field
                      name="turnstileSiteKey"
                      label={uiText("站点密钥")}
                      defaultValue={settings?.turnstileSiteKey || ""}
                      required
                    />
                    <SecretField
                      name="turnstileSecretKey"
                      isSet={settings?.turnstileSecretSet}
                      hint={settings?.turnstileSecretHint}
                      label="Secret Key"
                      type="password"
                      required={!settings?.turnstileSecretSet}
                    />
                  </div>
                )}
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{uiText("第三方登录")}</CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <p className="px-1 text-xs text-muted-foreground">
                  {uiText("关闭 SSO 不会删除用户已有的 Linux.do 绑定。")}
                </p>
                <div className="space-y-3">
                  <SwitchRow
                    label={uiText("启用 Linux.do 登录")}
                    description={uiText("允许使用 Linux.do 账号登录本站。")}
                    checked={linuxDoSSOEnabled}
                    onCheckedChange={setLinuxDoSSOEnabled}
                  />
                  <SwitchRow
                    label={uiText("允许 Linux.do 用户注册本站账号")}
                    description={uiText("首次 Linux.do 登录时自动创建本站账号。")}
                    checked={linuxDoRegistrationEnabled}
                    onCheckedChange={setLinuxDoRegistrationEnabled}
                  />
                  {linuxDoRegistrationEnabled && isSuperAdmin && (
                    <div className="space-y-2 rounded-lg bg-muted/30 p-4">
                      <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
                        <Label>{uiText("Linux.do 注册后加入的用户组")}</Label>
                        <span className="text-xs text-muted-foreground">
                          {uiText("留空则仅普通用户")}
                        </span>
                      </div>
                      <Select
                        value={linuxDoRegistrationGroupIds[0] || "none"}
                        onValueChange={(value) =>
                          setLinuxDoRegistrationGroupIds(value === "none" ? [] : [value])
                        }
                      >
                        <SelectTrigger aria-label={uiText("Linux.do 注册后加入的用户组")}>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="none">{uiText("默认用户组")}</SelectItem>
                          {(settingsPermissionGroups.data?.items || [])
                            .filter(
                              (item) =>
                                item.id !== "pg_super_admin" && item.id !== "pg_regular_user"
                            )
                            .map((item) => (
                              <SelectItem key={item.id} value={item.id}>
                                {item.name}
                              </SelectItem>
                            ))}
                        </SelectContent>
                      </Select>
                    </div>
                  )}
                  <div className="space-y-4 rounded-lg bg-muted/30 p-4">
                    <div className="grid gap-4 md:grid-cols-2">
                      <Field
                        name="linuxDoClientId"
                        label={uiText("客户端 ID")}
                        defaultValue={settings?.linuxDoClientId || ""}
                        required={linuxDoSSOEnabled}
                      />
                      <SecretField
                        name="linuxDoClientSecret"
                        autoComplete="new-password"
                        isSet={settings?.linuxDoClientSecretSet}
                        label="Client Secret"
                        hint={settings?.linuxDoClientSecretHint}
                        type="password"
                        required={linuxDoSSOEnabled && !settings?.linuxDoClientSecretSet}
                      />
                    </div>
                    <Field
                      name="linuxDoCallbackUrl"
                      label={uiText("回调地址")}
                      value={settings?.linuxDoCallbackUrl || ""}
                      readOnly
                      required={false}
                    />
                  </div>
                </div>
              </CardContent>
            </Card>
          </div>
        )}
      </fieldset>

      {canViewTemplates && templatesVisited && (
        // 保持挂载：模板正文是长 HTML，切到别的标签就卸载会把未保存内容静默丢掉。
        <div className={settingsTab === "templates" ? "" : "hidden"}>
          <React.Suspense fallback={<Empty state="loading" text={uiText("加载中...")} />}>
            <MailTemplatesPanel
              templates={templates.data?.items || EMPTY_MAIL_TEMPLATES}
              loading={templates.isLoading}
              error={templates.isError}
              canUpdate={canUpdateTemplates}
              canReset={canResetTemplates}
            />
          </React.Suspense>
        </div>
      )}

      {settingsTab === "about" && <AboutProjectSection />}

      {settingsTab !== "about" && settingsTab !== "templates" && canUpdateSettings && (
        <div className="flex justify-end">
          <Button
            type="submit"
            className="min-w-0 max-w-full"
            disabled={save.isPending || !settings}
          >
            <ActionLabel icon={Save} pendingText={save.isPending ? uiText("保存中...") : undefined}>
              {uiText("保存设置")}
            </ActionLabel>
          </Button>
        </div>
      )}
    </form>
  )
}

function AboutProjectSection() {
  const [module, setModule] = React.useState(() => ({
    Content: React.lazy(loadAboutProject),
    attempt: 0,
  }))
  const Content = module.Content
  return (
    <RootErrorBoundary
      resetKey={String(module.attempt)}
      fallback={
        <Card>
          <CardContent className="p-6">
            <AdminRetryAlert
              onClick={() =>
                setModule((current) => ({
                  Content: React.lazy(loadAboutProject),
                  attempt: current.attempt + 1,
                }))
              }
            >
              {uiText("加载失败，请重试。")}
            </AdminRetryAlert>
          </CardContent>
        </Card>
      }
    >
      <React.Suspense fallback={<Empty state="loading" text={uiText("加载中...")} />}>
        <Content />
      </React.Suspense>
    </RootErrorBoundary>
  )
}

// 轮询只更新健康卡片。进入存储标签时并行请求数据和组件分块，离开即停止轮询。
function MaildirHealthSection({ fallbackRoot }: { fallbackRoot: string }) {
  const qc = useQueryClient()
  const isPageVisible = usePageVisible(() => {
    void qc.refetchQueries(
      { queryKey: ["admin", "maildir-sync", "health"], type: "active" },
      { cancelRefetch: false }
    )
  })
  const maildirHealth = useQuery({
    queryKey: ["admin", "maildir-sync", "health"],
    queryFn: adminApi.maildirSyncHealth,
    refetchInterval: (query) =>
      isPageVisible && query.state.data?.running
        ? query.state.status === "error"
          ? 30_000
          : 2000
        : false,
  })
  return (
    <React.Suspense fallback={<Empty state="loading" text={uiText("正在读取同步状态...")} />}>
      <MaildirSyncHealthCard
        health={maildirHealth.data}
        loading={maildirHealth.isLoading}
        error={maildirHealth.error}
        onRefresh={() => maildirHealth.refetch({ cancelRefetch: false })}
        refreshing={maildirHealth.isFetching}
        updatedAt={maildirHealth.dataUpdatedAt}
        fallbackRoot={fallbackRoot}
      />
    </React.Suspense>
  )
}

function applicationDomainProblem(state: ReturnType<typeof domainListState>, selected: string[]) {
  if (
    state?.status !== "success" ||
    state.fetchStatus !== "idle" ||
    state.isInvalidated ||
    !Array.isArray(state.data?.items)
  )
    return uiText("请等待开放域名列表加载成功后再保存")
  const active = new Set<string>()
  for (const domain of state.data.items) {
    if (domain.status === "active") active.add(domain.id)
  }
  if (selected.some((id) => !active.has(id)))
    return uiText("请取消勾选已移除或停用的开放域名后再保存")
}

function ApplicationDomains({
  selected,
  onChange,
}: {
  selected: string[]
  onChange: React.Dispatch<React.SetStateAction<string[]>>
}) {
  const query = useQuery({
    queryKey: ["admin", "domains"],
    queryFn: ({ signal }) => adminApi.domains(signal),
    staleTime: 0,
    refetchOnWindowFocus: true,
  })
  const selectedIds = new Set(selected)
  const domains = Array.isArray(query.data?.items) ? query.data.items : undefined
  const ready = query.isSuccess && query.fetchStatus === "idle" && !!domains
  const rows = new Map<string, Domain | undefined>()
  for (const domain of domains ?? []) rows.set(domain.id, domain)
  // 只用成功读完的目录判定缺失，不自动删除草稿或已保存的选择。
  if (ready) {
    for (const id of selectedIds) {
      if (!rows.has(id)) rows.set(id, undefined)
    }
  }
  return (
    <div className="space-y-3">
      <Label>{uiText("开放域名")}</Label>
      <div className="grid gap-2 md:grid-cols-2">
        {Array.from(rows, ([id, domain]) => {
          const checked = selectedIds.has(id)
          const unavailable = domain?.status !== "active"
          const disabled = !ready || (unavailable && !checked)
          return (
            <label
              key={id}
              className={cn(
                "flex min-h-11 items-center gap-3 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 transition-colors",
                disabled ? "cursor-not-allowed opacity-50" : "hover:bg-muted/40"
              )}
            >
              <Checkbox
                checked={checked}
                disabled={disabled}
                onCheckedChange={(value) =>
                  onChange((items) =>
                    value === true
                      ? Array.from(new Set([...items, id]))
                      : items.filter((item) => item !== id)
                  )
                }
              />
              <span
                className={cn(
                  "min-w-0 text-sm font-medium wrap-anywhere",
                  checked && unavailable && "text-destructive"
                )}
              >
                {domain?.name ?? id}
                {unavailable && uiText(domain ? "（已停用）" : "（已移除）")}
              </span>
            </label>
          )
        })}
      </div>
      {query.isError || (query.isSuccess && !domains) ? (
        <AdminRetryAlert disabled={query.isFetching} onClick={() => void query.refetch()}>
          {uiText("域名列表加载失败")}
        </AdminRetryAlert>
      ) : !ready ? (
        <p role="status">{uiText("加载中...")}</p>
      ) : (
        rows.size === 0 && <Empty text={uiText("暂无域名")} />
      )}
    </div>
  )
}

// 把设置页里尚未保存的 SMTP 改动摘出来：只有真的和已保存值不同的字段才传，
// 否则普通管理员（无覆盖权限）连「没改任何东西的测试发送」都会被拒。
function smtpTestOverrides(
  form: HTMLFormElement | null,
  settings: SystemSettings | null | undefined,
  requireTls: boolean
): SmtpTestOverrides {
  if (!form || !settings) return {}
  const data = new FormData(form)
  const overrides: SmtpTestOverrides = {}
  const read = (name: string) => String(data.get(name) ?? "").trim()
  const host = read("smtpHost")
  if (host !== (settings.smtpHost || "")) overrides.smtpHost = host
  const port = read("smtpPort")
  if (port !== (settings.smtpPort || "")) overrides.smtpPort = port
  const username = read("smtpUsername")
  if (username !== (settings.smtpUsername || "")) overrides.smtpUsername = username
  // 密码框永远不回填，非空即视为「这次改成了新密码」。
  const password = String(data.get("smtpPassword") ?? "")
  if (password !== "") overrides.smtpPassword = password
  if (requireTls !== settings.smtpRequireTls) overrides.smtpRequireTls = requireTls
  return overrides
}

// 把设置页里尚未保存的翻译改动摘出来：只有真的和已保存值不同的字段才传，
// 普通管理员（无覆盖权限）连「没改任何东西的测试翻译」都不会被拒。
function translateTestOverrides(
  form: HTMLFormElement | null,
  settings: SystemSettings | null | undefined,
  provider: string,
  thinking: SystemSettings["translateAiThinking"]
): TranslateTestOverrides {
  if (!form || !settings) return {}
  const overrides: TranslateTestOverrides = {}
  if (provider !== (settings.translateProvider || "builtin")) overrides.provider = provider
  if (provider !== "ai") return overrides

  const data = new FormData(form)
  const read = (name: string) => String(data.get(name) ?? "").trim()
  const baseUrl = read("translateAiBaseUrl")
  if (baseUrl !== (settings.translateAiBaseUrl || "")) overrides.translateAiBaseUrl = baseUrl
  const key = String(data.get("translateAiKey") ?? "")
  if (key.trim() !== "") overrides.translateAiKey = key.trim()
  const model = read("translateAiModel")
  if (model !== (settings.translateAiModel || "")) overrides.translateAiModel = model
  const prompt = String(data.get("translateAiPrompt") ?? "")
  if (prompt !== (settings.translateAiPrompt || "")) overrides.translateAiPrompt = prompt
  if (thinking !== (settings.translateAiThinking || "default"))
    overrides.translateAiThinking = thinking
  return overrides
}

function TestTranslateButton({
  disabled,
  overrides,
}: {
  disabled?: boolean
  overrides: () => TranslateTestOverrides
}) {
  useUiLanguage()

  const test = useCredentialMutation({
    mutationFn: () => adminApi.testTranslate(overrides()),
    onSuccess: (result) => {
      toast({
        title: uiText("翻译测试成功"),
        description: `${result.provider === "ai" ? uiText("AI翻译") : uiText("谷歌翻译")}：${result.translatedText}`,
      })
    },
    onError: (e) => toast({ title: uiText("翻译测试失败"), description: errorMessage(e) }),
  })
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      className="min-w-0 max-w-full"
      disabled={disabled || test.isPending}
      onClick={() => test.mutate()}
    >
      <ActionLabel icon={Languages} pendingText={test.isPending ? uiText("测试中...") : undefined}>
        {uiText("测试翻译")}
      </ActionLabel>
    </Button>
  )
}

function TestSMTPDialog({
  disabled,
  overrides,
}: {
  disabled?: boolean
  overrides?: () => SmtpTestOverrides
}) {
  useUiLanguage()

  const [open, setOpen] = React.useState(false)
  const sending = React.useRef(false)
  const test = useCredentialMutation({
    onSettled: () => {
      sending.current = false
    },
    mutationFn: (form: FormData) =>
      adminApi.testSmtp(String(form.get("to") || ""), overrides ? overrides() : undefined),
    onSuccess: () => {
      setOpen(false)
      toast({ title: uiText("测试邮件已发送") })
    },
    onError: (e) => toast({ title: uiText("发送失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && sending.current) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="min-w-0 max-w-full"
          disabled={disabled}
        >
          <ActionLabel icon={Send}>{uiText("测试发送")}</ActionLabel>
        </Button>
      </DialogTrigger>
      <DialogContent closeDisabled={test.isPending} aria-busy={test.isPending}>
        <DialogHeader>
          <DialogTitle>{uiText("SMTP 测试发送")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            event.stopPropagation()
            if (disabled || sending.current) return
            sending.current = true
            test.mutate(new FormData(event.currentTarget))
          }}
        >
          <Field
            name="to"
            label={uiText("收件邮箱")}
            type="email"
            placeholder="test@example.com"
            disabled={test.isPending}
          />
          <DialogFooter>
            <Button className="min-w-0 max-w-full" disabled={test.isPending}>
              <ActionLabel
                icon={Send}
                pendingText={test.isPending ? uiText("发送中...") : undefined}
              >
                {uiText("发送")}
              </ActionLabel>
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// 保存前先校验当前标签页里实际提交的字段，非法值直接拦住并说明是哪个字段。
function numericSettingProblem(form: FormData): string | null {
  const fields: [string, string][] = [
    ["sessionTtlHours", "登录有效期小时"],
    ["maildirScanSeconds", "Maildir 扫描秒数"],
    ["mailRefreshSeconds", "邮件刷新秒数"],
    ["externalImapSyncSeconds", "外部 IMAP 同步秒数"],
  ]
  for (const [name, label] of fields) {
    const raw = form.get(name)
    if (raw === null) continue
    const text = String(raw).trim()
    const n = text === "" ? NaN : Number(text)
    if (!Number.isInteger(n) || n <= 0) return `${label}必须是正整数`
  }
  return null
}
// 开关行与 /profile「界面设置」同一版型：浅灰圆角块 + 左侧标题/说明 + 右侧开关。
// bare 只用于开关与其依赖配置需要同处一个灰框时，避免灰框套灰框。
function SwitchRow({
  label,
  description,
  checked,
  onCheckedChange,
  className = "",
  bare = false,
}: {
  label: string
  description?: string
  checked: boolean
  onCheckedChange: (checked: boolean) => void
  className?: string
  bare?: boolean
}) {
  useUiLanguage()

  return (
    <div
      className={cn(
        "flex items-center justify-between gap-4",
        bare ? "py-1" : "rounded-lg bg-muted/30 p-3",
        className
      )}
    >
      <div className="min-w-0 space-y-1">
        <div className="text-sm font-medium">{uiText(label)}</div>
        {description && (
          <p className="text-xs leading-relaxed text-muted-foreground">{uiText(description)}</p>
        )}
      </div>
      <Switch aria-label={uiText(label)} checked={checked} onCheckedChange={onCheckedChange} />
    </div>
  )
}
// SecretField 与 Field 的唯一区别：已设置时多一个显式「清除」动作。空串仍表示
// 「不修改」，清除只能通过 clearSecrets 提交，免得同时改别的字段时把口令清掉。
function SecretField({
  label,
  isSet,
  hint,
  required = false,
  ...props
}: React.InputHTMLAttributes<HTMLInputElement> & {
  label: string
  isSet?: boolean
  hint?: string
}) {
  useUiLanguage()
  const [pendingClear, setPendingClear] = React.useState(false)

  return (
    <div className="space-y-2">
      <div className="flex min-h-6 items-center justify-between gap-2">
        <Label>{uiText(label)}</Label>
        {isSet && !pendingClear && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="px-2 text-muted-foreground"
            onClick={() => setPendingClear(true)}
          >
            {uiText("清除")}
          </Button>
        )}
      </div>
      {pendingClear ? (
        <div className="flex min-h-9 items-center justify-between gap-2 rounded-md border border-dashed border-border px-3 text-sm text-muted-foreground">
          <span>{uiText("保存后删除已存密钥")}</span>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="px-2"
            onClick={() => setPendingClear(false)}
          >
            {uiText("撤销")}
          </Button>
          <Input type="hidden" name="clearSecrets" value={String(props.name || "")} readOnly />
        </div>
      ) : (
        <Input
          required={required}
          {...props}
          placeholder={props.placeholder ?? (isSet ? hint : undefined)}
        />
      )}
    </div>
  )
}
