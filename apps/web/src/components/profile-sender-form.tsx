import * as React from "react"
import { Plus, Save } from "lucide-react"
import type { Mailbox } from "@/lib/api"
import { uiText } from "@/lib/language"
import {
  planSenderRule,
  sameSenderRulePlan,
  type SenderRuleIndex,
  type SenderRulePlan,
} from "@/lib/sender-rule-change"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ActionLabel } from "@/components/action-label"
import { Field, MailboxSelect } from "@/components/profile-fields"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"

export function SenderRuleForm({
  allow,
  rules,
  oppositeRules,
  mailboxes,
  mailboxId,
  scope,
  onMailboxChange,
  onCreate,
  busy,
  checking,
  uncertain,
}: {
  allow: boolean
  rules: SenderRuleIndex
  oppositeRules: SenderRuleIndex
  mailboxes: Mailbox[]
  mailboxId: string
  scope: string
  onMailboxChange: (value: string) => void
  onCreate: (plan: SenderRulePlan) => Promise<boolean>
  busy: boolean
  checking: boolean
  uncertain: boolean
}) {
  const [email, setEmail] = React.useState("")
  const [reason, setReason] = React.useState("")
  const [review, setReview] = React.useState<SenderRulePlan | null>(null)
  const saving = React.useRef(false)
  const plan = React.useMemo(
    () =>
      planSenderRule(
        { mailboxId: mailboxId === "all" ? "" : mailboxId, email, reason },
        rules,
        oppositeRules,
        uncertain
      ),
    [mailboxId, email, reason, rules, oppositeRules, uncertain]
  )
  const stale = !!review && !sameSenderRulePlan(review, plan)
  const missingMailbox = mailboxId !== "all" && !mailboxes.some((item) => item.id === mailboxId)
  const disabled = busy || checking || missingMailbox || plan.unchanged
  const noteLabel = uiText(allow ? "备注" : "原因")
  const updatingNote = !!plan.existing && !plan.opposite && !plan.globalOpposite
  const action = uiText(allow ? "加入白名单" : "加入拦截")
  const oppositeLabel = uiText(allow ? "拦截名单" : "白名单")

  async function save() {
    if (disabled || saving.current || stale || (plan.needsConfirmation && !review)) return
    saving.current = true
    try {
      if (!(await onCreate(plan))) return
      setEmail("")
      setReason("")
    } finally {
      saving.current = false
      setReview(null)
    }
  }

  const description =
    review &&
    [
      uiText("发件人：{0}", [review.input.email]),
      uiText("适用邮箱：{0}", [scope]),
      missingMailbox && uiText("适用邮箱当前不可用，请重新选择或等待列表更新。"),
      review.uncertain &&
        uiText(
          "名单加载失败，无法完整核对。保存可能覆盖已有内容或移除另一份名单中的同范围或全局规则。"
        ),
      review.opposite &&
        uiText("将从{0}移除同范围的规则（{1}）。", [
          oppositeLabel,
          review.opposite.reason || uiText("无说明"),
        ]),
      review.globalOpposite &&
        uiText("将从{0}移除全局规则（{1}），这会影响所有邮箱。", [
          oppositeLabel,
          review.globalOpposite.reason || uiText("无说明"),
        ]),
      review.existing && uiText("原{0}：{1}", [noteLabel, review.existing.reason || uiText("空")]),
      uiText("新{0}：{1}", [noteLabel, review.input.reason.trim() || uiText("空")]),
      stale && uiText("名单或输入内容已变更，请取消后重新核对。"),
    ]
      .filter(Boolean)
      .join("\n")

  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText(allow ? "新增白名单发件人" : "新增拦截发件人")}</CardTitle>
      </CardHeader>
      <CardContent>
        <form
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (disabled || review) return
            if (plan.needsConfirmation) setReview(plan)
            else void save()
          }}
        >
          <Field label={uiText("适用邮箱")}>
            <MailboxSelect
              disabled={busy}
              value={mailboxId}
              mailboxes={mailboxes}
              onChange={onMailboxChange}
            />
          </Field>
          {missingMailbox && (
            <p role="alert" className="text-sm text-destructive">
              {uiText("适用邮箱当前不可用，请重新选择或等待列表更新。")}
            </p>
          )}
          <Field label={uiText("发件人邮箱")}>
            <Input
              name="email"
              type="email"
              maxLength={254}
              required
              disabled={busy}
              value={email}
              onChange={(event) => setEmail(event.target.value)}
            />
          </Field>
          <Field label={noteLabel}>
            <Input
              name="reason"
              maxLength={200}
              disabled={busy}
              value={reason}
              onChange={(event) => setReason(event.target.value)}
            />
          </Field>
          <div role="status" className="empty:hidden wrap-anywhere text-xs text-muted-foreground">
            {plan.unchanged ? (
              uiText("此范围已存在相同规则。")
            ) : (
              <>
                {plan.existing && <p>{uiText("将覆盖已有{0}，留空会清除原内容。", [noteLabel])}</p>}
                {plan.opposite && <p>{uiText("保存将从{0}移除同范围的规则。", [oppositeLabel])}</p>}
                {plan.globalOpposite && (
                  <p>{uiText("保存将从{0}移除全局规则，影响所有邮箱。", [oppositeLabel])}</p>
                )}
              </>
            )}
          </div>
          <Button
            className="w-full min-w-0 max-w-full"
            aria-busy={busy || checking}
            disabled={disabled}
          >
            <ActionLabel
              icon={updatingNote ? Save : Plus}
              pendingText={
                busy ? uiText("处理中...") : checking ? uiText("正在核对名单…") : undefined
              }
            >
              {updatingNote ? uiText("更新{0}", [noteLabel]) : action}
            </ActionLabel>
          </Button>
        </form>
        <ConfirmDialog
          open={!!review}
          title={uiText(allow ? "确认保存白名单规则？" : "确认保存拦截规则？")}
          description={description || undefined}
          confirmText={uiText("确认保存")}
          destructive
          pending={busy}
          confirmDisabled={disabled || stale}
          onOpenChange={(open) => {
            if (!open) setReview(null)
          }}
          onConfirm={() => void save()}
        />
      </CardContent>
    </Card>
  )
}
