import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  ArrowDown,
  ArrowUp,
  Check,
  Copy,
  Ellipsis,
  Eye,
  GripVertical,
  KeyRound,
  Link2,
  Mail,
  PencilLine,
  Plus,
  Save,
  Search,
  Trash2,
  Undo2,
  X,
} from "lucide-react"
import {
  api,
  ExternalImapAccount,
  ExternalImapAccountPayload,
  ExternalImapFolder,
  ExternalImapOAuthProvider,
  ExternalImapOAuthStartPayload,
  ExternalImapStorageMode,
  ExternalImapTlsMode,
  Mailbox,
  MailboxApplyOptions,
} from "@/lib/api"
import { cn } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { PasswordInput } from "@/components/ui/password-input"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { PaginationBar } from "@/components/ui/pagination-bar"
import {
  externalFolderChanges,
  externalFolderLimit,
  isExternalInbox,
  rebaseExternalFolderDraft,
  sameFolderNames,
} from "@/lib/external-folder-changes"
import { createTextMatcher } from "@/lib/text-matcher"
import { Badge } from "@/components/ui/badge"
import { StatusBadge } from "@/components/status-badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Checkbox } from "@/components/ui/checkbox"
import { Switch } from "@/components/ui/switch"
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
import { ConfirmDialog } from "@/components/confirm-dialog"
import { useOAuthRedirect } from "@/hooks/use-oauth-redirect"
import { toast } from "@/hooks/use-toast"
import {
  Field,
  EmptyState,
  ProfileRetryAlert,
  profileActionIconClassName,
} from "@/components/profile-fields"
import { refreshExternalImap } from "@/lib/profile-cache"
import { authSessionGeneration } from "@/lib/auth-session"
import {
  externalAccountWriteKey,
  externalFolderWriteKey,
  externalConfig,
  currentExternalTarget,
  externalPayloadFromAccount,
  externalConnectionChanged,
  externalTargetReady,
} from "@/lib/external-account"
import { formatDateTime } from "@/lib/profile-helpers"

type ApplyMailbox = (
  payload: Parameters<typeof api.applyMailbox>[0],
  domainName: string
) => Promise<void>

