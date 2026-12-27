import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { parseRuleSizeBytes } from "@/lib/rule-size"
import { useQuery } from "@tanstack/react-query"
import { Info, Plus, ShieldCheck, Trash2, X } from "lucide-react"
import {
  api,
  ForwardAddress,
  MailLabel,
  MailRule,
  MailRuleAction,
  MailRuleCondition,
  Mailbox,
  TelegramSettings,
} from "@/lib/api"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { OneTimeCodeInput } from "@/components/ui/one-time-code-input"
import { Label } from "@/components/ui/label"
import { ProfileRuleList } from "@/components/profile-rule-list"
import { StatusBadge } from "@/components/status-badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Separator } from "@/components/ui/separator"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { TelegramSettingsCard } from "@/components/telegram-settings-card"
import {
  commonRuleFolders,
  conditionFieldLabels,
  conditionFields,
  conditionOperatorLabels,
  conditionOperatorsForField,
  conditionPlaceholder,
  defaultConditionOperator,
  isForwardEmail,
  normalizeDraftAction,
  ruleActionLabels,
  type RuleConditionField,
  type RuleConditionOperator,
  type RuleCreatePayload,
} from "@/components/mail-rule-utils"
import { Field, EmptyState, MailboxSelect } from "@/components/profile-fields"

export function RulesSection({
  items,
  loading,
  failed,
  retrying,
  onRetry,
  mailboxes,
  defaultMailboxId,
  canListLabels,
  canForward,
  forwardAddresses,
  telegram,
  telegramPending,
  telegramFailed,
  onRetryTelegram,
  canNotify,
  twoFactorEnabled,
  open,
  creating,
  onOpenChange,
  onCreate,
  onDelete,
  deleting,
  onRequestForwardAddress,
  onVerifyForwardAddress,
  onDeleteForwardAddress,
  onSaveTelegram,
  onTestTelegram,
  onDeleteTelegram,
  pending,
}: {
  items: MailRule[]
  loading: boolean
  failed: boolean
  retrying: boolean
  onRetry: () => void
  mailboxes: Mailbox[]
  defaultMailboxId: string
  canListLabels: boolean
  canForward: boolean
  canNotify: boolean
  forwardAddresses?: ForwardAddress[]
  telegram?: TelegramSettings
  telegramPending: boolean
  telegramFailed: boolean
  onRetryTelegram: () => void
  twoFactorEnabled?: boolean
  open: boolean
  creating: boolean
  onOpenChange: (open: boolean) => void
  onCreate: (payload: RuleCreatePayload) => void
  onDelete: (id: string) => Promise<unknown>
  deleting: boolean
  onRequestForwardAddress: (email: string) => Promise<ForwardAddress>
  onVerifyForwardAddress: (id: string, code: string) => Promise<ForwardAddress>
  onDeleteForwardAddress: (id: string) => void
  onSaveTelegram: (payload: {
    botToken?: string
    chatId: string
    enabled: boolean
    currentPassword?: string
    twoFactorCode?: string
  }) => Promise<TelegramSettings>
  onTestTelegram: () => Promise<void>
  onDeleteTelegram: () => Promise<void>
  pending: boolean
}) {
  useUiLanguage()

  const telegramReady =
    canNotify &&
    !telegramPending &&
    Boolean(telegram?.available && telegram.configured && telegram.enabled)
  return (
    <div className="space-y-6">
      <ProfileRuleList
        items={items}
        mailboxes={mailboxes}
        loading={loading}
        failed={failed}
        retrying={retrying}
        onRetry={onRetry}
        onNew={() => onOpenChange(true)}
        onDelete={onDelete}
        deleting={deleting}
      />
      {forwardAddresses && (
        <ForwardAddressesCard
          items={forwardAddresses}
          pending={pending}
          onRequest={onRequestForwardAddress}
          onVerify={onVerifyForwardAddress}
          onDelete={onDeleteForwardAddress}
        />
      )}
      <TelegramSettingsCard
        item={telegram}
        twoFactorEnabled={twoFactorEnabled}
        pending={telegramPending || !telegram}
        failed={telegramFailed}
        onRetry={onRetryTelegram}
        onSave={onSaveTelegram}
        onTest={onTestTelegram}
        onDelete={onDeleteTelegram}
      />
      <RuleDialog
        open={open}
        creating={creating}
        onOpenChange={onOpenChange}
        mailboxes={mailboxes}
        defaultMailboxId={defaultMailboxId}
        canListLabels={canListLabels}
        canForward={canForward}
        forwardAddresses={forwardAddresses?.filter((item) => item.verified) || []}
        telegramReady={telegramReady}
        pending={pending}
        onCreate={onCreate}
      />
    </div>
  )
}

