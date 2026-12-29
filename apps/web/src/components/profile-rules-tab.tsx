import { useState, type ComponentProps } from "react"
import { useIsMutating, useQueryClient, type UseQueryResult } from "@tanstack/react-query"
import { RulesSection } from "@/components/profile-rules"
import { useSessionMutation } from "@/hooks/use-credential-mutation"
import { useForwardAddresses } from "@/hooks/use-forward-addresses"
import { toast } from "@/hooks/use-toast"
import { api, type ForwardAddress, type ListResponse, type TelegramSettings } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiMessage, type UiText, uiText } from "@/lib/language"
import { CREDENTIAL_WRITE_KEY } from "@/lib/profile-cache"
import { telegramBinding } from "@/lib/profile-telegram"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ruleWriteOptions, ruleWriteUnconfirmed } from "@/lib/rule-write"
import { ApiError, errorMessage } from "@/lib/ui-errors"

const telegramKey = ["telegram-settings"]
class ChangedBinding extends Error {}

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
  | "twoFactorEnabled"
  | "telegram"
  | "telegramPending"
  | "telegramFailed"
  | "onRetryTelegram"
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
  const rulePending = useIsMutating({ mutationKey: createOptions.mutationKey }) > 0
  const createRule = useSessionMutation({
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
  const deleteRule = useSessionMutation({
    ...ruleWriteOptions(qc, api.deleteRule),
    onError: ruleFailure,
    onSuccess: (_, __, generation) => {
      if (generation !== authSessionGeneration()) return
      toast({ title: uiText("规则已删除") })
    },
  })
  const telegramWrite = { mutationKey: [...CREDENTIAL_WRITE_KEY, "telegram"] }
  const telegramPending = useIsMutating(telegramWrite) > 0
  const reviewed = telegramBinding(props.telegram)
  function checkBinding(before: string) {
    const state = qc.getQueryState<TelegramSettings>(telegramKey)
    if (
      !before ||
      state?.status !== "success" ||
      state.fetchStatus !== "idle" ||
      state.isInvalidated ||
      telegramBinding(state.data) !== before
    )
      throw new ChangedBinding()
  }
  function bindingChanged(before: string) {
    return telegramBinding(qc.getQueryData<TelegramSettings>(telegramKey)) !== before
  }
  function telegramFailure(error: Error, title: string, test = false) {
    if (error instanceof ChangedBinding) {
      toast({ title: uiText("请核对最新 Telegram 设置后重试"), variant: "destructive" })
      return
    }
    // 服务端可能已经提交，之后的 webhook 注册或快照读取才超时。只重新读取配置。
    const uncertain = ruleWriteUnconfirmed(error)
    toast({
      title: uiText(!test && uncertain ? "无法确认 Telegram 配置，请核对最新设置" : title),
      description: errorMessage(error),
      variant: "destructive",
    })
    if (test || uncertain || (error instanceof ApiError && [404, 409].includes(error.status)))
      return refreshAfterWrite(qc, telegramKey)
  }
  const saveTelegramSettings = useSessionMutation({
    ...telegramWrite,
    mutationFn: ({
      before,
      payload,
    }: {
      before: string
      payload: Parameters<typeof api.saveTelegramSettings>[0]
    }) => {
      checkBinding(before)
      return api.saveTelegramSettings(payload)
    },
    onSuccess: (item, { before }) => {
      // 另一端可能已经重新绑定。迟到的回执不能覆盖新目标。
      if (bindingChanged(before)) return refreshAfterWrite(qc, telegramKey)
      void qc.cancelQueries({ queryKey: telegramKey })
      qc.setQueryData(telegramKey, item)
      toast({ title: uiText("Telegram 通知已保存") })
    },
    onError: (error) => telegramFailure(error, "保存失败"),
  })
  const testTelegramSettings = useSessionMutation({
    ...telegramWrite,
    mutationFn: (before: string) => {
      checkBinding(before)
      return api.testTelegramSettings()
    },
    onSuccess: (_, before) => {
      if (!bindingChanged(before)) toast({ title: uiText("Telegram 测试消息已发送") })
      return refreshAfterWrite(qc, telegramKey)
    },
    onError: (error) => telegramFailure(error, "测试失败", true),
  })
  const deleteTelegramSettings = useSessionMutation({
    ...telegramWrite,
    mutationFn: (before: string) => {
      checkBinding(before)
      return api.deleteTelegramSettings()
    },
    onSuccess: (_, before) => {
      if (bindingChanged(before)) return refreshAfterWrite(qc, telegramKey)
      // DELETE 只返回 ok，回查失败时也不能继续显示已删除的机器人和启用状态。
      void qc.cancelQueries({ queryKey: telegramKey })
      qc.setQueryData<TelegramSettings>(
        telegramKey,
        (previous) =>
          previous && {
            available: previous.available,
            configured: false,
            tokenSet: false,
            botUsername: "",
            chatId: "",
            enabled: false,
          }
      )
      toast({ title: uiText("Telegram 配置已删除") })
      return qc.invalidateQueries({ queryKey: telegramKey })
    },
    onError: (error) => telegramFailure(error, "删除失败"),
  })
  const forwarding = useForwardAddresses(directory, createOptions.mutationKey)
  return (
    <RulesSection
      {...props}
      {...forwarding}
      telegramPending={props.telegramPending || telegramPending}
      open={ruleDialogOpen}
      creating={createRule.isPending}
      onOpenChange={setRuleDialogOpen}
      onCreate={(payload) => {
        if (!qc.isMutating({ mutationKey: createOptions.mutationKey })) createRule.mutate(payload)
      }}
      onDelete={deleteRule.mutateAsync}
      deleting={rulePending}
      onSaveTelegram={(payload) =>
        saveTelegramSettings
          .mutateAsync({ before: reviewed, payload })
          .finally(saveTelegramSettings.reset)
      }
      onTestTelegram={() => testTelegramSettings.mutateAsync(reviewed).then(() => undefined)}
      onDeleteTelegram={() => deleteTelegramSettings.mutateAsync(reviewed).then(() => undefined)}
      pending={rulePending}
    />
  )
}
