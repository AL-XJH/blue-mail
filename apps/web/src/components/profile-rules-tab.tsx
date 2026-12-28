import { useState, type ComponentProps } from "react"
import {
  useIsMutating,
  useMutation,
  useQueryClient,
  type UseQueryResult,
} from "@tanstack/react-query"
import { RulesSection } from "@/components/profile-rules"
import { useForwardAddresses } from "@/hooks/use-forward-addresses"
import { toast } from "@/hooks/use-toast"
import { api, type ForwardAddress, type ListResponse } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiMessage, type UiText, uiText } from "@/lib/language"
import { CREDENTIAL_WRITE_KEY } from "@/lib/profile-cache"
import { ruleWriteOptions, ruleWriteUnconfirmed } from "@/lib/rule-write"
import { errorMessage } from "@/lib/ui-errors"

type Props = Pick<
  ComponentProps<typeof RulesSection>,
  | "items"
  | "loading"
  | "failed"
  | "retrying"
  | "onRetry"
  | "mailboxes"
  | "defaultMailboxId"
  | "canListLabels"
  | "canForward"
  | "canNotify"
  | "telegram"
  | "telegramPending"
> & { directory?: UseQueryResult<ListResponse<ForwardAddress>> }

function ruleSavedTitle(applied: number, failed: number): UiText {
  if (failed) {
    return uiMessage("收件规则已保存，已应用 {0} 封邮件，{1} 封处理失败", [applied, failed])
  }
  if (applied) return uiMessage("收件规则已保存，已应用 {0} 封邮件", [applied])
  return "收件规则已保存"
}

export default function RulesTab({ directory, ...props }: Props) {
  const qc = useQueryClient()
  const [ruleDialogOpen, setRuleDialogOpen] = useState(false)
  function ruleFailure(error: Error, input: unknown, generation?: number) {
    if (generation !== authSessionGeneration()) return
    const uncertain = ruleWriteUnconfirmed(error)
    toast({
      title: uiText(
        uncertain
          ? "无法确认操作结果，请核对最新收件规则"
          : typeof input === "string"
            ? "删除失败"
            : "保存失败"
      ),
      description: uncertain ? uiText("请先核对规则列表，避免重复提交。") : errorMessage(error),
      variant: "destructive",
    })
  }
  const createOptions = ruleWriteOptions(qc, api.createRule)
  const telegramWriting = useIsMutating({ mutationKey: [...CREDENTIAL_WRITE_KEY, "telegram"] }) > 0
  const rulePending = useIsMutating({ mutationKey: createOptions.mutationKey }) > 0
  const createRule = useMutation({
    ...createOptions,
    onError: ruleFailure,
    onSuccess: (rule, _, generation) => {
      if (generation !== authSessionGeneration()) return
      setRuleDialogOpen(false)
      const applied = rule.appliedExistingCount ?? 0
      const failed = rule.appliedExistingFailed ?? 0
      toast({
        title: ruleSavedTitle(applied, failed),
        ...(failed ? { variant: "destructive" as const } : {}),
      })
    },
  })
  const deleteRule = useMutation({
    ...ruleWriteOptions(qc, api.deleteRule),
    onError: ruleFailure,
    onSuccess: (_, __, generation) => {
      if (generation !== authSessionGeneration()) return
      toast({ title: uiText("规则已删除") })
    },
  })
  const forwarding = useForwardAddresses(directory, createOptions.mutationKey)
  return (
    <RulesSection
      {...props}
      {...forwarding}
      telegramPending={props.telegramPending || telegramWriting}
      open={ruleDialogOpen}
      creating={createRule.isPending}
      onOpenChange={setRuleDialogOpen}
      onCreate={(payload) => {
        if (!qc.isMutating({ mutationKey: createOptions.mutationKey })) createRule.mutate(payload)
      }}
      onDelete={deleteRule.mutateAsync}
      deleting={rulePending}
      pending={rulePending}
    />
  )
}
