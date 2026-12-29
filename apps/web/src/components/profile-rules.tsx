import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { ShieldCheck, Trash2 } from "lucide-react"
import type { ForwardAddress, MailRule, Mailbox, TelegramSettings } from "@/lib/api"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { OneTimeCodeInput } from "@/components/ui/one-time-code-input"
import { ProfileRuleList } from "@/components/profile-rule-list"
import { StatusBadge } from "@/components/status-badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { telegramBinding } from "@/lib/profile-telegram"
import { TelegramSettingsCard } from "@/components/telegram-settings-card"
import { isForwardEmail, type RuleCreatePayload } from "@/components/mail-rule-utils"
import { EmptyState } from "@/components/profile-fields"

const RuleForm = React.lazy(() =>
  import("@/components/profile-rule-form").catch(() => ({
    default: () => (
      <p role="alert" className="p-4 text-sm text-destructive">
        {uiText("规则编辑器加载失败，请刷新页面后重试。")}
      </p>
    ),
  }))
)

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
  forwardLoading,
  forwardFailed,
  onRetryForward,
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
  forwardLoading: boolean
  forwardFailed: boolean
  onRetryForward: () => void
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
  onVerifyForwardAddress: (id: string, code: string, email: string) => Promise<ForwardAddress>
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
          loading={forwardLoading}
          failed={forwardFailed}
          onRetry={onRetryForward}
          onRequest={onRequestForwardAddress}
          onVerify={onVerifyForwardAddress}
          onDelete={onDeleteForwardAddress}
        />
      )}
      <TelegramSettingsCard
        key={telegramBinding(telegram)}
        item={telegram}
        twoFactorEnabled={twoFactorEnabled}
        pending={telegramPending || !telegram}
        failed={telegramFailed}
        onRetry={onRetryTelegram}
        onSave={onSaveTelegram}
        onTest={onTestTelegram}
        onDelete={onDeleteTelegram}
      />
      <Dialog
        open={open}
        onOpenChange={(next) => {
          if (!creating) onOpenChange(next)
        }}
      >
        <DialogContent
          closeDisabled={creating}
          aria-describedby={undefined}
          className="flex h-dvh max-h-none w-screen max-w-none flex-col gap-0 overflow-hidden rounded-none bg-card p-0 sm:h-auto sm:max-h-[92dvh] sm:w-[min(94vw,64rem)] sm:rounded-lg"
        >
          <DialogHeader className="shrink-0 border-b px-4 py-4 pr-12 text-left sm:px-6 sm:pr-16">
            <DialogTitle className="text-lg leading-6">{uiText("新建规则")}</DialogTitle>
          </DialogHeader>
          {/* 每次打开都从默认邮箱开始，避免关闭动画或上次的选择触发额外的标签查询。 */}
          {open && (
            <React.Suspense
              fallback={
                <p role="status" className="p-4 text-sm">
                  {uiText("加载中...")}
                </p>
              }
            >
              <RuleForm
                creating={creating}
                onOpenChange={onOpenChange}
                mailboxes={mailboxes}
                defaultMailboxId={defaultMailboxId}
                canListLabels={canListLabels}
                canForward={canForward && !forwardLoading && !forwardFailed}
                forwardAddresses={forwardAddresses?.filter((item) => item.verified) || []}
                telegramReady={telegramReady}
                pending={pending}
                onCreate={onCreate}
              />
            </React.Suspense>
          )}
        </DialogContent>
      </Dialog>
    </div>
  )
}

function ForwardAddressesCard({
  items,
  pending,
  loading,
  failed,
  onRetry,
  onRequest,
  onVerify,
  onDelete,
}: {
  items: ForwardAddress[]
  loading: boolean
  failed: boolean
  onRetry: () => void
  pending: boolean
  onRequest: (email: string) => Promise<ForwardAddress>
  onVerify: (id: string, code: string, email: string) => Promise<ForwardAddress>
  onDelete: (id: string) => void
}) {
  useUiLanguage()

  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText("转发邮箱验证")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <ForwardAddressForm pending={pending || loading || failed} onRequest={onRequest} />
        {failed && (
          <div role="alert" className="flex items-center justify-between gap-2 text-sm">
            {uiText("无法刷新转发邮箱，请重试后再操作。")}
            <Button type="button" size="sm" variant="outline" disabled={loading} onClick={onRetry}>
              {uiText("重试")}
            </Button>
          </div>
        )}
        {items.map((item) => (
          <ForwardAddressRow
            // 地址 ID 按邮箱生成，重发或删除后重建仍然相同。旧验证码和确认框只属于原记录。
            key={JSON.stringify([
              item.id,
              item.email,
              item.createdAt,
              item.expiresAt,
              item.verifiedAt,
              item.verified,
            ])}
            item={item}
            pending={pending}
            unavailable={loading || failed}
            onVerify={onVerify}
            onDelete={onDelete}
          />
        ))}
        {!failed && items.length === 0 && (
          <EmptyState text={uiText(loading ? "加载中..." : "暂无已验证的转发邮箱")} />
        )}
      </CardContent>
    </Card>
  )
}

function ForwardAddressForm({
  pending,
  onRequest,
}: {
  pending: boolean
  onRequest: (email: string) => Promise<ForwardAddress>
}) {
  const [email, setEmail] = React.useState("")
  const sending = React.useRef(false)
  async function requestVerification(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const value = email.trim()
    if (pending || sending.current || !isForwardEmail(value)) return
    sending.current = true
    try {
      await onRequest(value)
      setEmail((current) => (current === email ? "" : current))
    } catch {
      // Mutation-level error handling shows the failure and the input remains available for retry.
    } finally {
      sending.current = false
    }
  }
  return (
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
  )
}

function ForwardAddressRow({
  item,
  pending,
  unavailable,
  onVerify,
  onDelete,
}: {
  item: ForwardAddress
  pending: boolean
  unavailable: boolean
  onVerify: (id: string, code: string, email: string) => Promise<ForwardAddress>
  onDelete: (id: string) => void
}) {
  useUiLanguage()

  const [code, setCode] = React.useState("")
  const [confirmOpen, setConfirmOpen] = React.useState(false)
  const verifying = React.useRef(false)
  async function verify(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending || unavailable || verifying.current || code.length !== 6) return
    verifying.current = true
    try {
      await onVerify(item.id, code, item.email)
      setCode((current) => (current === code ? "" : current))
    } catch {
      // Mutation-level error handling shows the failure and the code remains available for correction.
    } finally {
      verifying.current = false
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
          <Button size="sm" disabled={pending || unavailable || code.length !== 6}>
            {uiText("验证")}
          </Button>
        </form>
      )}
      <Button
        variant="ghost"
        size="icon"
        className="size-8 shrink-0 text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
        disabled={pending || unavailable}
        onClick={() => setConfirmOpen(true)}
        aria-label={uiText("移除转发邮箱")}
        title={uiText("移除转发邮箱")}
      >
        <Trash2 className="h-4 w-4" />
      </Button>
      <ConfirmDialog
        open={confirmOpen}
        title={uiText("移除转发邮箱？")}
        description={uiText(
          "移除 {0} 后，重新添加需要再次验证。若有规则仍在使用该地址，请先修改或删除这些规则。",
          [item.email]
        )}
        confirmText={uiText("移除")}
        destructive
        pending={pending}
        confirmDisabled={unavailable}
        onOpenChange={setConfirmOpen}
        onConfirm={() => {
          setConfirmOpen(false)
          onDelete(item.id)
        }}
      />
    </div>
  )
}
