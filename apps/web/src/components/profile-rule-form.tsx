import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { parseRuleSizeBytes } from "@/lib/rule-size"
import { useQuery } from "@tanstack/react-query"
import { Info, Plus, Trash2, X } from "lucide-react"
import {
  api,
  ForwardAddress,
  MailLabel,
  MailRuleAction,
  MailRuleCondition,
  Mailbox,
} from "@/lib/api"
import { Button } from "@/components/ui/button"
import { ActionLabel } from "@/components/action-label"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Checkbox } from "@/components/ui/checkbox"
import { DirectorySelect } from "@/components/ui/directory-select"
import { DialogFooter } from "@/components/ui/dialog"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Separator } from "@/components/ui/separator"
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
import {
  Field,
  MailboxSelect,
  ProfileRetryAlert,
  profileActionIconClassName,
} from "@/components/profile-fields"

const emptyLabels: MailLabel[] = []

export default function RuleForm({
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
  const [actions, setActions] = React.useState<MailRuleAction[]>([{ type: "label" }])
  const [enabled, setEnabled] = React.useState(true)
  const [applyToExisting, setApplyToExisting] = React.useState(false)
  const [stopProcessing, setStopProcessing] = React.useState(false)
  const selectedMailboxId = mailboxId === "all" ? "" : mailboxId
  const missingMailbox = mailboxId !== "all" && !mailboxes.some((item) => item.id === mailboxId)
  // 全部邮箱按名称应用标签，默认邮箱只提供候选项。切到具体邮箱时只订阅该邮箱。
  const labelMailboxId = missingMailbox ? "" : selectedMailboxId || defaultMailboxId
  const needsLabels =
    canListLabels && !!labelMailboxId && actions.some((item) => item.type === "label")
  const labelQuery = useQuery({
    queryKey: ["labels", labelMailboxId],
    queryFn: () => api.labels(labelMailboxId),
    enabled: needsLabels,
  })
  const availableLabels = canListLabels ? labelQuery.data?.items || emptyLabels : emptyLabels
  // 首次展示的默认标签属于表单草稿，目录刷新或排序不能替用户更换动作目标。
  if (
    availableLabels.length > 0 &&
    actions.some((item) => item.type === "label" && item.value === undefined)
  ) {
    setActions(
      actions.map((item) =>
        item.type === "label" && item.value === undefined
          ? normalizeDraftAction(item, availableLabels)
          : item
      )
    )
  }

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
      items.map((item, i) => {
        if (i !== index) return item
        const next = { ...item, ...patch }
        // 手填名称保留空 ID，提交时才解析，避免命中已有名称时卸载输入框。
        return item.type === "label" && !patch.type
          ? next
          : normalizeDraftAction(next, availableLabels)
      })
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
  const validActions = React.useMemo(
    () =>
      actions
        // 草稿可以跨邮箱保留标签名，但 ID 只能来自当前邮箱的目录。切换后目录可能仍在加载。
        .map((item) =>
          normalizeDraftAction(
            item.type === "label" ? { ...item, labelId: "" } : item,
            availableLabels
          )
        )
        .map((item) =>
          item.type === "label" && mailboxId === "all" ? { ...item, labelId: "" } : item
        )
        .filter((item) => item.type !== "label" || item.value?.trim() || item.labelId)
        .filter((item) => item.type !== "move" || item.value?.trim())
        .filter(
          (item) =>
            item.type !== "forward" ||
            (canForward &&
              isForwardEmail(item.value) &&
              forwardAddresses.some((address) => address.email === item.value))
        ),
    [actions, availableLabels, mailboxId, canForward, forwardAddresses]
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
    !missingMailbox &&
    validConditions.length > 0 &&
    validActions.length > 0 &&
    invalidSize < 0 &&
    !incompleteConditions &&
    !incompleteActions &&
    !creating &&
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
    <form className="flex min-h-0 flex-auto flex-col" onSubmit={submit}>
      <fieldset
        disabled={creating}
        className="min-h-0 min-w-0 flex-auto space-y-5 overflow-y-auto p-4 sm:p-6"
      >
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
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
        </div>
        {missingMailbox && (
          <p role="alert" className="text-sm text-destructive">
            {uiText("适用邮箱当前不可用，请重新选择或等待列表更新。")}
          </p>
        )}

        <div className="space-y-3">
          <div className="flex flex-wrap items-center gap-2 text-sm font-medium">
            <span>{uiText("当新邮件到达时，满足以下")}</span>
            <Select
              value={matchMode}
              onValueChange={(value) => setMatchMode(value as "all" | "any")}
            >
              <SelectTrigger className="h-9 w-28">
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
                data-rule-row=""
                className="grid grid-cols-1 items-start gap-2 rounded-lg border bg-muted/30 p-2 min-[360px]:grid-cols-2 md:grid-cols-[11rem_8rem_minmax(0,1fr)_auto] md:p-3"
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
                  <Input
                    className="min-w-0 md:col-span-2"
                    value={uiText("全部收到的邮件")}
                    readOnly
                  />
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
                    <div className="col-span-full min-w-0 space-y-1 md:col-span-1">
                      <Input
                        aria-label={uiText("条件 {0} 的值", [index + 1])}
                        aria-invalid={sizes[index] === null}
                        aria-describedby={condition.field === "size" ? hintId + index : undefined}
                        type={condition.field === "date" ? "date" : "text"}
                        max={condition.field === "date" ? "9999-12-31" : undefined}
                        value={condition.value || ""}
                        onChange={(event) => updateCondition(index, { value: event.target.value })}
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
                <RuleRowControls
                  addLabel={uiText("添加条件")}
                  removeLabel={uiText("删除条件 {0}", [index + 1])}
                  removeDisabled={conditions.length === 1}
                  onRemove={() => removeCondition(index)}
                  onAdd={addCondition}
                />
              </div>
            ))}
          </div>
        </div>

        <div className="space-y-4">
          <div className="text-sm font-medium">{uiText("执行以下动作")}</div>
          {needsLabels && labelQuery.isError && (
            <ProfileRetryAlert
              className="text-destructive"
              aria-busy={labelQuery.fetchStatus !== "idle"}
              disabled={labelQuery.fetchStatus !== "idle"}
              onRetry={() => void labelQuery.refetch()}
            >
              {uiText("无法加载标签")}
            </ProfileRetryAlert>
          )}
          <div className="space-y-3">
            {actions.map((action, index) => (
              <div
                key={index}
                data-rule-row=""
                className="grid grid-cols-1 items-start gap-2 rounded-lg border bg-muted/30 p-2 md:grid-cols-[11rem_minmax(0,1fr)_auto] md:p-3"
              >
                <Select
                  value={action.type}
                  onValueChange={(value) =>
                    updateAction(index, {
                      type: value as MailRuleAction["type"],
                      value: value === "move" ? "Archive" : value === "label" ? undefined : "",
                      labelId: "",
                    })
                  }
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {(Object.keys(ruleActionLabels) as MailRuleAction["type"][]).map((value) => (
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
                    ))}
                  </SelectContent>
                </Select>
                <RuleActionValue
                  action={action}
                  labels={availableLabels}
                  forwardAddresses={forwardAddresses}
                  onChange={(patch) => updateAction(index, patch)}
                />
                <RuleRowControls
                  addLabel={uiText("添加动作")}
                  removeLabel={uiText("删除动作 {0}", [index + 1])}
                  removeDisabled={actions.length === 1}
                  onRemove={() => removeAction(index)}
                  onAdd={addAction}
                />
              </div>
            ))}
          </div>
        </div>

        <Separator />

        <div className="space-y-4">
          <RuleCheckbox checked={enabled} onCheckedChange={setEnabled} label={uiText("立即启用")} />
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
        <div
          role="status"
          className="flex items-start gap-2 border-t border-warning-border bg-warning-soft px-4 py-2 text-sm text-warning-strong sm:px-6 dark:text-warning"
        >
          <Info className="mt-0.5 size-4 shrink-0" />
          {uiText("这条规则会匹配所选范围内的所有邮件。请确认适用邮箱和执行动作。")}
        </div>
      )}
      {(invalidSize >= 0 || incompleteConditions || incompleteActions) && (
        <div
          role="alert"
          className="border-t border-destructive/20 bg-destructive/5 px-4 py-2 text-sm text-destructive sm:px-6"
        >
          {invalidSize >= 0
            ? uiText("请检查第 {0} 个条件的邮件大小。", [invalidSize + 1])
            : incompleteConditions
              ? uiText("存在未填完整的条件，请补全或删除该行后再创建。")
              : uiText("存在未填完整的动作，请补全或删除该行后再创建。")}
        </div>
      )}
      <DialogFooter className="grid shrink-0 grid-cols-2 gap-2 border-t px-4 py-3 sm:flex sm:px-6 [&>button]:min-w-0">
        <Button
          type="button"
          variant="outline"
          className={profileActionIconClassName}
          disabled={creating}
          onClick={() => onOpenChange(false)}
        >
          <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
        </Button>
        <Button type="submit" disabled={!canCreate}>
          <ActionLabel icon={Plus} pendingText={creating ? uiText("创建中...") : undefined}>
            {uiText("创建")}
          </ActionLabel>
        </Button>
      </DialogFooter>
    </form>
  )
}

