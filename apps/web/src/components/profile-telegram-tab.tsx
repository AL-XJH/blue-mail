import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query"
import { TelegramSettingsCard } from "@/components/telegram-settings-card"
import { toast } from "@/hooks/use-toast"
import { api, type TelegramSettings } from "@/lib/api"
import { authSessionGeneration, credentialMutationOptions } from "@/lib/auth-session"
import { uiText } from "@/lib/language"
import { CREDENTIAL_WRITE_KEY } from "@/lib/profile-cache"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ApiError, errorMessage } from "@/lib/ui-errors"

export default function TelegramTab({
  telegram,
  pending,
  telegramFailed,
  onRetryTelegram,
  twoFactorEnabled,
}: {
  telegram?: TelegramSettings
  pending: boolean
  telegramFailed: boolean
  onRetryTelegram: () => void
  twoFactorEnabled: boolean
}) {
  const qc = useQueryClient()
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
  return (
    <TelegramSettingsCard
      item={telegram}
      twoFactorEnabled={twoFactorEnabled}
      pending={pending || telegramPending || !telegram}
      failed={telegramFailed}
      onRetry={onRetryTelegram}
      onSave={(payload) =>
        saveTelegramSettings.mutateAsync(payload).finally(saveTelegramSettings.reset)
      }
      onTest={() => testTelegramSettings.mutateAsync().then(() => undefined)}
      onDelete={() => deleteTelegramSettings.mutateAsync().then(() => undefined)}
    />
  )
}