export function MailboxManagement({
  mailboxes,
  loading,
  failed,
  onRetry,
  applyOptions,
  applyOptionsLoading,
  applyOptionsFailed,
  onRetryApplyOptions,
  applyPending,
  mailboxQuota,
  selectedMailboxId,
  externalImapEnabled,
  externalGmailOAuthConfigured,
  externalOutlookOAuthConfigured,
  externalAccounts,
  externalPending: accountPending,
  externalLoading,
  externalPaused,
  externalFailed,
  onRetryExternal,
  externalTestingId,
  externalSyncingId,
  onSelect,
  onCopy,
  onOpen,
  onApply,
  onCreateExternal,
  onUpdateExternal,
  onDeleteExternal,
  onTestExternal,
  onSyncExternal,
}: {
  // 仅能自助申请时不提供目录，不能把它当作已查到的空列表。
  mailboxes: Mailbox[] | null
  loading: boolean
  failed: boolean
  onRetry: () => void
  applyOptions?: MailboxApplyOptions
  applyOptionsLoading: boolean
  applyOptionsFailed: boolean
  onRetryApplyOptions: () => void
  applyPending: boolean
  mailboxQuota?: { used: number; limit: number }
  selectedMailboxId: string
  externalImapEnabled: boolean
  externalGmailOAuthConfigured: boolean
  externalOutlookOAuthConfigured: boolean
  externalAccounts: ExternalImapAccount[]
  externalPending: boolean
  externalLoading: boolean
  externalPaused: boolean
  externalFailed: boolean
  onRetryExternal: () => void
  externalTestingId: string
  externalSyncingId: string
  onSelect: (id: string) => void
  onCopy: (text: string) => void
  onOpen: (id: string) => void
  onApply: ApplyMailbox
  onCreateExternal: (payload: ExternalImapAccountPayload) => Promise<boolean>
  onUpdateExternal: (
    account: ExternalImapAccount,
    payload: ExternalImapAccountPayload
  ) => Promise<boolean>
  onDeleteExternal: (account: ExternalImapAccount) => boolean
  onTestExternal: (account: ExternalImapAccount) => void
  onSyncExternal: (account: ExternalImapAccount) => void
}) {
  useUiLanguage()

  const [deleteExternalTarget, setDeleteExternalTarget] =
    React.useState<ExternalImapAccount | null>(null)
  const [folderVisibilityTarget, setFolderVisibilityTarget] =
    React.useState<ExternalImapAccount | null>(null)

  const deleteAccount =
    !externalFailed &&
    externalImapEnabled &&
    currentExternalTarget(deleteExternalTarget, externalAccounts)
  const folderAccount =
    externalImapEnabled && currentExternalTarget(folderVisibilityTarget, externalAccounts)
  React.useEffect(() => {
    if (folderVisibilityTarget && !folderAccount) {
      setFolderVisibilityTarget(null)
      toast({ title: uiText("邮箱配置已变化，请关闭窗口重新打开后重试"), variant: "destructive" })
    }
  }, [folderVisibilityTarget, folderAccount])
  const canApply = !!applyOptions?.enabled && (applyOptions.domains || []).length > 0
  const selectedMailbox = mailboxes?.find((item) => item.id === selectedMailboxId)
  const externalMailbox = selectedMailbox ?? mailboxes?.[0]
  const qc = useQueryClient()
  const reauthorizing = React.useRef<ExternalImapAccount | null>(null)
  const oauth = useOAuthRedirect(
    externalImapEnabled
      ? JSON.stringify([
          externalMailbox?.id,
          externalGmailOAuthConfigured,
          externalOutlookOAuthConfigured,
        ])
      : null
  )
  // 重新授权的账号可能不属于当前选中的邮箱。轮询只更新状态时保留请求，
  // 账号被替换、删除或无法再核实时立即撤销旧跳转。
  const { pending: oauthPending, cancel: cancelOAuth } = oauth
  React.useLayoutEffect(() => {
    const target = reauthorizing.current
    if (!oauthPending) reauthorizing.current = null
    else if (target && (externalFailed || !currentExternalTarget(target, externalAccounts)))
      cancelOAuth()
  }, [cancelOAuth, externalAccounts, externalFailed, oauthPending])
  const externalPending = accountPending || oauth.pending
  function startOAuth(
    provider: ExternalImapOAuthProvider,
    payload: Omit<ExternalImapOAuthStartPayload, "enabled" | "syncReadState">,
    target?: ExternalImapAccount
  ) {
    if (externalPending || (provider !== "gmail" && provider !== "outlook")) return
    void oauth.start(
      provider,
      async (signal) => {
        reauthorizing.current = target ?? null
        function checkTarget() {
          if (target && !externalTargetReady(qc, target))
            throw new ApiError(409, "邮箱配置已变化，请关闭窗口重新打开后重试")
        }
        checkTarget()
        const result = await api.startExternalImapOAuth(
          provider,
          { ...payload, syncReadState: true, enabled: true },
          signal
        )
        checkTarget()
        return result?.url
      },
      (message) =>
        toast({ title: uiText("授权失败"), description: message, variant: "destructive" })
    )
  }
  function onReauthorizeExternal(account: ExternalImapAccount) {
    if (!account.oauthProvider) return
    startOAuth(
      account.oauthProvider,
      {
        accountId: account.id,
        mailboxId: account.mailboxId,
        email: account.username,
        storageMode: account.storageMode,
      },
      account
    )
  }
  return (
    <div className="space-y-6">
      <Card className="overflow-hidden">
        <CardHeader>
          <div className="flex flex-wrap items-end justify-between gap-3">
            <div className="min-w-0">
              <h2 className="text-base font-semibold tracking-tight">{uiText("邮箱账号")}</h2>
              {mailboxes && (
                <p className="text-sm text-muted-foreground">
                  {uiText("管理可用于收发信的邮箱地址与当前发件身份。")}
                </p>
              )}
            </div>
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
              {mailboxQuota && (
                <Badge variant="secondary" className="font-normal">
                  {uiText("邮箱额度{0}{1}", [
                    " ",
                    mailboxQuota.limit > 0
                      ? `${mailboxQuota.used} / ${mailboxQuota.limit}`
                      : uiText("{0} / 不限", [mailboxQuota.used]),
                  ])}
                </Badge>
              )}
              {applyOptionsLoading && !applyOptions && (
                <span role="status" className="text-sm text-muted-foreground">
                  {uiText("正在加载邮箱申请选项…")}
                </span>
              )}
              {applyOptions?.enabled && (
                <ApplyMailboxDialog
                  options={applyOptions}
                  pending={applyPending}
                  checking={applyOptionsLoading}
                  failed={applyOptionsFailed}
                  onRetry={onRetryApplyOptions}
                  onApply={onApply}
                />
              )}
            </div>
          </div>
        </CardHeader>
        <CardContent className="space-y-4">
          {applyOptionsFailed && (
            <ProfileRetryAlert
              retryLabel={uiText("重试加载申请选项")}
              aria-busy={applyOptionsLoading}
              onRetry={onRetryApplyOptions}
              disabled={applyOptionsLoading}
            >
              {uiText(applyOptions ? "邮箱申请选项刷新失败" : "邮箱申请选项加载失败")}
            </ProfileRetryAlert>
          )}
          {failed && (
            <ProfileRetryAlert aria-busy={loading} onRetry={onRetry} disabled={loading}>
              {uiText("邮箱账号加载失败")}
            </ProfileRetryAlert>
          )}
          {mailboxes?.length ? (
            <OwnedMailboxList
              mailboxes={mailboxes}
              selectedMailbox={selectedMailbox}
              onCopy={onCopy}
              onOpen={onOpen}
              onSelect={onSelect}
            />
          ) : loading ? (
            <div role="status" className="text-sm text-muted-foreground">
              {uiText("加载中...")}
            </div>
          ) : (
            mailboxes &&
            !failed && (
              <EmptyState text={canApply ? "暂无邮箱账号，点击申请邮箱创建" : "暂无邮箱账号"} />
            )
          )}
        </CardContent>
      </Card>
      {externalImapEnabled && (
        <Card className="overflow-hidden">
          <CardHeader className="gap-3 border-b border-border/70 pb-4">
            <div className="flex flex-wrap items-start justify-between gap-4">
              <div className="min-w-0 grow basis-60">
                <CardTitle>{uiText("外部 IMAP 接入")}</CardTitle>
                <p className="text-sm text-muted-foreground">
                  {uiText("接入其他邮箱，可选择同步到本地，或每次打开时直接从远端读取。")}
                </p>
              </div>
              <div className="min-w-0 max-w-full">
                <ExternalImapDialog
                  mailboxId={externalMailbox?.id || ""}
                  disabled={!externalMailbox}
                  pending={externalPending}
                  onSubmit={onCreateExternal}
                />
              </div>
            </div>
            <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
              <span>{uiText("或使用 OAuth")}</span>
              <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                <ExternalImapOAuthDialog
                  key={"gmail:" + externalMailbox?.id}
                  provider="gmail"
                  selectedMailbox={externalMailbox}
                  configured={externalGmailOAuthConfigured}
                  disabled={!externalMailbox}
                  pending={externalPending}
                  onStart={startOAuth}
                  onCancel={oauth.cancel}
                  compact
                />
                <ExternalImapOAuthDialog
                  key={"outlook:" + externalMailbox?.id}
                  provider="outlook"
                  selectedMailbox={externalMailbox}
                  configured={externalOutlookOAuthConfigured}
                  disabled={!externalMailbox}
                  pending={externalPending}
                  onStart={startOAuth}
                  onCancel={oauth.cancel}
                  compact
                />
              </div>
            </div>
          </CardHeader>
          <CardContent className="p-0">
            {renderExternalAccountStatus()}
            {externalAccounts.length > 0 && (
              <>
                <div className="border-b border-border/70 px-4 py-2 text-xs font-medium text-muted-foreground sm:px-5">
                  {uiText("已接入账号")} · {externalAccounts.length}
                </div>
                <div className="divide-y divide-border/70">
                  {externalAccounts.map((account) => {
                    const local = account.storageMode === "local"
                    const testing = externalTestingId === account.id
                    const syncing = externalSyncingId === account.id
                    return (
                      <div
                        key={account.id}
                        data-external-account-id={account.id}
                        className="p-4 sm:p-5"
                      >
                        <div className="flex flex-wrap items-start justify-between gap-4">
                          <div className="min-w-0 grow basis-60 space-y-1">
                            <div className="flex flex-wrap items-center gap-2">
                              <div className="min-w-0 truncate text-sm font-medium">
                                {account.name}
                              </div>
                              <StatusBadge tone={account.enabled ? "success" : "muted"}>
                                {account.enabled ? uiText("已启用") : uiText("已停用")}
                              </StatusBadge>
                              <Badge variant="secondary">
                                {local ? uiText("本地存储") : uiText("远端直连")}
                              </Badge>
                            </div>
                            <div className="truncate text-sm text-muted-foreground">
                              {account.username}
                            </div>
                            <div className="truncate text-xs text-muted-foreground">
                              {account.host}:{account.port} · {account.tlsMode.toUpperCase()}
                              {account.authMode === "oauth2"
                                ? ` · ${externalOAuthProviderLabel(account.oauthProvider)}`
                                : ""}
                            </div>
                            {mailboxes && mailboxes.length > 1 && (
                              <div className="truncate text-xs text-muted-foreground">
                                {uiText("归属邮箱：{0}", [
                                  mailboxes.find((item) => item.id === account.mailboxId)
                                    ?.address || account.mailboxId,
                                ])}
                              </div>
                            )}
                            <div className="break-words text-xs text-muted-foreground">
                              {uiText("状态：{0}{1}{2}", [
                                uiText(externalStatusLabel(account.lastStatus)),
                                account.lastSyncAt
                                  ? uiText(" · 最近同步 {0}", [formatDateTime(account.lastSyncAt)])
                                  : "",
                                account.lastError
                                  ? ` · ${uiText(errorMessage(account.lastError))}`
                                  : "",
                              ])}
                            </div>
                          </div>
                          <div
                            data-external-account-actions
                            className="flex min-w-0 max-w-full flex-wrap items-center gap-2"
                          >
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              className="min-w-0 max-w-full"
                              disabled={externalPending}
                              onClick={() => onTestExternal(account)}
                            >
                              <ActionLabel
                                icon={Link2}
                                pendingText={testing ? uiText("测试中...") : undefined}
                              >
                                {uiText("测试")}
                              </ActionLabel>
                            </Button>
                            {local && (
                              <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                className="min-w-0 max-w-full"
                                disabled={externalPending}
                                onClick={() => onSyncExternal(account)}
                              >
                                <RefreshIcon active={syncing} />
                                <span className="truncate">
                                  {syncing ? uiText("同步中...") : uiText("同步")}
                                </span>
                              </Button>
                            )}
                            <ExternalImapDialog
                              account={account}
                              // 编辑必须提交账号自己的归属邮箱：列表不按当前选中邮箱
                              // 过滤，把默认接入邮箱写回去会把账号改绑到另一个
                              // 邮箱并删掉已同步的邮件。
                              mailboxId={account.mailboxId || externalMailbox?.id || ""}
                              pending={externalPending}
                              onSubmit={(payload) => onUpdateExternal(account, payload)}
                            />
                            <DropdownMenu>
                              <DropdownMenuTrigger asChild>
                                <Button
                                  className="size-8"
                                  type="button"
                                  variant="ghost"
                                  size="icon"
                                  aria-label={uiText("更多操作")}
                                  disabled={externalPending}
                                >
                                  <Ellipsis aria-hidden="true" />
                                </Button>
                              </DropdownMenuTrigger>
                              <DropdownMenuContent align="end">
                                <DropdownMenuItem
                                  onSelect={() => setFolderVisibilityTarget(account)}
                                >
                                  <Eye className="h-4 w-4" />
                                  {uiText("文件夹显示")}
                                </DropdownMenuItem>
                                {account.authMode === "oauth2" && (
                                  <DropdownMenuItem onSelect={() => onReauthorizeExternal(account)}>
                                    <KeyRound className="h-4 w-4" />
                                    {uiText("重新授权")}
                                  </DropdownMenuItem>
                                )}
                                <DropdownMenuSeparator />
                                <DropdownMenuItem
                                  onSelect={() =>
                                    onUpdateExternal(account, {
                                      ...externalPayloadFromAccount(account),
                                      enabled: !account.enabled,
                                    })
                                  }
                                >
                                  {account.enabled ? uiText("停用") : uiText("启用")}
                                </DropdownMenuItem>
                                <DropdownMenuSeparator />
                                <DropdownMenuItem
                                  variant="destructive"
                                  onSelect={() => setDeleteExternalTarget(account)}
                                >
                                  <Trash2 className="h-4 w-4" />
                                  {uiText("删除")}
                                </DropdownMenuItem>
                              </DropdownMenuContent>
                            </DropdownMenu>
                          </div>
                        </div>
                      </div>
                    )
                  })}
                </div>
              </>
            )}
          </CardContent>
        </Card>
      )}
      <ConfirmDialog
        open={!!deleteExternalTarget}
        title="删除外部邮箱？"
        description={
          deleteAccount
            ? [
                deleteAccount.username,
                deleteAccount.host + ":" + deleteAccount.port,
                uiText("会同时删除已经同步到本地的全部邮件和镜像文件夹，无法恢复。"),
              ].join("\n")
            : uiText("邮箱配置已变化，请关闭窗口重新打开后重试")
        }
        confirmDisabled={!deleteAccount}
        confirmText="删除"
        destructive
        pending={externalPending}
        onOpenChange={(next) => {
          if (!next) setDeleteExternalTarget(null)
        }}
        onConfirm={() => {
          if (!deleteAccount || externalPending) return
          if (onDeleteExternal(deleteAccount)) setDeleteExternalTarget(null)
        }}
      />
      {folderAccount && (
        <ExternalFolderVisibilityDialog
          key={folderAccount.id}
          account={folderAccount}
          onClose={() => setFolderVisibilityTarget(null)}
        />
      )}
    </div>
  )

  function renderExternalAccountStatus() {
    if (!mailboxes) return null
    if (externalPaused || (externalLoading && !externalFailed)) {
      return (
        <div role="status" className="p-4 text-sm text-muted-foreground sm:p-5">
          {uiText(externalPaused ? "联网后将继续加载外部 IMAP 账号" : "正在加载外部 IMAP 账号…")}
        </div>
      )
    }
    if (externalFailed) {
      return (
        <ProfileRetryAlert
          className="p-4 sm:p-5"
          retryLabel={uiText("重试加载外部账号")}
          aria-busy={externalLoading}
          onRetry={onRetryExternal}
          disabled={externalLoading}
        >
          {uiText(
            externalAccounts.length
              ? "外部 IMAP 账号刷新失败，当前显示上次加载的账号"
              : "外部 IMAP 账号加载失败"
          )}
        </ProfileRetryAlert>
      )
    }
    if (externalAccounts.length) return null
    return (
      <div className="p-6">
        <EmptyState text={uiText("暂无外部 IMAP 账号")} />
      </div>
    )
  }
}