function RuleRowControls({
  addLabel,
  removeLabel,
  removeDisabled,
  onRemove,
  onAdd,
}: {
  addLabel: string
  removeLabel: string
  removeDisabled: boolean
  onRemove: () => void
  onAdd: () => void
}) {
  return (
    <div className="col-span-full flex justify-end gap-1 md:col-span-1">
      <Button
        type="button"
        variant="destructive"
        size="icon"
        aria-label={removeLabel}
        title={removeLabel}
        onClick={(event) => {
          const trigger = event.currentTarget
          const row = trigger.closest("[data-rule-row]")
          // 末行即将卸载，先把其焦点交给仍会保留的上一行主控件。
          if (document.activeElement === trigger && row && !row.nextElementSibling) {
            row.previousElementSibling
              ?.querySelector<HTMLElement>(
                'button[role="combobox"]:not(:disabled), input:not(:disabled):not([readonly]), select:not(:disabled), textarea:not(:disabled)'
              )
              ?.focus()
          }
          onRemove()
        }}
        disabled={removeDisabled}
      >
        <Trash2 aria-hidden="true" />
      </Button>
      <Button
        type="button"
        variant="outline"
        size="icon"
        className={profileActionIconClassName}
        aria-label={addLabel}
        title={addLabel}
        onClick={onAdd}
      >
        <Plus aria-hidden="true" />
      </Button>
    </div>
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

  // 规则按标签名称、转发地址匹配。仅将当前目录里的值映射为选择器 ID。
  const selected = React.useMemo(() => {
    if (action.type === "label") {
      if (action.labelId === "") return undefined
      return action.value ? labels.find((label) => label.name === action.value) : labels[0]
    }
    if (action.type === "forward")
      return forwardAddresses.find((address) => address.email === action.value)
  }, [action, labels, forwardAddresses])

  if (action.type === "label") {
    if (selected) {
      return (
        <DirectorySelect
          aria-label={uiText("选择标签")}
          value={selected.id}
          items={labels}
          itemLabel={(label) => label.name}
          onValueChange={(id) => {
            const label = labels.find((item) => item.id === id)
            if (label) onChange({ value: label.name, labelId: label.id })
          }}
        />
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
      <div className="grid min-w-0 grid-cols-1 gap-2 lg:grid-cols-[10rem_minmax(0,1fr)]">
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
      <DirectorySelect
        aria-label={uiText("选择已验证邮箱")}
        value={selected?.id || ""}
        items={forwardAddresses}
        itemLabel={(item) => item.email}
        onValueChange={(id) => {
          const address = forwardAddresses.find((item) => item.id === id)
          if (address) onChange({ value: address.email })
        }}
        disabled={!forwardAddresses.length}
        placeholder={
          forwardAddresses.length ? uiText("选择已验证邮箱") : uiText("请先验证转发邮箱")
        }
      />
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
    <div className="flex items-start gap-3">
      <Checkbox
        id={id}
        className="mt-0.5"
        checked={checked}
        onCheckedChange={(value) => onCheckedChange(value === true)}
      />
      <Label htmlFor={id} className="text-sm leading-5 font-medium">
        {uiText(label)}
      </Label>
    </div>
  )
}
