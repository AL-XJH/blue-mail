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
import { api, type ForwardAddress, type ListResponse, type TelegramSettings } from "@/lib/api"
import { authSessionGeneration, credentialMutationOptions } from "@/lib/auth-session"
import { uiMessage, type UiText, uiText } from "@/lib/language"
import { CREDENTIAL_WRITE_KEY } from "@/lib/profile-cache"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ruleWriteOptions, ruleWriteUnconfirmed } from "@/lib/rule-write"
import { ApiError, errorMessage } from "@/lib/ui-errors"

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
  const telegramWrite = {
    ...credentialMutationOptions,
    mutationKey: [...CREDENTIAL_WRITE_KEY, "telegram"],
    onMutate: authSessionGeneration,
  }
  const telegramPending = useIsMutating({ mutationKey: telegramWrite.mutationKey }) > 0
  function telegramFailure(error: Error, title: string, generation?: number) {
    if (generation !== authSessionGeneration()) return
    // 服务端可能已经提交，之后的 webhook 注册或快照读取才超时。只重新读取配置。
    const uncertain = !(error instanceof ApiError) || error.status === 0 || error.status >= 500
    if (uncertain || error.status === 404) void refreshAfterWrite(qc, ["telegram-settings"])
    toast({
      title: uiText(uncertain ? "无法确认 Telegram 配置，请核对最新设置" : title),
      description: errorMessage(error),
      variant: "destructive",
    })
  }
  const saveTelegramSettings = useMutation({
    ...telegramWrite,
    mutationFn: api.saveTelegramSettings,
    onSuccess: (item, _, generation) => {
      if (generation !== authSessionGeneration()) return
      // 首次加载和测试后的回查都可能晚于保存返回，不能让旧目标覆盖已保存的设置。
      void qc.cancelQueries({ queryKey: ["telegram-settings"] })
      qc.setQueryData(["telegram-settings"], item)
      toast({ title: uiText("Telegram 通知已保存") })
    },
    onError: (error, _, generation) => telegramFailure(error, "保存失败", generation),
  })
  const testTelegramSettings = useMutation({
    ...telegramWrite,
    mutationFn: api.testTelegramSettings,
    onSuccess: (_, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      void refreshAfterWrite(qc, ["telegram-settings"])
      toast({ title: uiText("Telegram 测试消息已发送") })
    },
    onError: (error, _, generation) => {
      if (generation !== authSessionGeneration()) return
      void refreshAfterWrite(qc, ["telegram-settings"])
      toast({ title: uiText("测试失败"), description: errorMessage(error), variant: "destructive" })
    },
  })
  const deleteTelegramSettings = useMutation({
    ...telegramWrite,
    mutationFn: api.deleteTelegramSettings,
    onSuccess: (_, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      // DELETE 只返回 ok，回查失败时也不能继续显示已删除的机器人和启用状态。
      const key = ["telegram-settings"]
      void qc.cancelQueries({ queryKey: key })
      qc.setQueryData<TelegramSettings>(
        key,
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
      void qc.invalidateQueries({ queryKey: key })
      toast({ title: uiText("Telegram 配置已删除") })
    },
    onError: (error, _, generation) => telegramFailure(error, "删除失败", generation),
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
        saveTelegramSettings.mutateAsync(payload).finally(saveTelegramSettings.reset)
      }
      onTestTelegram={() => testTelegramSettings.mutateAsync().then(() => undefined)}
      onDeleteTelegram={() => deleteTelegramSettings.mutateAsync().then(() => undefined)}
      pending={rulePending}
    />
  )
}