const mailboxesPerPage = 25

// 只筛选账号卡片。当前身份和外部 IMAP 设置始终从完整列表读取。
function OwnedMailboxList({
  mailboxes,
  selectedMailbox,
  onSelect,
  onCopy,
  onOpen,
}: {
  mailboxes: Mailbox[]
  selectedMailbox?: Mailbox
  onSelect: (id: string) => void
  onCopy: (text: string) => void
  onOpen: (id: string) => void
}) {
  const [search, setSearch] = React.useState("")
  const [page, setPage] = React.useState(1)
  const [selectedId, setSelectedId] = React.useState(selectedMailbox?.id)
  if (selectedId !== selectedMailbox?.id) {
    setSelectedId(selectedMailbox?.id)
    setSearch("")
    setPage(1)
  }
  const input = React.useRef<HTMLInputElement>(null)
  const list = React.useRef<HTMLDivElement>(null)
  const pendingFocus = React.useRef<{ id: string; trigger: HTMLButtonElement } | null>(null)
  React.useLayoutEffect(() => {
    const pending = pendingFocus.current
    pendingFocus.current = null
    if (!pending || pending.id !== selectedMailbox?.id) return
    if (
      document.activeElement !== pending.trigger &&
      (pending.trigger.isConnected || document.activeElement !== document.body)
    )
      return
    const card = Array.from(
      list.current?.querySelectorAll<HTMLElement>("[data-mailbox-id]") ?? []
    ).find((item) => item.dataset.mailboxId === pending.id)
    card?.querySelector<HTMLButtonElement>("[data-mailbox-copy]")?.focus({ preventScroll: true })
  }, [selectedMailbox?.id])
  const matches = React.useMemo(() => {
    const match = createTextMatcher(search)
    const filtered = mailboxes.filter((item) => match(item.address, item.displayName))
    const index = selectedMailbox ? filtered.indexOf(selectedMailbox) : -1
    if (index > 0) filtered.unshift(...filtered.splice(index, 1))
    return filtered
  }, [mailboxes, selectedMailbox, search])
  const pages = Math.max(1, Math.ceil(matches.length / mailboxesPerPage))
  const currentPage = Math.min(page, pages)
  React.useEffect(() => setPage((value) => Math.min(value, pages)), [pages])
  const start = (currentPage - 1) * mailboxesPerPage
  const rows = matches.slice(start, start + mailboxesPerPage)
  function changeSearch(value: string) {
    setSearch(value)
    setPage(1)
  }
  return (
    <div ref={list} className="scroll-mt-4 space-y-3">
      {(mailboxes.length > 1 || search) && (
        <div className="flex flex-wrap items-center gap-2">
          <div className="group/search relative min-w-0 flex-1 basis-56">
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-icon-muted transition-colors group-hover/search:text-icon-hover group-focus-within/search:text-icon-hover"
            />
            <Input
              ref={input}
              type="search"
              className="px-9 [&::-webkit-search-cancel-button]:hidden"
              aria-label={uiText("搜索邮箱账号")}
              placeholder={uiText("搜索邮箱地址或显示名称")}
              value={search}
              onChange={(event) => changeSearch(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Escape" && !event.nativeEvent.isComposing) changeSearch("")
              }}
            />
            {search && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="absolute right-0 top-0 size-9"
                aria-label={uiText("清空搜索")}
                onClick={() => {
                  changeSearch("")
                  input.current?.focus()
                }}
              >
                <X />
              </Button>
            )}
          </div>
          <span role="status" className="text-xs tabular-nums text-muted-foreground">
            {uiText("{0} / {1} 个邮箱", [matches.length, mailboxes.length])}
          </span>
        </div>
      )}
      {selectedMailbox && !rows.includes(selectedMailbox) && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span className="min-w-0 max-w-full truncate" title={selectedMailbox.address}>
            {uiText("当前发件身份：{0}", [selectedMailbox.address])}
          </span>
          <Button
            type="button"
            size="sm"
            variant="outline"
            className={cn("min-w-0 max-w-full", profileActionIconClassName)}
            onClick={() => changeSearch("")}
          >
            <ActionLabel icon={Mail}>{uiText("定位当前邮箱")}</ActionLabel>
          </Button>
        </div>
      )}
      <PaginationBar
        page={currentPage}
        totalPages={pages}
        totalItems={matches.length}
        onPageChange={setPage}
      />
      <div className="grid grid-cols-1 gap-2">
        {rows.map((m) => {
          const current = selectedMailbox?.id === m.id
          return (
            <Card
              key={m.id}
              data-mailbox-id={m.id}
              className={cn("overflow-hidden", current && "border-brand/60")}
            >
              <CardContent className="flex flex-wrap items-center justify-between gap-3 p-4">
                <div className="flex min-w-0 grow basis-52 items-center gap-3">
                  <div className="min-w-0">
                    <div className="truncate text-sm font-medium">{m.address}</div>
                    {m.displayName && (
                      <div className="mt-1 truncate text-xs text-muted-foreground">
                        {m.displayName}
                      </div>
                    )}
                  </div>
                  {current && <Badge className="shrink-0">{uiText("当前")}</Badge>}
                </div>
                <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
                  {!current && (
                    <Button
                      variant="outline"
                      size="sm"
                      className={cn("min-w-0 max-w-full", profileActionIconClassName)}
                      onClick={(event) => {
                        pendingFocus.current =
                          event.detail === 0 ? { id: m.id, trigger: event.currentTarget } : null
                        list.current?.scrollIntoView({ block: "start" })
                        onSelect(m.id)
                      }}
                    >
                      <ActionLabel icon={Check}>{uiText("设为当前")}</ActionLabel>
                    </Button>
                  )}
                  <Button
                    data-mailbox-copy
                    variant="outline"
                    size="sm"
                    className={cn("min-w-0 max-w-full", profileActionIconClassName)}
                    onClick={() => onCopy(m.address)}
                  >
                    <ActionLabel icon={Copy}>{uiText("复制")}</ActionLabel>
                  </Button>
                  <Button size="sm" className="min-w-0 max-w-full" onClick={() => onOpen(m.id)}>
                    <ActionLabel icon={Mail}>{uiText("进入邮箱")}</ActionLabel>
                  </Button>
                </div>
              </CardContent>
            </Card>
          )
        })}
        {!matches.length && <EmptyState text="没有匹配的邮箱账号" />}
      </div>
    </div>
  )
}