function ForwardAddressesCard({
  items,
  pending,
  onRequest,
  onVerify,
  onDelete,
}: {
  items: ForwardAddress[]
  pending: boolean
  onRequest: (email: string) => Promise<ForwardAddress>
  onVerify: (id: string, code: string) => Promise<ForwardAddress>
  onDelete: (id: string) => void
}) {
  useUiLanguage()

  const [email, setEmail] = React.useState("")
  async function requestVerification(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const value = email.trim()
    if (!value) return
    try {
      await onRequest(value)
      setEmail("")
    } catch {
      // Mutation-level error handling shows the failure and the input remains available for retry.
    }
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText("转发邮箱验证")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <form className="flex flex-col gap-2 sm:flex-row" onSubmit={requestVerification}>
          <Input
            type="email"
            value={email}
            onChange={(event) => setEmail(event.target.value)}
            placeholder={uiText("目标邮箱")}
            aria-label={uiText("目标邮箱")}
            required
          />
          <Button type="submit" variant="outline" disabled={pending || !isForwardEmail(email)}>
            <ShieldCheck className="h-4 w-4" />
            {uiText("发送验证码")}
          </Button>
        </form>
        {items.map((item) => (
          <ForwardAddressRow
            key={item.id}
            item={item}
            pending={pending}
            onVerify={onVerify}
            onDelete={onDelete}
          />
        ))}
        {items.length === 0 && <EmptyState text={uiText("暂无已验证的转发邮箱")} />}
      </CardContent>
    </Card>
  )
}

function ForwardAddressRow({
  item,
  pending,
  onVerify,
  onDelete,
}: {
  item: ForwardAddress
  pending: boolean
  onVerify: (id: string, code: string) => Promise<ForwardAddress>
  onDelete: (id: string) => void
}) {
  useUiLanguage()

  const [code, setCode] = React.useState("")
  const [confirmOpen, setConfirmOpen] = React.useState(false)
  async function verify(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (code.length !== 6) return
    try {
      await onVerify(item.id, code)
      setCode("")
    } catch {
      // Mutation-level error handling shows the failure and the code remains available for correction.
    }
  }
  return (
    <div className="flex flex-col gap-2 border-t pt-3 sm:flex-row sm:items-center">
      <div className="flex min-w-0 flex-1 items-center gap-2">
        <div className="truncate text-sm font-medium">{item.email}</div>
        <StatusBadge tone={item.verified ? "success" : "warning"}>
          {item.verified ? uiText("已验证") : uiText("等待验证")}
        </StatusBadge>
      </div>
      {!item.verified && (
        <form className="flex min-w-0 gap-2" onSubmit={verify}>
          <OneTimeCodeInput
            aria-label={uiText("转发邮箱验证码")}
            className="w-32"
            value={code}
            onValueChange={setCode}
            placeholder={uiText("6 位验证码")}
          />
          <Button size="sm" disabled={pending || code.length !== 6}>
            {uiText("验证")}
          </Button>
        </form>
      )}
      <Button
        variant="ghost"
        size="icon"
        className="size-8 shrink-0 text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
        disabled={pending}
        onClick={() => setConfirmOpen(true)}
        aria-label={uiText("移除转发邮箱")}
        title={uiText("移除转发邮箱")}
      >
        <Trash2 className="h-4 w-4" />
      </Button>
      <ConfirmDialog
        open={confirmOpen}
        title={uiText("移除转发邮箱？")}
        description={uiText("移除后，使用该地址的转发规则将失效，重新添加需要再次验证。")}
        confirmText={uiText("移除")}
        destructive
        pending={pending}
        onOpenChange={setConfirmOpen}
        onConfirm={() => {
          setConfirmOpen(false)
          onDelete(item.id)
        }}
      />
    </div>
  )
}

