import { useRetryAfter } from "@/hooks/use-retry-after"
import { errorMessage } from "@/lib/ui-errors"
import { getInitialLanguage, uiText } from "@/lib/language"
import { cn } from "@/lib/utils"

import * as React from "react"
import { Bot, RefreshCcw, Trash2 } from "lucide-react"
import type { TelegramSettings } from "@/lib/api"
import { StatusBadge } from "@/components/status-badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { OneTimeCodeInput } from "@/components/ui/one-time-code-input"
import { Label } from "@/components/ui/label"
import { PasswordInput } from "@/components/ui/password-input"
import { Switch } from "@/components/ui/switch"
import { ConfirmDialog } from "@/components/confirm-dialog"

type TelegramSettingsCardProps = {
  item?: TelegramSettings
  twoFactorEnabled?: boolean
  pending: boolean
  failed: boolean
  onRetry: () => void
  onSave: (payload: {
    botToken?: string
    chatId: string
    enabled: boolean
    currentPassword?: string
    twoFactorCode?: string
  }) => Promise<TelegramSettings>
  onTest: () => Promise<void>
  onDelete: () => Promise<void>
}

export function TelegramSettingsCard({
  item,
  twoFactorEnabled = false,
  pending,
  failed,
  onRetry,
  onSave,
  onTest,
  onDelete,
}: TelegramSettingsCardProps) {
  const [botToken, setBotToken] = React.useState("")
  const [chatId, setChatId] = React.useState(() => item?.chatId || "")
  const [enabled, setEnabled] = React.useState(() => (item?.configured ? item.enabled : true))
  const [currentPassword, setCurrentPassword] = React.useState("")
  const [twoFactorCode, setTwoFactorCode] = React.useState("")
  const [confirmOpen, setConfirmOpen] = React.useState(false)
  const saving = React.useRef(false)
  const { remaining, waitForRetry, waitUntil } = useRetryAfter()
  const chatIdEditedRef = React.useRef(false)
  const enabledEditedRef = React.useRef(false)
  const fieldId = React.useId()
  const botTokenId = `${fieldId}-bot-token`
  const chatIdFieldId = `${fieldId}-chat-id`
  const currentPasswordId = `${fieldId}-current-password`
  const twoFactorCodeId = `${fieldId}-two-factor-code`

  React.useEffect(() => {
    if (!item?.configured) setConfirmOpen(false)
    if (!item) return
    // 首次读取和后台测试回查都只同步尚未编辑的字段。
    if (!chatIdEditedRef.current) setChatId(item.chatId || "")
    if (!enabledEditedRef.current) setEnabled(item.configured ? item.enabled : true)
  }, [item])

  // 改令牌/聊天 ID 或启用通知等于重新指定「把邮件外发到哪里」，
  // 需要当前密码确认；单纯停用不用密码，好让发现被篡改时能立刻掐断。
  const targetChanged =
    botToken.trim() !== "" || chatId.trim() !== (item?.configured ? item.chatId : "")
  const needsPassword = targetChanged || (enabled && !(item?.configured ? item.enabled : false))

  React.useEffect(() => {
    if (!needsPassword) {
      setCurrentPassword("")
      setTwoFactorCode("")
    }
  }, [needsPassword])

  function resetFields(saved?: TelegramSettings) {
    chatIdEditedRef.current = false
    enabledEditedRef.current = false
    setChatId(saved?.chatId || "")
    setEnabled(saved?.configured ? saved.enabled : true)
    setBotToken("")
    setCurrentPassword("")
    setTwoFactorCode("")
  }

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending || saving.current || unavailable) return
    saving.current = true
    try {
      const saved = await onSave({
        botToken: botToken.trim() || undefined,
        chatId: chatId.trim(),
        enabled,
        currentPassword: needsPassword ? currentPassword || undefined : undefined,
        twoFactorCode:
          needsPassword && twoFactorEnabled ? twoFactorCode.trim() || undefined : undefined,
      })
      resetFields(saved)
    } catch {
      // Mutation-level error handling keeps the entered credentials available for correction.
    } finally {
      saving.current = false
    }
  }

  const unavailable = item?.available === false
  const testDisabled = unavailable || pending || !item?.configured || targetChanged || remaining > 0
  async function sendTest() {
    if (testDisabled || saving.current) return
    saving.current = true
    // 服务端在发送前开始计时。成功后只等待剩余时间，限流时以响应头为准。
    const deadline = Date.now() + 10_000
    try {
      await onTest()
      waitUntil(deadline)
    } catch (error) {
      waitForRetry(error)
    } finally {
      saving.current = false
    }
  }

  return (
    <Card className="@container min-w-0">
      <CardHeader className="gap-2 px-4 py-4 sm:px-6 sm:py-5">
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
          <CardTitle className="flex min-w-0 items-center gap-2.5 leading-snug">
            <span
              aria-hidden="true"
              className="grid size-9 shrink-0 place-items-center rounded-lg bg-brand-soft text-brand-strong"
            >
              <Bot className="size-5" />
            </span>
            {uiText("Telegram 通知")}
          </CardTitle>
          <StatusBadge tone={item?.configured && item.enabled ? "success" : "muted"}>
            {failed
              ? uiText("状态未知")
              : !item
                ? uiText("加载中…")
                : item.configured
                  ? item.enabled
                    ? uiText("已启用")
                    : uiText("已停用")
                  : uiText("未配置")}
          </StatusBadge>
        </div>
        {item?.botUsername && (
          <p className="wrap-anywhere text-sm text-muted-foreground">@{item.botUsername}</p>
        )}
      </CardHeader>
      <CardContent className="space-y-4 px-4 pb-4 sm:px-6 sm:pb-6">
        {failed && (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-destructive/25 bg-destructive/5 px-3 py-2 text-sm leading-5 text-destructive dark:text-rose-300"
          >
            <span className="min-w-0 wrap-anywhere">{uiText("无法读取 Telegram 设置")}</span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="shrink-0"
              onClick={onRetry}
            >
              {uiText("重试")}
            </Button>
          </div>
        )}
        {unavailable && (
          <div className="rounded-lg border border-destructive/25 bg-destructive/5 px-3 py-2 text-sm leading-5 text-destructive dark:text-rose-300">
            {uiText("服务端尚未配置通知加密密钥。")}
          </div>
        )}
        <form className="grid grid-cols-1 gap-4 @lg:grid-cols-2" onSubmit={submit}>
          <Field label="机器人令牌" htmlFor={botTokenId}>
            <PasswordInput
              id={botTokenId}
              value={botToken}
              onChange={(event) => setBotToken(event.target.value)}
              placeholder={item?.tokenSet ? uiText("留空以保留当前 Token") : "123456789:AA..."}
              disabled={unavailable || pending}
              autoComplete="new-password"
            />
          </Field>
          <Field label="聊天 ID" htmlFor={chatIdFieldId}>
            <Input
              id={chatIdFieldId}
              value={chatId}
              onChange={(event) => {
                chatIdEditedRef.current = true
                setChatId(event.target.value)
              }}
              placeholder={uiText("-1001234567890 或 @channel")}
              disabled={unavailable || pending}
              required
            />
          </Field>
          {needsPassword && (
            <Field label="当前密码" htmlFor={currentPasswordId} className="col-span-full">
              <PasswordInput
                id={currentPasswordId}
                value={currentPassword}
                onChange={(event) => setCurrentPassword(event.target.value)}
                placeholder={uiText("修改令牌 / 聊天 ID 或启用通知时需要验证")}
                disabled={unavailable || pending}
                autoComplete="current-password"
                required
              />
            </Field>
          )}
          {needsPassword && twoFactorEnabled && (
            <Field label="双因素验证码" htmlFor={twoFactorCodeId} className="col-span-full">
              <OneTimeCodeInput
                id={twoFactorCodeId}
                value={twoFactorCode}
                onValueChange={setTwoFactorCode}
                placeholder={uiText("6 位验证码")}
                disabled={unavailable || pending}
                required
              />
            </Field>
          )}
          <div className="col-span-full flex items-center gap-3 rounded-lg border border-border/70 bg-muted/30 px-3 py-2.5">
            <Switch
              checked={enabled}
              onCheckedChange={(checked) => {
                enabledEditedRef.current = true
                setEnabled(checked)
              }}
              disabled={unavailable || pending}
              aria-label={uiText("启用 Telegram 通知")}
            />
            <span className="text-sm">{uiText("启用通知渠道")}</span>
          </div>
          <div className="col-span-full flex flex-wrap items-center gap-2 border-t border-border/70 pt-4">
            <Button
              type="submit"
              className="h-auto min-h-11 min-w-0 wrap-anywhere whitespace-normal text-center @lg:min-h-9"
              disabled={
                unavailable ||
                pending ||
                !chatId.trim() ||
                (!item?.tokenSet && !botToken.trim()) ||
                (needsPassword && !currentPassword) ||
                (needsPassword && twoFactorEnabled && !twoFactorCode.trim())
              }
            >
              {pending && !failed ? uiText("处理中...") : uiText("保存")}
            </Button>
            <Button
              type="button"
              variant="outline"
              className="h-auto min-h-11 min-w-0 wrap-anywhere whitespace-normal text-center @lg:min-h-9"
              disabled={testDisabled}
              onClick={sendTest}
            >
              <RefreshCcw aria-hidden="true" />
              {targetChanged && item?.configured
                ? uiText("请先保存通知目标")
                : remaining > 0
                  ? uiText("{0} 秒后可测试", [remaining])
                  : uiText("发送测试")}
            </Button>
            {item?.configured && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="ml-auto size-11 shrink-0 text-muted-foreground hover:bg-destructive/10 hover:text-destructive dark:hover:text-rose-300 @lg:size-9"
                aria-label={uiText("删除 Telegram 配置")}
                title={uiText("删除 Telegram 配置")}
                disabled={pending}
                onClick={() => setConfirmOpen(true)}
              >
                <Trash2 className="h-4 w-4" />
              </Button>
            )}
          </div>
        </form>
        {(item?.lastDeliveredAt || item?.lastError) && (
          <div className="space-y-1 wrap-anywhere rounded-lg bg-muted/30 px-3 py-2.5 text-xs leading-5 text-muted-foreground">
            {item.lastDeliveredAt && (
              <div>
                {uiText("最近送达：{0}", [
                  new Date(item.lastDeliveredAt).toLocaleString(getInitialLanguage()),
                ])}
              </div>
            )}
            {item.lastError && (
              <div className="text-destructive dark:text-rose-300">
                {uiText("最近错误：{0}", [uiText(errorMessage(item.lastError))])}
              </div>
            )}
          </div>
        )}
      </CardContent>
      <ConfirmDialog
        open={confirmOpen && !!item?.configured}
        title={uiText("删除 Telegram 配置？")}
        description={uiText("待发送的 Telegram 通知也会一并取消。")}
        confirmText={uiText("删除配置")}
        destructive
        pending={pending}
        onOpenChange={setConfirmOpen}
        onConfirm={async () => {
          if (pending || saving.current) return
          saving.current = true
          try {
            await onDelete()
            resetFields()
            setConfirmOpen(false)
          } catch {
            // 失败提示由 mutation 的 onError 统一处理。
          } finally {
            saving.current = false
          }
        }}
      />
    </Card>
  )
}

function Field({
  label,
  htmlFor,
  children,
  className,
}: {
  label: string
  htmlFor: string
  children: React.ReactNode
  className?: string
}) {
  return (
    <div className={cn("min-w-0 space-y-2", className)}>
      <Label className="wrap-anywhere leading-5" htmlFor={htmlFor}>
        {uiText(label)}
      </Label>
      {children}
    </div>
  )
}