function ApplyMailboxDialog({
  options,
  pending,
  checking,
  failed,
  onRetry,
  onApply,
}: {
  options: MailboxApplyOptions
  pending: boolean
  checking: boolean
  failed: boolean
  onRetry: () => void
  onApply: ApplyMailbox
}) {
  useUiLanguage()

  const [open, setOpen] = React.useState(false)
  const submitting = React.useRef(false)
  const triggerId = React.useId()
  const warningId = React.useId()
  const [reviewed, setReviewed] = React.useState<MailboxApplyOptions["domains"][number]>()
  const selected = options.domains.find(
    (domain) => domain.id === reviewed?.id && domain.name === reviewed.name
  )
  // 域名短暂下线后即使重新出现，也需要用户再次确认后缀。
  if (reviewed && !selected) setReviewed(undefined)
  const first = options.domains[0]

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending || checking || failed || submitting.current || !selected) return
    const formElement = event.currentTarget
    const form = new FormData(formElement)
    submitting.current = true
    try {
      await onApply(
        {
          domainId: selected.id,
          localPart: String(form.get("localPart") || ""),
          displayName: String(form.get("displayName") || ""),
        },
        selected.name
      )
      formElement.reset()
      setOpen(false)
    } catch {
      // The mutation reports the failure to the user.
    } finally {
      submitting.current = false
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!submitting.current) setOpen(next)
      }}
    >
      {first && (
        <Button
          type="button"
          className="min-w-0 max-w-full"
          disabled={pending}
          onClick={() => {
            setReviewed(first)
            setOpen(true)
          }}
        >
          <ActionLabel icon={Plus}>{uiText("申请邮箱")}</ActionLabel>
        </Button>
      )}
      <DialogContent className="max-h-[92dvh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{uiText("申请邮箱")}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submit}>
          {checking && (
            <p role="status" className="text-sm text-muted-foreground">
              {uiText("正在核对邮箱申请选项，请稍后…")}
            </p>
          )}
          {failed && (
            <ProfileRetryAlert
              aria-busy={checking}
              disabled={checking || pending}
              onRetry={onRetry}
            >
              {uiText("邮箱申请选项加载失败")}
            </ProfileRetryAlert>
          )}
          <Field label={uiText("邮箱前缀")}>
            <Input name="localPart" disabled={pending} autoFocus required placeholder="your-name" />
          </Field>
          <div className="space-y-2">
            <Label htmlFor={triggerId}>{uiText("域名后缀")}</Label>
            <Select
              disabled={pending || !first}
              value={selected?.id ?? ""}
              onValueChange={(id) =>
                setReviewed(options.domains.find((domain) => domain.id === id))
              }
            >
              <SelectTrigger
                id={triggerId}
                aria-invalid={!selected}
                aria-describedby={selected ? undefined : warningId}
              >
                <SelectValue placeholder={uiText("选择域名")} />
              </SelectTrigger>
              <SelectContent>
                {options.domains.map((domain) => (
                  <SelectItem key={domain.id} value={domain.id}>
                    @{domain.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {!selected && (
              <p id={warningId} role="alert" className="text-sm text-destructive">
                {uiText(first ? "原邮箱域名已不可用，请重新选择" : "暂无可用域名，请稍后再试")}
              </p>
            )}
          </div>
          <Field label={uiText("显示名称")}>
            <Input name="displayName" disabled={pending} placeholder={uiText("可选")} />
          </Field>
          <DialogFooter className="gap-2 [&>button]:min-w-0 [&>button]:w-full sm:[&>button]:w-auto">
            <Button
              type="button"
              variant="outline"
              className={profileActionIconClassName}
              disabled={pending}
              onClick={() => setOpen(false)}
            >
              <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
            </Button>
            <Button disabled={pending || checking || failed || !selected}>
              <ActionLabel icon={Plus} pendingText={pending ? uiText("申请中...") : undefined}>
                {uiText("申请")}
              </ActionLabel>
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ExternalImapOAuthDialog({
  provider,
  selectedMailbox,
  configured,
  disabled,
  pending,
  compact,
  onStart,
  onCancel,
}: {
  provider: ExternalImapOAuthProvider
  selectedMailbox?: Mailbox
  configured: boolean
  disabled?: boolean
  pending: boolean
  compact?: boolean
  onCancel: () => void
  onStart: (
    provider: ExternalImapOAuthProvider,
    payload: { mailboxId: string; email: string; storageMode: ExternalImapStorageMode }
  ) => void
}) {
  useUiLanguage()

  const [open, setOpen] = React.useState(false)
  const [storageMode, setStorageMode] = React.useState<ExternalImapStorageMode>("local")
  const label = provider === "gmail" ? "Gmail OAuth" : "Microsoft 365 / Outlook OAuth"

  function changeOpen(next: boolean) {
    if (!next) onCancel()
    setOpen(next)
  }

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending || !configured || !selectedMailbox) return
    const form = new FormData(event.currentTarget)
    onStart(provider, {
      mailboxId: selectedMailbox.id,
      email: String(form.get("email") || ""),
      storageMode,
    })
  }

  return (
    <Dialog open={open} onOpenChange={changeOpen}>
      <Button
        type="button"
        variant={compact ? "ghost" : "outline"}
        size={compact ? "sm" : "default"}
        className="min-w-0 max-w-full"
        disabled={disabled || pending || !configured}
        title={
          configured
            ? undefined
            : uiText("管理员尚未在本站配置该服务商的 OAuth 客户端，暂时无法使用")
        }
        onClick={() => setOpen(true)}
      >
        <span className="truncate">{uiText(label)}</span>
        {!configured && <span className="shrink-0">{uiText("（未配置）")}</span>}
      </Button>
      <DialogContent className="max-h-[92dvh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{uiText(label)}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submit}>
          <div className="rounded-lg border bg-muted/30 p-3 text-sm text-muted-foreground">
            {uiText(
              "OAuth 只适用于{0}{1}{2}托管邮箱。自建域名邮箱请使用“添加外部邮箱”的普通 IMAP 方式。",
              [
                " ",
                provider === "gmail" ? "Google Gmail" : "Microsoft 365 / Outlook / Exchange Online",
                " ",
              ]
            )}
          </div>
          <Field label={uiText("外部邮箱地址（可选）")}>
            <Input
              disabled={pending}
              name="email"
              type="email"
              placeholder={selectedMailbox?.address || "name@example.com"}
            />
          </Field>
          <div className="text-xs text-muted-foreground">
            {uiText(
              "留空时用 OAuth 返回的授权身份。Outlook 建议填邮箱主地址（如 al-xjh@outlook.com）——微软返回的常常只是登录别名，别名连不上 IMAP；填了会优先用它登录。"
            )}
          </div>
          <Select
            disabled={pending}
            value={storageMode}
            onValueChange={(value) => setStorageMode(value as ExternalImapStorageMode)}
          >
            <Field label={uiText("存储模式")}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
            </Field>
            <SelectContent>
              <SelectItem value="local">{uiText("同步到本地")}</SelectItem>
              <SelectItem value="remote">{uiText("远端直连")}</SelectItem>
            </SelectContent>
          </Select>
          <DialogFooter className="gap-2 [&>button]:w-full sm:[&>button]:w-auto">
            <Button type="button" variant="outline" onClick={() => changeOpen(false)}>
              {uiText("取消")}
            </Button>
            <Button disabled={pending || !configured || !selectedMailbox}>
              <ActionLabel icon={KeyRound} pendingText={pending ? uiText("跳转中...") : undefined}>
                {uiText("前往授权")}
              </ActionLabel>
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ExternalImapDialog({
  account,
  mailboxId,
  disabled,
  pending,
  onSubmit,
}: {
  account?: ExternalImapAccount
  mailboxId: string
  disabled?: boolean
  pending: boolean
  onSubmit: (payload: ExternalImapAccountPayload) => Promise<boolean>
}) {
  useUiLanguage()

  const [initialConfig, setInitialConfig] = React.useState<string | null>(null)
  const open = initialConfig !== null
  const conflict = open && initialConfig !== externalConfig(mailboxId, account)
  const submitting = React.useRef(false)
  const [tlsMode, setTlsMode] = React.useState<ExternalImapTlsMode>(account?.tlsMode || "tls")
  const [port, setPort] = React.useState(
    String(account?.port || defaultExternalPort(account?.tlsMode || "tls"))
  )
  const [storageMode, setStorageMode] = React.useState<ExternalImapStorageMode>(
    account?.storageMode || "local"
  )
  // OAuth 账号的服务器与用户名由授权流程决定，直接改会让旧 token 配新用户名
  // 而永久登不上；这些字段只读，凭据更新走卡片上的「重新授权」。
  const oauthAccount = account?.authMode === "oauth2"
  const [syncReadState, setSyncReadState] = React.useState(account?.syncReadState ?? true)
  const [enabled, setEnabled] = React.useState(account?.enabled ?? true)
  // 改连接参数需二次确认时暂存待提交的 payload（替代原生 window.confirm）。
  const [pendingPayload, setPendingPayload] = React.useState<ExternalImapAccountPayload | null>(
    null
  )
  React.useEffect(() => {
    if (conflict || !open) setPendingPayload(null)
  }, [conflict, open])

  function openDialog() {
    setInitialConfig(externalConfig(mailboxId, account))
    const nextTlsMode = account?.tlsMode || "tls"
    setTlsMode(nextTlsMode)
    setPort(String(account?.port || defaultExternalPort(nextTlsMode)))
    setStorageMode(account?.storageMode || "local")
    setSyncReadState(account?.syncReadState ?? true)
    setEnabled(account?.enabled ?? true)
  }

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!open || conflict || pending || submitting.current || pendingPayload) return
    const form = new FormData(event.currentTarget)
    // OAuth 账号的服务器/用户名/端口输入框是 disabled 的（凭据只能走「重新授权」）。
    // FormData 不收集 disabled 控件，直接读表单会拿到空串 → 后端 normalize 先报
    // `host is required`，改名 / 切存储模式 / 改「同步已读状态」全部 400。
    // 这里对这三个字段回退到账号已存值；非 OAuth 账号行为不变。
    const hostValue = form.get("host")
    const usernameValue = form.get("username")
    const portNumber = Number(port.trim())
    if (!Number.isInteger(portNumber) || portNumber < 1 || portNumber > 65535) {
      toast({ title: uiText("端口必须是 1-65535 之间的整数"), variant: "destructive" })
      return
    }
    const payload: ExternalImapAccountPayload = {
      mailboxId,
      name: String(form.get("name") || ""),
      host: String(hostValue ?? account?.host ?? ""),
      port: portNumber,
      tlsMode,
      username: String(usernameValue ?? account?.username ?? ""),
      password: String(form.get("password") || ""),
      storageMode,
      syncReadState,
      enabled,
    }
    // 改连接参数会让服务端清空已同步邮件：提交前明确确认。
    if (account && externalConnectionChanged(account, payload)) {
      setPendingPayload(payload)
      return
    }
    void submitPayload(payload)
  }

  async function submitPayload(payload: ExternalImapAccountPayload) {
    if (!open || conflict || pending || submitting.current) return
    submitting.current = true
    try {
      if (await onSubmit(payload)) setInitialConfig(null)
    } finally {
      submitting.current = false
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next && !pending && !submitting.current) setInitialConfig(null)
      }}
    >
      <ConfirmDialog
        open={open && !conflict && pendingPayload !== null}
        title="修改服务器/账号/绑定邮箱会删除已同步的邮件并重新同步，确定继续？"
        destructive
        pending={pending}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setPendingPayload(null)
        }}
        onConfirm={() => {
          if (pending) return
          const payload = pendingPayload
          setPendingPayload(null)
          if (payload) void submitPayload(payload)
        }}
      />
      <Button
        type="button"
        variant={account ? "outline" : "default"}
        size={account ? "sm" : "default"}
        className="min-w-0 max-w-full"
        disabled={disabled || pending}
        onClick={openDialog}
      >
        <ActionLabel icon={account ? PencilLine : Plus}>
          {account ? uiText("编辑") : uiText("添加外部邮箱")}
        </ActionLabel>
      </Button>
      <DialogContent className="max-h-[92dvh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{account ? uiText("编辑外部 IMAP") : uiText("添加外部 IMAP")}</DialogTitle>
        </DialogHeader>
        {conflict && (
          <p role="alert" className="text-sm text-destructive">
            {uiText("邮箱配置已变化，请关闭窗口重新打开后重试")}
          </p>
        )}
        <form className="space-y-4" onSubmit={submit}>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label={uiText("显示名称")}>
              <Input
                name="name"
                disabled={pending || conflict}
                defaultValue={account?.name || ""}
                placeholder={uiText("Gmail / 工作邮箱")}
              />
            </Field>
            <Field label={uiText("用户名")}>
              <Input
                name="username"
                defaultValue={account?.username || ""}
                required
                disabled={pending || conflict || oauthAccount}
                placeholder="name@example.com"
              />
            </Field>
            <Field label={uiText("服务器")}>
              <Input
                name="host"
                defaultValue={account?.host || ""}
                required
                disabled={pending || conflict || oauthAccount}
                placeholder="imap.example.com"
              />
            </Field>
            <Field label={uiText("端口")}>
              <Input
                name="port"
                type="number"
                min={1}
                max={65535}
                required
                disabled={pending || conflict || oauthAccount}
                value={port}
                onChange={(event) => setPort(event.target.value)}
              />
            </Field>
            <Select
              value={tlsMode}
              disabled={pending || conflict || oauthAccount}
              onValueChange={(value) => {
                const next = value as ExternalImapTlsMode
                setPort((current) =>
                  Number(current) === defaultExternalPort(tlsMode)
                    ? String(defaultExternalPort(next))
                    : current
                )
                setTlsMode(next)
              }}
            >
              <Field label={uiText("加密方式")}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
              </Field>
              <SelectContent>
                <SelectItem value="tls">SSL/TLS</SelectItem>
                <SelectItem value="starttls">STARTTLS</SelectItem>
                <SelectItem value="plain">{uiText("不加密")}</SelectItem>
              </SelectContent>
            </Select>
            <Select
              disabled={pending || conflict}
              value={storageMode}
              onValueChange={(value) => setStorageMode(value as ExternalImapStorageMode)}
            >
              <Field label={uiText("存储模式")}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
              </Field>
              <SelectContent>
                <SelectItem value="local">{uiText("同步到本地")}</SelectItem>
                <SelectItem value="remote">{uiText("远端直连")}</SelectItem>
              </SelectContent>
            </Select>
          </div>
          {!oauthAccount && (
            <Field label={account ? uiText("密码（留空则不修改）") : uiText("密码")}>
              <PasswordInput
                name="password"
                disabled={pending || conflict}
                required={!account}
                placeholder={account ? uiText("不修改请留空") : uiText("外部邮箱密码或授权码")}
              />
            </Field>
          )}
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="flex items-center gap-2 rounded-lg border border-border/70 bg-muted/20 p-3 text-sm transition-colors hover:bg-muted/40">
              <Checkbox
                disabled={pending || conflict}
                checked={syncReadState}
                onCheckedChange={(checked) => setSyncReadState(checked === true)}
              />
              {uiText("同步已读状态")}
            </label>
            <label className="flex items-center gap-2 rounded-lg border border-border/70 bg-muted/20 p-3 text-sm transition-colors hover:bg-muted/40">
              <Checkbox
                disabled={pending || conflict}
                checked={enabled}
                onCheckedChange={(checked) => setEnabled(checked === true)}
              />
              {uiText("启用此账号")}
            </label>
          </div>
          <DialogFooter className="gap-2 [&>button]:w-full sm:[&>button]:w-auto">
            <Button
              type="button"
              variant="outline"
              disabled={pending}
              onClick={() => setInitialConfig(null)}
            >
              {uiText("取消")}
            </Button>
            <Button disabled={conflict || pending || !mailboxId}>
              <ActionLabel icon={Save} pendingText={pending ? uiText("保存中...") : undefined}>
                {uiText("保存")}
              </ActionLabel>
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function defaultExternalPort(tlsMode: ExternalImapTlsMode): number {
  return tlsMode === "tls" ? 993 : 143
}