function RuleDialog({
  open,
  creating,
  onOpenChange,
  mailboxes,
  defaultMailboxId,
  canListLabels,
  canForward,
  forwardAddresses,
  telegramReady,
  pending,
  onCreate,
}: {
  open: boolean
  creating: boolean
  onOpenChange: (open: boolean) => void
  mailboxes: Mailbox[]
  defaultMailboxId: string
  canListLabels: boolean
  canForward: boolean
  forwardAddresses: ForwardAddress[]
  telegramReady: boolean
  pending: boolean
  onCreate: (payload: RuleCreatePayload) => void
}) {
  useUiLanguage()

  const hintId = React.useId()
  const [name, setName] = React.useState("我的规则")
  const [mailboxId, setMailboxId] = React.useState("all")
  const [matchMode, setMatchMode] = React.useState<"all" | "any">("all")
  const [conditions, setConditions] = React.useState<MailRuleCondition[]>([
    { field: "from", operator: "contains", value: "" },
  ])
  const [actions, setActions] = React.useState<MailRuleAction[]>([{ type: "label", value: "" }])
  const [enabled, setEnabled] = React.useState(true)
  const [applyToExisting, setApplyToExisting] = React.useState(false)
  const [stopProcessing, setStopProcessing] = React.useState(false)
  const selectedMailboxId = mailboxId === "all" ? "" : mailboxId
  // 全部邮箱按名称应用标签，默认邮箱只提供候选项。切到具体邮箱时只订阅该邮箱。
  const labelMailboxId = selectedMailboxId || defaultMailboxId
  const labelQuery = useQuery({
    queryKey: ["labels", labelMailboxId],
    queryFn: () => api.labels(labelMailboxId),
    enabled:
      open && canListLabels && !!labelMailboxId && actions.some((item) => item.type === "label"),
  })
  const availableLabels = canListLabels ? labelQuery.data?.items || [] : []

  // 只在打开时重置，异步加载的标签由选择器与 normalizeDraftAction 同步取首项。
  React.useEffect(() => {
    if (!open) return
    setName("我的规则")
    setMailboxId("all")
    setMatchMode("all")
    setConditions([{ field: "from", operator: "contains", value: "" }])
    setActions([{ type: "label", value: "" }])
    setEnabled(true)
    setApplyToExisting(false)
    setStopProcessing(false)
  }, [open])

  function updateCondition(index: number, patch: Partial<MailRuleCondition>) {
    setConditions((items) =>
      items.map((item, i) => {
        if (i !== index) return item
        const next = { ...item, ...patch }
        if (patch.field && patch.field !== item.field) {
          // 文本字段间保留关键词。跨输入类型时清除旧值，避免隐藏的日期或 true 被提交。
          const special = ["all", "date", "size"]
          if (special.includes(item.field || "") || special.includes(patch.field)) {
            next.operator = defaultConditionOperator(patch.field)
            next.value = patch.field === "all" ? "true" : ""
          }
        }
        return next
      })
    )
  }
  function updateAction(index: number, patch: Partial<MailRuleAction>) {
    setActions((items) =>
      items.map((item, i) =>
        i === index ? normalizeDraftAction({ ...item, ...patch }, availableLabels) : item
      )
    )
  }
  function addCondition() {
    setConditions((items) => [...items, { field: "subject", operator: "contains", value: "" }])
  }
  function addAction() {
    setActions((items) => [...items, { type: "star" }])
  }
  function removeCondition(index: number) {
    setConditions((items) => (items.length > 1 ? items.filter((_, i) => i !== index) : items))
  }
  function removeAction(index: number) {
    setActions((items) => (items.length > 1 ? items.filter((_, i) => i !== index) : items))
  }

  const validConditions = conditions
    .map((item) =>
      item.field === "all"
        ? { field: "all" as const, operator: "equals" as const, value: "true" }
        : { ...item, value: (item.value || "").trim() }
    )
    .filter((item) => item.field && item.operator && item.value)
  const validActions = actions
    .map((item) => normalizeDraftAction(item, availableLabels))
    .map((item) => (item.type === "label" && mailboxId === "all" ? { ...item, labelId: "" } : item))
    .filter((item) => item.type !== "label" || item.value || item.labelId)
    .filter((item) => item.type !== "move" || item.value)
    .filter(
      (item) =>
        item.type !== "forward" ||
        (canForward &&
          isForwardEmail(item.value) &&
          forwardAddresses.some((address) => address.email === item.value))
    )
  const sizes = conditions.map((item) =>
    item.field === "size" && item.value?.trim() ? parseRuleSizeBytes(item.value) : undefined
  )
  const invalidSize = sizes.indexOf(null)
  const matchesAll =
    conditions.some((item) => item.field === "all") &&
    (matchMode === "any" || conditions.every((item) => item.field === "all"))
  const incompleteConditions = validConditions.length !== conditions.length
  const incompleteActions = validActions.length !== actions.length
  const canCreate =
    validConditions.length > 0 &&
    validActions.length > 0 &&
    invalidSize < 0 &&
    !incompleteConditions &&
    !incompleteActions &&
    !pending &&
    (telegramReady || !validActions.some((item) => item.type === "telegram"))

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!canCreate) return
    onCreate({
      mailboxId: selectedMailboxId,
      name: name.trim() || "我的规则",
      matchMode,
      conditions: validConditions,
      actions: validActions,
      applyToExisting,
      stopProcessing,
      enabled,
    })
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!creating) onOpenChange(next)
      }}
    >
      <DialogContent
        closeDisabled={creating}
        className="flex h-dvh max-h-none w-screen max-w-none gap-0 overflow-hidden p-0 sm:h-auto sm:max-h-[92vh] sm:w-[min(94vw,84rem)]"
      >
        <DialogHeader className="border-b px-4 py-4 pr-12 text-left sm:px-8 sm:pr-16 sm:py-6">
          <DialogTitle className="text-xl sm:text-2xl">{uiText("新建规则")}</DialogTitle>
        </DialogHeader>
        <form className="flex min-h-0 flex-1 flex-col" onSubmit={submit}>
          <fieldset
            disabled={creating}
            className="min-h-0 min-w-0 flex-1 space-y-6 overflow-y-auto px-4 py-5 sm:space-y-7 sm:px-8 sm:py-7"
          >
            <Field label={uiText("名称")}>
              <Input
                value={name}
                onChange={(event) => setName(event.target.value)}
                placeholder={uiText("我的规则")}
              />
            </Field>
            <Field label={uiText("适用邮箱")}>
              <MailboxSelect value={mailboxId} mailboxes={mailboxes} onChange={setMailboxId} />
            </Field>

            <div className="space-y-4">
              <div className="flex flex-wrap items-center gap-3 text-sm">
                <span>{uiText("当新邮件到达时，满足以下")}</span>
                <Select
                  value={matchMode}
                  onValueChange={(value) => setMatchMode(value as "all" | "any")}
                >
                  <SelectTrigger className="h-9 w-[132px]">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("所有条件")}</SelectItem>
                    <SelectItem value="any">{uiText("任一条件")}</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-3">
                {conditions.map((condition, index) => (
                  <div
                    key={index}
                    className="grid gap-3 md:grid-cols-[220px_150px_minmax(0,1fr)_auto_auto]"
                  >
                    <Select
                      value={condition.field || "from"}
                      onValueChange={(value) =>
                        updateCondition(index, { field: value as RuleConditionField })
                      }
                    >
                      <SelectTrigger aria-label={uiText("条件 {0} 的字段", [index + 1])}>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {conditionFields.map((value) => (
                          <SelectItem key={value} value={value}>
                            {uiText(conditionFieldLabels[value])}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                    {condition.field === "all" ? (
                      <Input className="md:col-span-2" value={uiText("全部收到的邮件")} readOnly />
                    ) : (
                      <>
                        <Select
                          value={condition.operator || defaultConditionOperator(condition.field)}
                          onValueChange={(value) =>
                            updateCondition(index, { operator: value as RuleConditionOperator })
                          }
                        >
                          <SelectTrigger aria-label={uiText("条件 {0} 的运算符", [index + 1])}>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            {conditionOperatorsForField(condition.field).map((value) => (
                              <SelectItem key={value} value={value}>
                                {uiText(conditionOperatorLabels[value])}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                        <div className="min-w-0 space-y-1">
                          <Input
                            aria-label={uiText("条件 {0} 的值", [index + 1])}
                            aria-invalid={sizes[index] === null}
                            aria-describedby={
                              condition.field === "size" ? hintId + index : undefined
                            }
                            type={condition.field === "date" ? "date" : "text"}
                            max={condition.field === "date" ? "9999-12-31" : undefined}
                            value={condition.value || ""}
                            onChange={(event) =>
                              updateCondition(index, { value: event.target.value })
                            }
                            placeholder={uiText(conditionPlaceholder(condition.field))}
                          />
                          {condition.field === "size" && (
                            <p
                              id={hintId + index}
                              className={
                                sizes[index] === null
                                  ? "text-xs text-destructive"
                                  : "text-xs text-muted-foreground"
                              }
                            >
                              {sizes[index] === null
                                ? uiText(
                                    "请输入非负整数，可带 B、KB、MB 或 GB，换算后须小于 2⁶³ 字节。1.5 MB 可填 1536 KB。"
                                  )
                                : sizes[index] === undefined
                                  ? uiText("默认单位为字节，也可输入 KB、MB 或 GB，按 1024 换算。")
                                  : uiText("{0} 字节", [sizes[index].toLocaleString("zh-CN")])}
                            </p>
                          )}
                        </div>
                      </>
                    )}
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="w-9 justify-self-end text-muted-foreground md:justify-self-auto"
                      aria-label={uiText("删除条件 {0}", [index + 1])}
                      onClick={() => removeCondition(index)}
                      disabled={conditions.length === 1}
                    >
                      <X className="h-4 w-4" />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="w-9 justify-self-end md:justify-self-auto"
                      aria-label={uiText("添加条件")}
                      onClick={addCondition}
                    >
                      <Plus className="h-4 w-4" />
                    </Button>
                  </div>
                ))}
              </div>
            </div>

            <div className="space-y-4">
              <div className="text-sm">{uiText("执行以下动作")}</div>
              <div className="space-y-3">
                {actions.map((action, index) => (
                  <div
                    key={index}
                    className="grid gap-3 md:grid-cols-[220px_minmax(0,1fr)_auto_auto]"
                  >
                    <Select
                      value={action.type}
                      onValueChange={(value) =>
                        updateAction(index, {
                          type: value as MailRuleAction["type"],
                          value: value === "move" ? "Archive" : "",
                          labelId: "",
                        })
                      }
                    >
                      <SelectTrigger>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {(Object.keys(ruleActionLabels) as MailRuleAction["type"][]).map(
                          (value) => (
                            <SelectItem
                              key={value}
                              value={value}
                              disabled={
                                (value === "telegram" && !telegramReady) ||
                                (value === "forward" && !canForward)
                              }
                            >
                              {uiText(ruleActionLabels[value])}
                            </SelectItem>
                          )
                        )}
                      </SelectContent>
                    </Select>
                    <RuleActionValue
                      action={action}
                      labels={availableLabels}
                      forwardAddresses={forwardAddresses}
                      onChange={(patch) => updateAction(index, patch)}
                    />
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="w-9 justify-self-end text-muted-foreground md:justify-self-auto"
                      onClick={() => removeAction(index)}
                      disabled={actions.length === 1}
                    >
                      <X className="h-4 w-4" />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="w-9 justify-self-end md:justify-self-auto"
                      onClick={addAction}
                    >
                      <Plus className="h-4 w-4" />
                    </Button>
                  </div>
                ))}
              </div>
            </div>

            <Separator />

            <div className="space-y-4">
              <RuleCheckbox
                checked={enabled}
                onCheckedChange={setEnabled}
                label={uiText("立即启用")}
              />
              <RuleCheckbox
                checked={applyToExisting}
                onCheckedChange={setApplyToExisting}
                label={uiText("应用于现有邮件（不执行自动转发或 Telegram 通知）")}
              />
              <div className="flex items-center gap-2">
                <RuleCheckbox
                  checked={stopProcessing}
                  onCheckedChange={setStopProcessing}
                  label={uiText("终止规则：命中此规则后不再应用其他规则")}
                />
                <Info className="h-4 w-4 text-muted-foreground" />
              </div>
            </div>
          </fieldset>
          {matchesAll && (
            <div role="status" className="flex items-start gap-2 px-4 pt-2 text-sm sm:px-8">
              <Info className="mt-0.5 size-4 shrink-0" />
              {uiText("这条规则会匹配所选范围内的所有邮件。请确认适用邮箱和执行动作。")}
            </div>
          )}
          {(invalidSize >= 0 || incompleteConditions || incompleteActions) && (
            <div role="alert" className="px-4 pt-2 text-sm text-destructive sm:px-8">
              {invalidSize >= 0
                ? uiText("请检查第 {0} 个条件的邮件大小。", [invalidSize + 1])
                : incompleteConditions
                  ? uiText("存在未填完整的条件，请补全或删除该行后再创建。")
                  : uiText("存在未填完整的动作，请补全或删除该行后再创建。")}
            </div>
          )}
          <DialogFooter className="gap-2 border-t px-4 py-4 sm:px-8 sm:py-5 [&>button]:w-full sm:[&>button]:w-auto">
            <Button
              type="button"
              variant="outline"
              disabled={creating}
              onClick={() => onOpenChange(false)}
            >
              {uiText("取消")}
            </Button>
            <Button disabled={!canCreate}>{pending ? uiText("创建中...") : uiText("创建")}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RuleActionValue({
  action,
  labels,
  forwardAddresses,
  onChange,
}: {
  action: MailRuleAction
  labels: MailLabel[]
  forwardAddresses: ForwardAddress[]
  onChange: (patch: Partial<MailRuleAction>) => void
}) {
  useUiLanguage()

  if (action.type === "label") {
    if (
      labels.length > 0 &&
      (!action.value || labels.some((label) => label.name === action.value))
    ) {
      return (
        <Select
          value={action.value || labels[0].name}
          onValueChange={(value) =>
            onChange({ value, labelId: labels.find((item) => item.name === value)?.id || "" })
          }
        >
          <SelectTrigger>
            <SelectValue placeholder={uiText("选择标签")} />
          </SelectTrigger>
          <SelectContent>
            {labels.map((label) => (
              <SelectItem key={label.id} value={label.name}>
                {label.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )
    }
    return (
      <Input
        value={action.value || ""}
        onChange={(event) => onChange({ value: event.target.value, labelId: "" })}
        placeholder={uiText("标签名称")}
      />
    )
  }
  if (action.type === "move") {
    const value = action.value || ""
    return (
      <div className="grid gap-2 md:grid-cols-[180px_minmax(0,1fr)]">
        <Select
          value={value === "" ? "__custom" : commonRuleFolders.includes(value) ? value : "__custom"}
          onValueChange={(next) => onChange({ value: next === "__custom" ? "" : next })}
        >
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="Inbox">{uiText("收件箱")}</SelectItem>
            <SelectItem value="Archive">{uiText("归档")}</SelectItem>
            <SelectItem value="Spam">{uiText("垃圾邮件")}</SelectItem>
            <SelectItem value="Trash">{uiText("回收站")}</SelectItem>
            <SelectItem value="__custom">{uiText("自定义文件夹")}</SelectItem>
          </SelectContent>
        </Select>
        <Input
          value={value}
          onChange={(event) => onChange({ value: event.target.value })}
          placeholder={uiText("输入或选择文件夹名")}
        />
      </div>
    )
  }
  if (action.type === "forward") {
    return (
      <Select
        value={action.value || ""}
        onValueChange={(value) => onChange({ value })}
        disabled={forwardAddresses.length === 0}
      >
        <SelectTrigger>
          <SelectValue
            placeholder={
              forwardAddresses.length > 0 ? uiText("选择已验证邮箱") : uiText("请先验证转发邮箱")
            }
          />
        </SelectTrigger>
        <SelectContent>
          {forwardAddresses.map((item) => (
            <SelectItem key={item.id} value={item.email}>
              {item.email}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    )
  }
  return <Input value={uiText("无需填写")} readOnly />
}

function RuleCheckbox({
  checked,
  onCheckedChange,
  label,
}: {
  checked: boolean
  onCheckedChange: (checked: boolean) => void
  label: string
}) {
  useUiLanguage()

  const id = React.useId()
  return (
    <div className="flex items-center gap-3">
      <Checkbox
        id={id}
        checked={checked}
        onCheckedChange={(value) => onCheckedChange(value === true)}
      />
      <Label htmlFor={id} className="text-sm font-medium">
        {uiText(label)}
      </Label>
    </div>
  )
}