function externalStatusLabel(status: string) {
  return (
    (
      {
        idle: "未同步",
        ok: "正常",
        partial: "部分成功",
        failed: "同步失败",
        error: "错误",
        reauth: "需要重新授权",
        running: "同步中",
      } as Record<string, string>
    )[status] ||
    status ||
    "未知"
  )
}

function externalOAuthProviderLabel(provider?: ExternalImapOAuthProvider) {
  return provider === "gmail"
    ? "Gmail OAuth"
    : provider === "outlook"
      ? "Microsoft 365 / Outlook OAuth"
      : "OAuth"
}

// 让用户挑哪些远端文件夹要显示：隐藏后侧栏不再出现，本地存储模式也不再同步它
//（Gmail 的 Notes 是苹果备忘录同步进来的，多数人不需要在邮箱里看到）。
function ExternalFolderVisibilityDialog({
  account,
  onClose,
}: {
  account: ExternalImapAccount
  onClose: () => void
}) {
  const qc = useQueryClient()
  useUiLanguage()
  const [draft, setDraft] = React.useState<ExternalImapFolder[] | null>(null)
  const [search, setSearch] = React.useState("")
  const [dragging, setDragging] = React.useState("")
  const [dropTarget, setDropTarget] = React.useState("")
  const queryKey = [...externalFolderWriteKey, account.id]
  // 离开个人中心再回来时，旧实例的两步保存仍可能在执行。
  const saving = useIsMutating({ mutationKey: queryKey }) > 0
  const folders = useQuery({
    queryKey,
    queryFn: () => api.externalFolders(account.id, true),
    staleTime: 0,
    refetchOnReconnect: false,
  })
  const save = useMutation({
    mutationKey: queryKey,
    networkMode: "always",
    retry: false,
    mutationFn: async ({
      order,
      hidden,
      generation,
      baseline,
    }: ReturnType<typeof externalFolderChanges> & {
      generation: number
      baseline: ExternalImapFolder[]
    }) => {
      async function checkTarget() {
        // 正常目录轮询不代表配置变化。等当前读取完成后，再核对同一份配置与基线。
        await Promise.all(
          [["external-imap-accounts"], queryKey].map((key) => {
            const query = qc.getQueryCache().find({ queryKey: key, exact: true })
            return query?.state.fetchStatus === "fetching" ? query.promise : undefined
          })
        )
        const state = qc.getQueryState<{ items: ExternalImapFolder[] }>(queryKey)
        if (
          generation !== authSessionGeneration() ||
          !externalTargetReady(qc, account) ||
          state?.status !== "success" ||
          state.isInvalidated ||
          state.fetchStatus !== "idle" ||
          state.data?.items !== baseline
        )
          throw new ApiError(409, "邮箱配置已变化，请关闭窗口重新打开后重试")
      }
      await checkTarget()
      if (order) {
        const result = await api.setExternalFolderOrder(account.id, order)
        if (result?.ok !== true || !sameFolderNames(result.folders, order))
          throw new ApiError(0, "无法确认文件夹顺序是否已保存")
      }
      if (hidden) {
        if (order) await checkTarget()
        const result = await api.setExternalHiddenFolders(account.id, hidden)
        if (result?.ok !== true || !sameFolderNames(result.hiddenFolders, hidden))
          throw new ApiError(0, "无法确认文件夹显示设置是否已保存")
      }
    },
    onSuccess: (_, { generation }) => {
      if (generation !== authSessionGeneration()) return
      toast({ title: uiText("文件夹显示设置已保存") })
      onClose()
    },
    onError: (err: Error, { generation }) => {
      if (generation !== authSessionGeneration()) return
      toast({
        title: uiText("保存失败"),
        description: errorMessage(err, err instanceof ApiError ? err.status : undefined),
        variant: "destructive",
      })
    },
    onSettled: async (_, _error, { generation }) => {
      if (generation !== authSessionGeneration()) return
      // 即使隐藏设置写入失败，顺序也可能已生效。同步远端列表和本地镜像文件夹。
      refreshExternalImap(qc, account.id, "visibility", account.mailboxId)
      // 丢弃旧缓存和写入中途发出的读取。仅在弹窗仍打开（失败或重新挂载）时等待补读。
      await qc.resetQueries({ queryKey })
    },
  })
  // 重新打开时等待本次读取成功，不能用上次缓存初始化草稿。
  const loading = folders.fetchStatus !== "idle" || folders.isPending
  const original = folders.data?.items
  const draftBaseline = React.useRef<ExternalImapFolder[] | undefined>(undefined)
  React.useEffect(() => {
    if (!original) return
    const previous = draftBaseline.current
    draftBaseline.current = original
    setDraft((current) =>
      current && previous ? rebaseExternalFolderDraft(previous, current, original) : null
    )
    setDragging("")
    setDropTarget("")
  }, [original])
  const items = loading || folders.isError ? [] : (draft ?? original ?? [])
  const changes = externalFolderChanges(original ?? [], items)
  const changed = !!(changes.order || changes.hidden)
  const filtering = !!search.trim()
  const match = createTextMatcher(search)
  const rows = filtering ? items.filter((item) => match(item.name, item.displayName || "")) : items
  const canSort = !saving && !filtering && items.length <= externalFolderLimit
  const hiddenLimit = changes.hiddenCount >= externalFolderLimit
  function clearFolderDrag() {
    setDragging("")
    setDropTarget("")
  }
  function moveFolder(from: string, to: string) {
    if (!canSort || !from || from === to) return
    setDraft((prev) => {
      const current = [...(prev ?? items)]
      const fromIndex = current.findIndex((item) => item.name === from)
      const toIndex = current.findIndex((item) => item.name === to)
      if (fromIndex < 0 || toIndex < 0) return prev
      const [moved] = current.splice(fromIndex, 1)
      current.splice(toIndex, 0, moved)
      return current
    })
  }
  // 键盘/触屏可达的排序：与拖拽共用 moveFolder，按当前显示顺序移动一位。
  function moveFolderBy(name: string, delta: number) {
    const target = items[items.findIndex((item) => item.name === name) + delta]
    if (target) moveFolder(name, target.name)
  }
  return (
    <Dialog open onOpenChange={(next) => !next && !saving && onClose()}>
      <DialogContent
        className="max-w-lg"
        closeDisabled={saving}
        onEscapeKeyDown={(event) => {
          if (dragging) {
            event.preventDefault()
            clearFolderDrag()
          } else if (search) {
            event.preventDefault()
            if (!event.isComposing) setSearch("")
          }
        }}
      >
        <DialogHeader>
          <DialogTitle>{uiText("文件夹显示")}</DialogTitle>
        </DialogHeader>
        <div className="text-xs text-muted-foreground">
          {uiText(
            "拖动左侧手柄调整顺序，顺序会同步到侧栏；关掉的开关只是隐藏，不会删邮件，但这些文件夹也不再同步。收件箱不能隐藏。"
          )}
        </div>
        {items.length > 0 && (
          <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span role="status" className="text-xs tabular-nums text-muted-foreground">
                {uiText("显示 {0} · 隐藏 {1}", [
                  items.length - changes.hiddenCount,
                  changes.hiddenCount,
                ])}
              </span>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className={cn("min-w-0 max-w-full", profileActionIconClassName)}
                disabled={saving || !changed}
                onClick={() => setDraft(null)}
              >
                <ActionLabel icon={Undo2}>{uiText("撤销全部更改")}</ActionLabel>
              </Button>
            </div>
            {(items.length > 8 || search) && (
              <Input
                type="search"
                aria-label={uiText("搜索文件夹")}
                placeholder={uiText("搜索文件夹名称或远端路径")}
                value={search}
                onChange={(event) => setSearch(event.target.value)}
              />
            )}
            {items.length > externalFolderLimit ? (
              <p className="text-xs text-muted-foreground">
                {uiText("超过 {0} 个文件夹，仅支持调整显示状态", [externalFolderLimit])}
              </p>
            ) : (
              filtering && (
                <p className="text-xs text-muted-foreground">{uiText("清空搜索后可调整顺序")}</p>
              )
            )}
            {hiddenLimit && (
              <p role="status" className="text-xs text-muted-foreground">
                {uiText("最多隐藏 {0} 个文件夹", [externalFolderLimit])}
              </p>
            )}
          </div>
        )}
        <div className="max-h-[50vh] space-y-2 overflow-y-auto py-1">
          {loading && (
            <div className="py-4 text-sm text-muted-foreground">{uiText("加载中...")}</div>
          )}
          {!loading && folders.isError && (
            <ProfileRetryAlert disabled={saving} onRetry={() => void folders.refetch()}>
              {uiText("文件夹加载失败")}
            </ProfileRetryAlert>
          )}
          {!loading && folders.isSuccess && items.length === 0 && (
            <div className="py-4 text-sm text-muted-foreground">{uiText("没有可显示的文件夹")}</div>
          )}
          {items.length > 0 && !rows.length && <EmptyState text="没有匹配的文件夹" />}
          {rows.map((item, index) => {
            const isInbox = isExternalInbox(item)
            return (
              <div
                key={item.name}
                draggable={canSort}
                onDragStart={(event) => {
                  if (!canSort) {
                    event.preventDefault()
                    return
                  }
                  setDragging(item.name)
                  event.dataTransfer.effectAllowed = "move"
                  event.dataTransfer.setData("application/x-lapismail-folder-reorder", "1")
                }}
                onDragOver={(event) => {
                  if (!canSort || !dragging || dragging === item.name) return
                  event.preventDefault()
                  event.dataTransfer.dropEffect = "move"
                  setDropTarget(item.name)
                }}
                onDragLeave={(event) => {
                  if (
                    event.relatedTarget instanceof Node &&
                    event.currentTarget.contains(event.relatedTarget)
                  )
                    return
                  setDropTarget((target) => (target === item.name ? "" : target))
                }}
                onDrop={(event) => {
                  if (!canSort || !dragging || dragging === item.name) return
                  event.preventDefault()
                  moveFolder(dragging, item.name)
                  clearFolderDrag()
                }}
                onDragEnd={clearFolderDrag}
                className={cn(
                  "flex items-center justify-between gap-3 rounded-md border border-border/70 bg-muted/20 px-3 py-2",
                  dragging === item.name && "opacity-50",
                  canSort &&
                    dropTarget === item.name &&
                    "outline outline-2 -outline-offset-2 outline-brand"
                )}
              >
                <GripVertical
                  aria-hidden="true"
                  className={cn("size-4 shrink-0 text-icon-muted", canSort && "cursor-grab")}
                />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-sm">{item.displayName || item.name}</span>
                  {item.displayName && item.displayName !== item.name && (
                    <span className="block truncate text-xs text-muted-foreground">
                      {item.name}
                    </span>
                  )}
                </span>
                <div className="flex shrink-0 items-center">
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="size-8"
                    disabled={!canSort || index === 0}
                    aria-label={uiText("上移")}
                    title={uiText("上移")}
                    onClick={() => moveFolderBy(item.name, -1)}
                  >
                    <ArrowUp aria-hidden="true" />
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="size-8"
                    disabled={!canSort || index === items.length - 1}
                    aria-label={uiText("下移")}
                    title={uiText("下移")}
                    onClick={() => moveFolderBy(item.name, 1)}
                  >
                    <ArrowDown aria-hidden="true" />
                  </Button>
                </div>
                <Switch
                  checked={!item.hidden}
                  aria-label={uiText("显示文件夹 {0}", [item.name])}
                  disabled={saving || (!item.hidden && (isInbox || hiddenLimit))}
                  title={isInbox ? uiText("收件箱不能隐藏：隐藏后不再同步新邮件") : undefined}
                  onCheckedChange={(next) =>
                    setDraft((prev) =>
                      (prev ?? items).map((folder) =>
                        folder.name === item.name ? { ...folder, hidden: !next } : folder
                      )
                    )
                  }
                />
              </div>
            )
          })}
        </div>
        <DialogFooter className="[&>button]:min-w-0">
          <Button
            type="button"
            variant="outline"
            className={profileActionIconClassName}
            disabled={saving}
            onClick={onClose}
          >
            <ActionLabel icon={X}>{uiText("取消")}</ActionLabel>
          </Button>
          <Button
            type="button"
            disabled={saving || !items.length || !changed}
            onClick={() => {
              if (
                !original ||
                qc.isMutating({ mutationKey: externalFolderWriteKey }) ||
                qc.isMutating({ mutationKey: externalAccountWriteKey })
              )
                return
              save.mutate({ ...changes, generation: authSessionGeneration(), baseline: original })
            }}
          >
            <ActionLabel icon={Save} pendingText={saving ? uiText("保存中...") : undefined}>
              {uiText("保存")}
            </ActionLabel>
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
