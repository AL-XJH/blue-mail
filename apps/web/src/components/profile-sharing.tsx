import { clearLeftMailbox } from "@/lib/profile-cache"
import { authSessionGeneration, credentialMutationOptions, useAuthSession } from "@/lib/auth-session"
import { refreshAfterWrite } from "@/lib/query-cache"
import { getInitialLanguage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { formatDateTimeFull } from "@/lib/utils"
import * as React from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  CalendarClock,
  Clock3,
  History,
  LogOut,
  PencilLine,
  Search,
  Share2,
  Trash2,
  UserPlus,
  Users,
} from "lucide-react"
import {
  api,
  type ListResponse,
  MailboxShare,
  MailboxShareAuditEvent,
  MailboxSharePayload,
  MailboxShareUpdatePayload,
  Mailbox,
  ShareUser,
} from "@/lib/api"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import { NativeSelect } from "@/components/ui/native-select"
import { PaginationBar } from "@/components/ui/pagination-bar"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Badge } from "@/components/ui/badge"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { StatusBadge } from "@/components/status-badge"
import { Card, CardHeader, CardTitle } from "@/components/ui/card"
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
import { Separator } from "@/components/ui/separator"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { toast } from "@/hooks/use-toast"
import { DirectorySelect } from "@/components/ui/directory-select"
import { ShareNotifications } from "@/components/profile-share-notifications"
import { Field } from "@/components/profile-fields"
import { folderLabel } from "@/lib/profile-helpers"

type ShareView = "sent" | "received"
type ShareRemoval = { view: ShareView; share: MailboxShare }

type ShareScope = "all" | "custom"

type ShareScopeSelection = {
  scope: ShareScope
  folderIds: string[]
  labelIds: string[]
  includeStarred: boolean
}

function toggleShareScopeId(current: string[], id: string, selected: boolean) {
  return selected ? Array.from(new Set([...current, id])) : current.filter((item) => item !== id)
}

function shareScopeSelectedCount(folderIds: string[], labelIds: string[], includeStarred: boolean) {
  return folderIds.length + labelIds.length + (includeStarred ? 1 : 0)
}

function shareScopeValid(scope: ShareScope, selectedCount: number) {
  return scope === "all" || selectedCount > 0
}

function shareExpirationValid(expiration: string, customExpiresAt: string) {
  return (
    expiration !== "custom" ||
    (!!customExpiresAt && new Date(customExpiresAt).getTime() > Date.now())
  )
}

// 恢复共享会复用 ID，撤销和退出接口只接收 ID。版本、双方身份或展示地址
// 已变化时必须重新确认。最后访问时间等不影响授权的刷新可以继续。
function hasReviewedShare(share: MailboxShare, items: MailboxShare[] | undefined) {
  const current = items?.find((item) => item.id === share.id)
  return (
    current &&
    current.version === share.version &&
    current.status === share.status &&
    current.mailboxId === share.mailboxId &&
    current.mailboxAddress === share.mailboxAddress &&
    current.ownerUserId === share.ownerUserId &&
    current.ownerEmail === share.ownerEmail &&
    current.sharedWithUserId === share.sharedWithUserId &&
    current.sharedWithEmail === share.sharedWithEmail
  )
}

function needsRenewal(share: MailboxShare) {
  return (
    (share.status !== "active" && share.status !== "expiring") ||
    (share.expiresAt !== undefined && !(Date.parse(share.expiresAt) > Date.now()))
  )
}

function useShareScopeSelection() {
  const [scope, setScope] = React.useState<ShareScope>("all")
  const [folderIds, setFolderIds] = React.useState<string[]>([])
  const [labelIds, setLabelIds] = React.useState<string[]>([])
  const [includeStarred, setIncludeStarred] = React.useState(false)
  const selectedCount = shareScopeSelectedCount(folderIds, labelIds, includeStarred)
  const resetSelection = React.useCallback((nextScope: ShareScope = "all") => {
    setScope(nextScope)
    setFolderIds([])
    setLabelIds([])
    setIncludeStarred(false)
  }, [])
  const setSelection = React.useCallback((selection: ShareScopeSelection) => {
    setScope(selection.scope)
    setFolderIds(selection.folderIds)
    setLabelIds(selection.labelIds)
    setIncludeStarred(selection.includeStarred)
  }, [])
  const toggleFolder = React.useCallback((id: string, selected: boolean) => {
    setFolderIds((current) => toggleShareScopeId(current, id, selected))
  }, [])
  const toggleLabel = React.useCallback((id: string, selected: boolean) => {
    setLabelIds((current) => toggleShareScopeId(current, id, selected))
  }, [])
  return {
    scope,
    setScope,
    folderIds,
    labelIds,
    includeStarred,
    setIncludeStarred,
    selectedCount,
    resetSelection,
    setSelection,
    toggleFolder,
    toggleLabel,
  }
}

function ShareScopePicker({
  scope,
  onScopeChange,
  mailboxId,
  folderIds,
  labelIds,
  includeStarred,
  onFolderToggle,
  onLabelToggle,
  onIncludeStarredChange,
}: {
  scope: ShareScope
  onScopeChange: (scope: ShareScope) => void
  mailboxId: string
  folderIds: string[]
  labelIds: string[]
  includeStarred: boolean
  onFolderToggle: (id: string, selected: boolean) => void
  onLabelToggle: (id: string, selected: boolean) => void
  onIncludeStarredChange: (selected: boolean) => void
}) {
  useUiLanguage()

  // 与邮箱页共用缓存和失效通知。整箱共享不需要下载文件夹与标签。
  const enabled = scope === "custom" && !!mailboxId
  const folders = useQuery({
    queryKey: ["folders", mailboxId],
    queryFn: () => api.folders(mailboxId),
    enabled,
  })
  const labels = useQuery({
    queryKey: ["labels", mailboxId],
    queryFn: () => api.labels(mailboxId),
    enabled,
  })
  const selectedCount = shareScopeSelectedCount(folderIds, labelIds, includeStarred)
  return (
    <div className="space-y-4">
      <div className="flex flex-col items-stretch gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div className="text-sm font-medium">{uiText("共享范围")}</div>
        <div className="grid w-full grid-cols-2 rounded-xl border bg-muted/40 p-1 sm:w-auto">
          <Button
            type="button"
            size="sm"
            variant={scope === "all" ? "default" : "ghost"}
            className="h-8"
            onClick={() => onScopeChange("all")}
          >
            {uiText("全部内容")}
          </Button>
          <Button
            type="button"
            size="sm"
            variant={scope === "custom" ? "default" : "ghost"}
            className="h-8"
            onClick={() => onScopeChange("custom")}
          >
            {uiText("自定义范围")}
          </Button>
        </div>
      </div>
      {enabled && (folders.isError || labels.isError) && (
        <div role="alert" className="flex items-center gap-2 text-sm text-destructive">
          {uiText("共享范围加载失败")}
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => {
              if (folders.isError) void folders.refetch()
              if (labels.isError) void labels.refetch()
            }}
          >
            {uiText("重试")}
          </Button>
        </div>
      )}
      {scope === "custom" && (
        <div className="grid gap-5 border-l-2 border-brand/25 pl-4 lg:grid-cols-2">
          <div className="space-y-2">
            <div className="text-xs font-medium text-muted-foreground">{uiText("文件夹")}</div>
            <div className="grid gap-2 sm:grid-cols-2">
              {folders.isLoading && (
                <span role="status" className="text-sm">
                  {uiText("加载中...")}
                </span>
              )}
              {folders.data?.items?.map((folder) => (
                <ScopeCheckbox
                  key={folder.id}
                  label={folderLabel(folder.name)}
                  checked={folderIds.includes(folder.id)}
                  onCheckedChange={(checked) => onFolderToggle(folder.id, checked)}
                />
              ))}
              <ScopeCheckbox
                label={uiText("星标邮件")}
                checked={includeStarred}
                onCheckedChange={onIncludeStarredChange}
              />
            </div>
          </div>
          <div className="space-y-2">
            <div className="text-xs font-medium text-muted-foreground">{uiText("标签")}</div>
            {labels.isLoading ? (
              <span role="status" className="text-sm">
                {uiText("加载中...")}
              </span>
            ) : labels.isSuccess && !labels.data.items?.length ? (
              <div className="text-sm text-muted-foreground">{uiText("暂无自定义标签")}</div>
            ) : (
              <div className="grid gap-2 sm:grid-cols-2">
                {labels.data?.items?.map((label) => (
                  <ScopeCheckbox
                    key={label.id}
                    label={label.name}
                    checked={labelIds.includes(label.id)}
                    onCheckedChange={(checked) => onLabelToggle(label.id, checked)}
                  />
                ))}
              </div>
            )}
          </div>
        </div>
      )}
      {scope === "custom" && selectedCount === 0 && (
        <div className="text-sm text-destructive">
          {uiText("请至少选择一个文件夹、标签或星标邮件")}
        </div>
      )}
    </div>
  )
}

// 输入和防抖请求只更新搜索框。父级只接收已确认的用户，创建成功或原邮箱消失时重置搜索。
function ShareUserSearch({
  selectedUser,
  onSelect,
}: {
  selectedUser: ShareUser | null
  onSelect: (user: ShareUser | null) => void
}) {
  const [userQuery, setUserQuery] = React.useState("")
  const debouncedQuery = useDebouncedValue(userQuery.trim(), 300)
  // 输入变化后立即撤下旧候选并取消旧请求，避免防抖期间把邮箱共享给上一次搜索的人。
  const search =
    !selectedUser && userQuery.trim() === debouncedQuery && debouncedQuery.length >= 2
      ? debouncedQuery
      : ""
  const users = useQuery({
    queryKey: ["share-users", search],
    queryFn: ({ signal }) => api.shareUsers(search, signal),
    enabled: !!search,
  })
  return (
    <Field label={uiText("站内用户")}>
      <div className="relative">
        <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
        <Input
          value={userQuery}
          onChange={(event) => {
            setUserQuery(event.target.value)
            if (selectedUser) onSelect(null)
          }}
          placeholder={uiText("搜索用户名或邮箱")}
          className="pl-9"
        />
        {!!search && (
          <div className="ui-popover-enter absolute z-20 mt-1 max-h-56 w-full overflow-auto rounded-xl border border-border/70 bg-popover p-1 shadow-[var(--overlay-shadow)]">
            {users.isFetching && (
              <div className="px-3 py-2 text-sm text-muted-foreground">{uiText("搜索中...")}</div>
            )}
            {users.isError && !users.isFetching && (
              <div
                role="alert"
                className="flex items-center justify-between gap-2 px-3 py-2 text-sm"
              >
                {uiText("搜索用户失败")}
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => void users.refetch()}
                >
                  {uiText("重试")}
                </Button>
              </div>
            )}
            {users.isSuccess && !users.isFetching && !users.data.items?.length && (
              <div className="px-3 py-2 text-sm text-muted-foreground">
                {uiText("未找到可共享用户")}
              </div>
            )}
            {users.isSuccess &&
              !users.isFetching &&
              users.data.items?.map((item) => (
                <Button
                  key={item.id}
                  type="button"
                  variant="ghost"
                  className="h-auto w-full justify-start gap-3 rounded-lg px-3 py-2 text-left"
                  onClick={() => {
                    onSelect(item)
                    setUserQuery(item.email)
                  }}
                >
                  <Avatar className="h-8 w-8">
                    <AvatarFallback>
                      {Array.from(item.displayName || item.email)[0]?.toUpperCase()}
                    </AvatarFallback>
                  </Avatar>
                  <span className="min-w-0">
                    <span className="block truncate text-sm font-medium">
                      {item.displayName || item.email}
                    </span>
                    <span className="block truncate text-xs text-muted-foreground">
                      {item.email}
                    </span>
                  </span>
                </Button>
              ))}
          </div>
        )}
      </div>
    </Field>
  )
}

export function MailboxSharingSection({ mailboxes }: { mailboxes: Mailbox[] }) {
  const { generation, expired } = useAuthSession()
  return expired ? null : (
    <SharingForm key={generation} generation={generation} mailboxes={mailboxes} />
  )
}

function SharingForm({ generation, mailboxes }: { generation: number; mailboxes: Mailbox[] }) {
  useUiLanguage()

  const qc = useQueryClient()
  const [mailboxId, setMailboxId] = React.useState("")
  const [searchVersion, resetSearch] = React.useReducer((version: number) => version + 1, 0)
  const [selectedUser, setSelectedUser] = React.useState<ShareUser | null>(null)
  const {
    scope,
    setScope,
    folderIds,
    labelIds,
    includeStarred,
    setIncludeStarred,
    selectedCount,
    resetSelection,
    toggleFolder,
    toggleLabel,
  } = useShareScopeSelection()
  const [allowAttachments, setAllowAttachments] = React.useState(true)
  const [expiration, setExpiration] = React.useState<"0" | "7" | "30" | "90" | "custom">("0")
  const [customExpiresAt, setCustomExpiresAt] = React.useState("")
  const [view, setView] = React.useState<ShareView>("sent")
  const [editing, setEditing] = React.useState<MailboxShare | null>(null)
  const [removal, setRemoval] = React.useState<ShareRemoval | null>(null)
  const removing = React.useRef(false)
  const [auditShare, setAuditShare] = React.useState<MailboxShare | null>(null)

  const creating = React.useRef<"pending" | "switched" | null>(null)
  // 手动切换和列表刷新走同一条路径。旧文件夹不适用于新邮箱，也不能把自定义改为整箱共享。
  const changeMailbox = React.useCallback(
    (next: string) => {
      if (next === mailboxId) return
      if (creating.current) creating.current = "switched"
      setSelectedUser(null)
      resetSearch()
      resetSelection(scope)
      setMailboxId(next)
    },
    [mailboxId, resetSelection, scope]
  )
  React.useEffect(() => {
    if (!mailboxes.some((mailbox) => mailbox.id === mailboxId))
      changeMailbox(mailboxes[0]?.id || "")
  }, [changeMailbox, mailboxId, mailboxes])

  const sharesKey = view === "sent" ? ["mailbox-shares"] : ["mailbox-shares", "received"]
  const shares = useQuery({
    queryKey: sharesKey,
    queryFn: ({ signal }) =>
      view === "sent" ? api.mailboxShares(undefined, signal) : api.receivedMailboxShares(signal),
  })
  const customExpirationValid = shareExpirationValid(expiration, customExpiresAt)
  const canSubmit =
    mailboxes.some((mailbox) => mailbox.id === mailboxId) &&
    !!selectedUser &&
    shareScopeValid(scope, selectedCount) &&
    customExpirationValid
  const savingEdit = React.useRef(false)
  // 共享创建也可能恢复旧记录。冲突或回执丢失后重新读取授权及审计，不能重放旧操作。
  function reconcileShare(id?: string) {
    if (id) void refreshAfterWrite(qc, ["mailbox-share-audit", id])
    void refreshAfterWrite(qc, ["mailbox-shares"])
  }
  const create = useMutation({
    ...credentialMutationOptions,
    onSettled: (item, error) => {
      const switched = creating.current === "switched"
      creating.current = null
      if (generation !== authSessionGeneration()) return
      reconcileShare(item?.id)
      if (error) {
        toast({
          title: uiText("共享失败"),
          description: errorMessage(error),
          variant: "destructive",
        })
        return
      }
      toast({ title: uiText("邮箱已共享") })
      // 写入期间列表刷新可能已切换邮箱，旧回执不能放宽新邮箱的范围、附件权限和有效期。
      if (switched) return
      setSelectedUser(null)
      resetSearch()
      resetSelection()
      setAllowAttachments(true)
      setExpiration("0")
      setCustomExpiresAt("")
    },
    mutationFn: (payload: MailboxSharePayload) => {
      if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      return api.createMailboxShare(payload)
    },
  })
  const update = useMutation({
    ...credentialMutationOptions,
    mutationFn: ({ share, payload }: { share: MailboxShare; payload: MailboxShareUpdatePayload }) => {
      if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      return api.updateMailboxShare(share, payload)
    },
    onSettled: (_, error, { share }) => {
      savingEdit.current = false
      if (generation !== authSessionGeneration()) return
      reconcileShare(share.id)
      void refreshAfterWrite(qc, ["mailboxes"])
      if (error) {
        // 版本冲突时原弹窗无法再次保存，重新打开必须从刷新后的记录取版本。
        if (error instanceof ApiError && (error.status === 409 || error.status === 404))
          setEditing(null)
        toast({
          title: uiText("更新失败"),
          description: errorMessage(error),
          variant: "destructive",
        })
        return
      }
      setEditing(null)
      toast({ title: uiText("共享设置已更新") })
    },
  })
  function removalCurrent(target: ShareRemoval) {
    const state = qc.getQueryState<ListResponse<MailboxShare>>(sharesKey)
    return (
      generation === authSessionGeneration() &&
      target.view === view &&
      state?.status === "success" &&
      state.fetchStatus === "idle" &&
      !state.isInvalidated &&
      hasReviewedShare(target.share, state.data?.items)
    )
  }
  const remove = useMutation({
    ...credentialMutationOptions,
    mutationFn: async (target: ShareRemoval) => {
      // 确认与派发之间仍可能收到刷新结果。两个 DELETE 都只接受 ID，需在此再次核对。
      if (!removalCurrent(target)) return null
      return target.view === "sent"
        ? api.deleteMailboxShare(target.share.id)
        : api.leaveMailboxShare(target.share.id)
    },
    onSettled: (result, error, { share, view }) => {
      removing.current = false
      if (generation !== authSessionGeneration()) return
      setRemoval(null)
      if (result === null) {
        // 未发出请求，不应清理仍然有效的邮箱缓存。
        toast({ title: uiText("共享记录已变化或无法核实，请取消后重新核对。"), variant: "destructive" })
        return
      }
      if (view === "sent") {
        reconcileShare(share.id)
        void refreshAfterWrite(qc, ["mailboxes"])
      } else {
        // 即使响应丢失，服务端也可能已完成退出。由新列表恢复仍有权查看的邮箱。
        clearLeftMailbox(qc, share.mailboxId, generation)
        void refreshAfterWrite(qc, ["mailbox-shares", "received"])
        void refreshAfterWrite(qc, ["notifications"])
      }
      if (error) {
        const conflict = error instanceof ApiError && error.status === 409
        toast({
          title: uiText(view === "sent" ? "撤销失败" : conflict ? "未能确认退出共享" : "退出失败"),
          description: errorMessage(error),
          variant: "destructive",
        })
        return
      }
      toast({ title: uiText(view === "sent" ? "共享已撤销" : "已退出邮箱共享") })
    },
  })
  const removalStale =
    removal &&
    (view !== removal.view ||
      !shares.isSuccess ||
      !hasReviewedShare(removal.share, shares.data.items))
  const removalDisabled = shares.fetchStatus !== "idle" || !!removalStale
  function confirmRemoval() {
    if (!removal || removalDisabled || removing.current || !removalCurrent(removal)) return
    removing.current = true
    remove.mutate(removal)
  }
  function submit() {
    if (!canSubmit || !selectedUser || creating.current) return
    if (!shareExpirationValid(expiration, customExpiresAt)) {
      toast({ title: uiText("到期时间必须晚于当前时间"), variant: "destructive" })
      return
    }
    const expiry =
      expiration === "custom"
        ? { expiresAt: new Date(customExpiresAt).toISOString() }
        : { expiresInDays: Number(expiration) as 0 | 7 | 30 | 90 }
    creating.current = "pending"
    create.mutate({
      mailboxId,
      sharedWithUserId: selectedUser.id,
      scope,
      folderIds,
      labelIds,
      includeStarred,
      allowAttachments,
      ...expiry,
    })
  }
  const displayedShares = shares.data?.items || []

  return (
    <div className="space-y-6">
      <Card className="overflow-hidden">
        <CardHeader>
          <div className="flex items-center gap-3">
            <div className="grid h-9 w-9 shrink-0 place-items-center rounded-lg bg-brand-soft text-brand-strong">
              <UserPlus className="h-4 w-4" />
            </div>
            <div className="min-w-0">
              <CardTitle>{uiText("创建只读共享")}</CardTitle>
              <p className="text-sm text-muted-foreground">{uiText("只读访问")}</p>
            </div>
          </div>
        </CardHeader>
        <fieldset disabled={create.isPending} className="min-w-0 space-y-5 p-6 pt-0">
          <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_minmax(0,1.2fr)_12rem]">
            <Field label={uiText("共享邮箱")}>
              <DirectorySelect
                value={mailboxId}
                onValueChange={changeMailbox}
                items={mailboxes}
                itemLabel={(item) => item.address}
                placeholder={uiText("选择邮箱")}
                disabled={create.isPending}
              />
            </Field>
            <ShareUserSearch
              key={searchVersion}
              selectedUser={selectedUser}
              onSelect={setSelectedUser}
            />
            <Field label={uiText("有效期")}>
              <Select
                value={expiration}
                onValueChange={(value) =>
                  setExpiration(value as "0" | "7" | "30" | "90" | "custom")
                }
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="0">{uiText("永不过期")}</SelectItem>
                  <SelectItem value="7">{uiText("7 天")}</SelectItem>
                  <SelectItem value="30">{uiText("30 天")}</SelectItem>
                  <SelectItem value="90">{uiText("90 天")}</SelectItem>
                  <SelectItem value="custom">{uiText("自定义时间")}</SelectItem>
                </SelectContent>
              </Select>
            </Field>
          </div>

          {expiration === "custom" && (
            <Field label={uiText("自定义到期时间")}>
              <Input
                type="datetime-local"
                value={customExpiresAt}
                min={dateTimeLocalValue(new Date(Date.now() + 60_000))}
                onChange={(event) => setCustomExpiresAt(event.target.value)}
              />
              {!customExpirationValid && (
                <div className="text-xs text-destructive">{uiText("到期时间必须晚于当前时间")}</div>
              )}
            </Field>
          )}

          <Separator />
          <ShareScopePicker
            scope={scope}
            onScopeChange={setScope}
            mailboxId={mailboxId}
            folderIds={folderIds}
            labelIds={labelIds}
            includeStarred={includeStarred}
            onFolderToggle={toggleFolder}
            onLabelToggle={toggleLabel}
            onIncludeStarredChange={setIncludeStarred}
          />
          <div className="flex items-center justify-between gap-4 border-t pt-4">
            <div>
              <div className="text-sm font-medium">{uiText("允许下载附件")}</div>
              <div className="text-xs text-muted-foreground">
                {uiText("关闭后仍可阅读邮件正文，但附件下载入口不可用")}
              </div>
            </div>
            <Switch checked={allowAttachments} onCheckedChange={setAllowAttachments} />
          </div>
          <div className="flex justify-end">
            <Button type="button" onClick={submit} disabled={!canSubmit || create.isPending}>
              <Share2 className="h-4 w-4" />
              {create.isPending ? uiText("共享中...") : uiText("创建共享")}
            </Button>
          </div>
        </fieldset>
      </Card>

      <ShareNotifications />

      <section className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2 font-semibold">
            <Users className="h-4 w-4" />
            {uiText("共享记录")}
          </div>
          <div className="grid grid-cols-2 rounded-xl border bg-muted/40 p-1">
            <Button
              type="button"
              size="sm"
              variant={view === "sent" ? "default" : "ghost"}
              className="h-8"
              onClick={() => setView("sent")}
            >
              {uiText("我发起的")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant={view === "received" ? "default" : "ghost"}
              className="h-8"
              onClick={() => setView("received")}
            >
              {uiText("共享给我")}
            </Button>
          </div>
        </div>
        {shares.isLoading ? (
          <div className="py-12 text-center text-sm text-muted-foreground">
            {uiText("加载中...")}
          </div>
        ) : shares.isError ? (
          <div role="alert" className="flex items-center justify-center gap-2 py-12 text-sm">
            {uiText("共享记录加载失败")}
            <Button variant="outline" size="sm" onClick={() => void shares.refetch()}>
              {uiText("重试")}
            </Button>
          </div>
        ) : displayedShares.length === 0 ? (
          <div className="grid min-h-56 place-items-center border-y py-10 text-center">
            <div>
              <Share2 className="mx-auto h-9 w-9 text-muted-foreground" />
              <div className="mt-3 text-sm font-medium">{uiText("暂无共享记录")}</div>
            </div>
          </div>
        ) : (
          <ShareHistory
            key={view}
            view={view}
            items={displayedShares}
            fetching={shares.isFetching}
            busy={shares.fetchStatus !== "idle"}
            setAuditShare={setAuditShare}
            setEditing={setEditing}
            setRemoval={setRemoval}
          />
        )}
      </section>
      <MailboxShareEditDialog
        share={editing}
        open={!!editing}
        pending={update.isPending}
        onOpenChange={(open) => {
          if (!open && !savingEdit.current && !update.isPending) setEditing(null)
        }}
        onSave={(payload) => {
          if (!editing || savingEdit.current || update.isPending) return
          savingEdit.current = true
          update.mutate({ share: editing, payload })
        }}
      />
      <MailboxShareAuditDialog
        share={auditShare}
        open={!!auditShare}
        onOpenChange={(open) => {
          if (!open) setAuditShare(null)
        }}
      />
      <ConfirmDialog
        open={!!removal}
        title={uiText(view === "sent" ? "撤销邮箱共享？" : "退出邮箱共享？")}
        description={
          !removal
            ? undefined
            : removalStale
              ? uiText("共享记录已变化或无法核实，请取消后重新核对。")
              : removal.view === "sent"
                ? uiText("{0} 将立即失去 {1} 的只读访问权限。", [
                    removal.share.sharedWithEmail,
                    removal.share.mailboxAddress,
                  ])
                : uiText("退出后，你将无法继续读取 {0}。", [removal.share.mailboxAddress])
        }
        confirmText={uiText(view === "sent" ? "撤销共享" : "退出共享")}
        destructive
        pending={remove.isPending}
        confirmDisabled={removalDisabled}
        onOpenChange={(open) => {
          if (!open && !removing.current) setRemoval(null)
        }}
        onConfirm={confirmRemoval}
      />
    </div>
  )
}

const sharesPerPage = 24
const shareStatusLabels: Record<MailboxShare["status"], string> = {
  active: "生效中",
  expiring: "即将到期",
  expired: "已过期",
  revoked: "已撤销",
  left: "对方已退出",
}

// 只对展示分页。确认撤销/退出时，父组件仍按最新的完整授权列表核对版本和双方身份。
const ShareHistory = React.memo(function ShareHistory({
  view,
  items,
  fetching,
  busy,
  setAuditShare,
  setEditing,
  setRemoval,
}: {
  view: ShareView
  items: MailboxShare[]
  fetching: boolean
  busy: boolean
  setAuditShare: (share: MailboxShare) => void
  setEditing: (share: MailboxShare) => void
  setRemoval: (target: ShareRemoval) => void
}) {
  useUiLanguage()
  const [page, setPage] = React.useState(1)
  const [query, setQuery] = React.useState("")
  const [status, setStatus] = React.useState("all")
  const [attachments, setAttachments] = React.useState("all")
  const search = React.useRef<HTMLInputElement>(null)
  const keyword = query.trim().toLowerCase()
  const searching = !!keyword
  const filtering = searching || status !== "all" || attachments !== "all"
  const index = React.useMemo(
    () =>
      searching
        ? items.map((share) =>
            [
              share.mailboxAddress,
              ...(view === "sent"
                ? [share.sharedWithName, share.sharedWithEmail]
                : [share.ownerName, share.ownerEmail]),
              share.scope === "custom" ? shareScopeNames(share) : uiText("全部内容"),
            ]
              .join(" ")
              .toLowerCase()
          )
        : null,
    [items, view, searching]
  )
  const matches = React.useMemo(() => {
    if (!filtering) return items
    const terms = keyword.split(/\s+/)
    return items.filter((share, i) => {
      if (status !== "all" && share.status !== status) return false
      if (attachments !== "all" && (attachments === "allowed") !== !!share.allowAttachments)
        return false
      return !index || terms.every((term) => index[i].includes(term))
    })
  }, [items, index, keyword, status, attachments, filtering])
  const pages = Math.max(1, Math.ceil(matches.length / sharesPerPage))
  const currentPage = Math.min(page, pages)
  const start = (currentPage - 1) * sharesPerPage
  const displayedShares = matches.slice(start, start + sharesPerPage)
  React.useEffect(() => setPage((previous) => Math.min(previous, pages)), [pages])
  return (
    <>
      <div className="grid grid-cols-2 items-center gap-2 md:grid-cols-[minmax(0,1fr)_9rem_9rem]">
        <div className="relative col-span-2 md:col-span-1">
          <Search
            aria-hidden="true"
            className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
          />
          <Input
            ref={search}
            type="search"
            className="pl-9"
            aria-label={uiText("搜索共享记录")}
            placeholder={uiText("搜索邮箱、姓名、文件夹或标签")}
            value={query}
            onChange={(event) => {
              setQuery(event.currentTarget.value)
              setPage(1)
            }}
          />
        </div>
        <NativeSelect
          aria-label={uiText("共享状态")}
          value={status}
          onChange={(event) => {
            setStatus(event.currentTarget.value)
            setPage(1)
          }}
        >
          <option value="all">{uiText("全部状态")}</option>
          {Object.entries(shareStatusLabels).map(([value, label]) => (
            <option key={value} value={value}>
              {uiText(label)}
            </option>
          ))}
        </NativeSelect>
        <NativeSelect
          aria-label={uiText("附件权限")}
          value={attachments}
          onChange={(event) => {
            setAttachments(event.currentTarget.value)
            setPage(1)
          }}
        >
          <option value="all">{uiText("全部附件权限")}</option>
          <option value="allowed">{uiText("可下载附件")}</option>
          <option value="body">{uiText("仅正文")}</option>
        </NativeSelect>
      </div>
      {filtering && (
        <div className="flex items-center justify-between gap-2">
          <span role="status" className="text-sm tabular-nums text-muted-foreground">
            {matches.length
              ? uiText("显示 {0} / {1} 条共享记录", [matches.length, items.length])
              : uiText("没有匹配的共享记录")}
          </span>
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => {
              setQuery("")
              setStatus("all")
              setAttachments("all")
              setPage(1)
              search.current?.focus()
            }}
          >
            {uiText("清除筛选")}
          </Button>
        </div>
      )}
      <div className="grid gap-3 lg:grid-cols-2">
        {displayedShares.map((share) => (
          <div key={share.id} className="flex min-w-0 items-start gap-3 rounded-lg bg-muted/40 p-4">
            <Avatar className="h-10 w-10 shrink-0">
              <AvatarFallback>
                {Array.from(
                  view === "sent"
                    ? share.sharedWithName || share.sharedWithEmail
                    : share.ownerName || share.ownerEmail
                )[0]?.toUpperCase()}
              </AvatarFallback>
            </Avatar>
            <div className="min-w-0 flex-1 space-y-2">
              <div>
                <div className="truncate text-sm font-medium">
                  {view === "sent"
                    ? share.sharedWithName || share.sharedWithEmail
                    : share.ownerName || share.ownerEmail}
                </div>
                <div className="truncate text-xs text-muted-foreground">
                  {view === "sent" ? share.sharedWithEmail : share.ownerEmail}
                </div>
              </div>
              <div className="flex flex-wrap gap-1.5">
                <Badge variant="outline" className="max-w-full" title={share.mailboxAddress}>
                  <span className="truncate">{share.mailboxAddress}</span>
                </Badge>
                <span className="shrink-0">
                  <ShareStatusBadge status={share.status} />
                </span>
                <Badge variant="secondary" className="max-w-full break-all">
                  {share.scope === "all" ? uiText("全部内容") : shareScopeText(share)}
                </Badge>
                <Badge variant="outline" className="shrink-0">
                  {share.allowAttachments ? uiText("可下载附件") : uiText("仅正文")}
                </Badge>
              </div>
              {share.scope === "custom" && (
                <div className="min-w-0 break-words text-xs text-muted-foreground">
                  {shareScopeNames(share)}
                </div>
              )}
              <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
                <span className="flex items-center gap-1.5">
                  <Clock3 className="h-3.5 w-3.5" />
                  {share.expiresAt
                    ? uiText("{0} 到期", [
                        formatDateTimeFull(share.expiresAt, getInitialLanguage()),
                      ])
                    : uiText("永不过期")}
                </span>
                {share.lastAccessedAt && (
                  <span>
                    {uiText("最后访问 {0}", [
                      formatDateTimeFull(share.lastAccessedAt, getInitialLanguage()),
                    ])}
                  </span>
                )}
              </div>
            </div>
            <div className="flex shrink-0 items-center gap-1">
              {view === "sent" ? (
                <>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="h-8 w-8 text-muted-foreground"
                    title={uiText("查看审计")}
                    onClick={() => setAuditShare(share)}
                  >
                    <History className="h-4 w-4" />
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="h-8 w-8 text-muted-foreground"
                    title={
                      share.status === "active" || share.status === "expiring"
                        ? uiText("编辑共享")
                        : uiText("续期或恢复")
                    }
                    disabled={fetching}
                    onClick={() => setEditing(share)}
                  >
                    {share.status === "active" || share.status === "expiring" ? (
                      <PencilLine className="h-4 w-4" />
                    ) : (
                      <CalendarClock className="h-4 w-4" />
                    )}
                  </Button>
                  {share.status !== "revoked" && share.status !== "left" && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="h-8 w-8 text-muted-foreground hover:text-destructive"
                      title={uiText("撤销共享")}
                      disabled={busy}
                      onClick={() => setRemoval({ view, share })}
                    >
                      <Trash2 className="h-4 w-4" />
                    </Button>
                  )}
                </>
              ) : (
                (share.status === "active" || share.status === "expiring") && (
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="h-8 w-8 text-muted-foreground hover:text-destructive"
                    title={uiText("退出共享")}
                    disabled={busy}
                    onClick={() => setRemoval({ view, share })}
                  >
                    <LogOut className="h-4 w-4" />
                  </Button>
                )
              )}
            </div>
          </div>
        ))}
      </div>
      <PaginationBar
        page={currentPage}
        totalPages={pages}
        totalItems={matches.length}
        onPageChange={setPage}
      />
    </>
  )
})

function MailboxShareEditDialog({
  share,
  open,
  pending,
  onOpenChange,
  onSave,
}: {
  share: MailboxShare | null
  open: boolean
  pending: boolean
  onOpenChange: (open: boolean) => void
  onSave: (payload: MailboxShareUpdatePayload) => void
}) {
  useUiLanguage()

  const {
    scope,
    setScope,
    folderIds,
    labelIds,
    includeStarred,
    setIncludeStarred,
    selectedCount,
    setSelection,
    toggleFolder,
    toggleLabel,
  } = useShareScopeSelection()
  const [allowAttachments, setAllowAttachments] = React.useState(true)
  type Expiration = "" | "keep" | "0" | "7" | "30" | "90" | "custom"
  const [expiration, setExpiration] = React.useState<Expiration>("")
  const [customExpiresAt, setCustomExpiresAt] = React.useState("")
  React.useEffect(() => {
    if (!share) return
    setSelection(share)
    setAllowAttachments(share.allowAttachments)
    // 恢复会重新授予访问权，必须由用户明确选择期限，包括永久授权。
    setExpiration(needsRenewal(share) ? "" : share.expiresAt ? "keep" : "0")
    setCustomExpiresAt(
      share.expiresAt && Number.isFinite(Date.parse(share.expiresAt))
        ? dateTimeLocalValue(new Date(share.expiresAt))
        : ""
    )
  }, [share, setSelection])

  const shareNeedsRenewal = !!share && needsRenewal(share)
  const customExpirationValid = shareExpirationValid(expiration, customExpiresAt)
  const canSave =
    !!share &&
    !!expiration &&
    !(expiration === "keep" && shareNeedsRenewal) &&
    shareScopeValid(scope, selectedCount) &&
    customExpirationValid
  function save() {
    if (!canSave) return
    // 页面可能一直停在弹窗，提交时再次核对时间。
    if (expiration === "keep" && needsRenewal(share)) {
      setExpiration("")
      return
    }
    if (!shareExpirationValid(expiration, customExpiresAt)) {
      toast({ title: uiText("到期时间必须晚于当前时间"), variant: "destructive" })
      return
    }
    const payload: MailboxShareUpdatePayload = {
      scope,
      folderIds,
      labelIds,
      includeStarred,
      allowAttachments,
      version: share.version,
    }
    if (expiration === "custom") payload.expiresAt = new Date(customExpiresAt).toISOString()
    else if (expiration !== "keep") payload.expiresInDays = Number(expiration) as 0 | 7 | 30 | 90
    onSave(payload)
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{uiText("编辑邮箱共享")}</DialogTitle>
        </DialogHeader>
        {share && (
          <fieldset disabled={pending} className="grid min-w-0 gap-4">
            <div className="grid gap-3 border-y py-4 sm:grid-cols-2">
              <div className="min-w-0">
                <div className="text-xs text-muted-foreground">{uiText("共享邮箱")}</div>
                <div className="truncate text-sm font-medium">{share.mailboxAddress}</div>
              </div>
              <div className="min-w-0">
                <div className="text-xs text-muted-foreground">{uiText("共享给")}</div>
                <div className="truncate text-sm font-medium">
                  {share.sharedWithName || share.sharedWithEmail}
                </div>
                <div className="truncate text-xs text-muted-foreground">
                  {share.sharedWithEmail}
                </div>
              </div>
            </div>
            <Field label={uiText("有效期")}>
              <Select
                value={expiration}
                onValueChange={(value) => setExpiration(value as Expiration)}
              >
                <SelectTrigger>
                  <SelectValue placeholder={uiText("请选择新的有效期")} />
                </SelectTrigger>
                <SelectContent>
                  {share.expiresAt && !shareNeedsRenewal && (
                    <SelectItem value="keep">
                      {uiText("保持当前（{0} 到期）", [
                        new Date(share.expiresAt).toLocaleDateString(getInitialLanguage()),
                      ])}
                    </SelectItem>
                  )}
                  <SelectItem value="0">{uiText("永不过期")}</SelectItem>
                  <SelectItem value="7">{uiText("重新设置为 7 天")}</SelectItem>
                  <SelectItem value="30">{uiText("重新设置为 30 天")}</SelectItem>
                  <SelectItem value="90">{uiText("重新设置为 90 天")}</SelectItem>
                  <SelectItem value="custom">{uiText("自定义时间")}</SelectItem>
                </SelectContent>
              </Select>
              {shareNeedsRenewal && (
                <div className="text-xs text-muted-foreground">
                  {uiText("该共享已失效。请选择新的有效期，保存后对方将重新获得访问权限。")}
                </div>
              )}
            </Field>
            {expiration === "custom" && (
              <Field label={uiText("自定义到期时间")}>
                <Input
                  type="datetime-local"
                  value={customExpiresAt}
                  min={dateTimeLocalValue(new Date(Date.now() + 60_000))}
                  onChange={(event) => setCustomExpiresAt(event.target.value)}
                />
                {!customExpirationValid && (
                  <div className="text-xs text-destructive">
                    {uiText("到期时间必须晚于当前时间")}
                  </div>
                )}
              </Field>
            )}
            <ShareScopePicker
              scope={scope}
              onScopeChange={setScope}
              mailboxId={share.mailboxId}
              folderIds={folderIds}
              labelIds={labelIds}
              includeStarred={includeStarred}
              onFolderToggle={toggleFolder}
              onLabelToggle={toggleLabel}
              onIncludeStarredChange={setIncludeStarred}
            />
            <div className="flex items-center justify-between gap-4 border-t pt-4">
              <div>
                <div className="text-sm font-medium">{uiText("允许下载附件")}</div>
                <div className="text-xs text-muted-foreground">
                  {uiText("关闭后接收人只能阅读正文")}
                </div>
              </div>
              <Switch checked={allowAttachments} onCheckedChange={setAllowAttachments} />
            </div>
          </fieldset>
        )}
        <DialogFooter>
          <Button
            type="button"
            variant="outline"
            onClick={() => onOpenChange(false)}
            disabled={pending}
          >
            {uiText("取消")}
          </Button>
          <Button type="button" onClick={save} disabled={!canSave || pending}>
            {pending ? uiText("保存中...") : uiText(shareNeedsRenewal ? "恢复共享" : "保存更改")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const auditLabels: Record<MailboxShareAuditEvent["event"], string> = {
  created: "创建共享",
  updated: "更新权限",
  renewed: "续期或恢复",
  revoked: "撤销共享",
  left: "接收人退出",
  accessed: "访问邮箱",
}

const auditPageSize = 20

function ShareAuditHistory({ items }: { items: MailboxShareAuditEvent[] }) {
  useUiLanguage()
  const [actor, setActor] = React.useState("")
  const [eventType, setEventType] = React.useState("all")
  const [page, setPage] = React.useState(1)
  const search = React.useRef<HTMLInputElement>(null)
  const keyword = actor.trim().toLowerCase()
  const filtered = React.useMemo(() => {
    if (!keyword && eventType === "all") return items
    return items.filter(
      (item) =>
        (eventType === "all" || item.event === eventType) &&
        (!keyword || item.actorEmail?.toLowerCase().includes(keyword))
    )
  }, [items, keyword, eventType])
  const pages = Math.max(1, Math.ceil(filtered.length / auditPageSize))
  const current = Math.min(page, pages)
  React.useEffect(() => setPage((previous) => Math.min(previous, pages)), [pages])
  return (
    <>
      <div className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_9rem]">
        <Input
          ref={search}
          type="search"
          aria-label={uiText("搜索操作人邮箱")}
          placeholder={uiText("搜索操作人邮箱")}
          value={actor}
          onChange={(event) => {
            setActor(event.currentTarget.value)
            setPage(1)
          }}
        />
        <NativeSelect
          aria-label={uiText("审计事件类型")}
          value={eventType}
          onChange={(event) => {
            setEventType(event.currentTarget.value)
            setPage(1)
          }}
        >
          <option value="all">{uiText("全部事件")}</option>
          {Object.entries(auditLabels).map(([value, label]) => (
            <option key={value} value={value}>
              {uiText(label)}
            </option>
          ))}
        </NativeSelect>
      </div>
      {(actor || eventType !== "all") && (
        <div className="flex items-center justify-between gap-2">
          <span role="status" className="text-sm tabular-nums text-muted-foreground">
            {filtered.length
              ? uiText("显示 {0} / {1} 条审计记录", [filtered.length, items.length])
              : uiText("没有匹配的审计记录")}
          </span>
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={() => {
              setActor("")
              setEventType("all")
              setPage(1)
              search.current?.focus()
            }}
          >
            {uiText("清除筛选")}
          </Button>
        </div>
      )}
      {filtered.length > 0 && (
        <div
          key={[eventType, current, keyword].join(":")}
          className="max-h-[42svh] space-y-1 overflow-y-auto border-y py-2"
        >
          {filtered.slice((current - 1) * auditPageSize, current * auditPageSize).map((item) => (
            <div
              key={item.id}
              className="grid grid-cols-[0.5rem_minmax(0,1fr)] items-start gap-x-3 gap-y-1 px-2 py-2 sm:grid-cols-[0.5rem_minmax(0,1fr)_auto]"
            >
              <span className="mt-1.5 size-2 rounded-full bg-brand" />
              <span className="min-w-0">
                <span className="block wrap-anywhere text-sm font-medium">
                  {uiText(auditLabels[item.event] ?? item.event)}
                </span>
                <span
                  className="block wrap-anywhere text-xs text-muted-foreground"
                  title={item.actorEmail}
                >
                  {item.actorEmail}
                </span>
              </span>
              <span className="col-start-2 text-xs tabular-nums text-muted-foreground sm:col-start-3">
                {formatDateTimeFull(item.createdAt, getInitialLanguage())}
              </span>
            </div>
          ))}
        </div>
      )}
      <PaginationBar
        page={current}
        totalPages={pages}
        totalItems={filtered.length}
        onPageChange={setPage}
      />
    </>
  )
}

function MailboxShareAuditDialog({
  share,
  open,
  onOpenChange,
}: {
  share: MailboxShare | null
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  const audit = useQuery({
    queryKey: ["mailbox-share-audit", share?.id],
    queryFn: ({ signal }) => api.mailboxShareAudit(share?.id || "", signal),
    enabled: open && !!share,
  })
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="w-[calc(100%-2rem)] grid-cols-[minmax(0,1fr)] bg-card p-4 sm:max-w-lg sm:p-6">
        <DialogHeader>
          <DialogTitle>{uiText("共享审计")}</DialogTitle>
        </DialogHeader>
        {share && (
          <div className="min-w-0 break-all text-sm text-muted-foreground">
            {share.mailboxAddress} · {share.sharedWithEmail}
          </div>
        )}
        {audit.isLoading ? (
          <div className="py-8 text-center text-sm text-muted-foreground">
            {uiText("加载中...")}
          </div>
        ) : audit.isError ? (
          <div role="alert" className="flex items-center justify-center gap-2 py-8 text-sm">
            {uiText("共享审计加载失败")}
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={audit.isFetching}
              onClick={() => void audit.refetch()}
            >
              {uiText("重试")}
            </Button>
          </div>
        ) : !audit.data?.items?.length ? (
          <div className="py-8 text-center text-sm text-muted-foreground">
            {uiText("暂无审计记录")}
          </div>
        ) : (
          <ShareAuditHistory key={share?.id} items={audit.data.items} />
        )}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {uiText("关闭")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function ShareStatusBadge({ status }: { status: MailboxShare["status"] }) {
  useUiLanguage()

  return (
    <StatusBadge
      tone={
        status === "expired" || status === "revoked"
          ? "danger"
          : status === "active"
            ? "success"
            : status === "expiring"
              ? "warning"
              : "muted"
      }
    >
      {uiText(shareStatusLabels[status])}
    </StatusBadge>
  )
}

function shareScopeText(share: MailboxShare) {
  return uiText("{0} 项", [
    share.folderIds.length + share.labelIds.length + (share.includeStarred ? 1 : 0),
  ])
}

function shareScopeNames(share: MailboxShare) {
  const names = [
    ...share.folderNames.map(folderLabel),
    ...share.labelNames,
    ...(share.includeStarred ? [uiText("星标邮件")] : []),
  ]
  return names.length > 0 ? names.join(uiText("、")) : uiText("未选择范围")
}

function dateTimeLocalValue(date: Date) {
  const offset = date.getTimezoneOffset() * 60_000
  return new Date(date.getTime() - offset).toISOString().slice(0, 16)
}

function ScopeCheckbox({
  label,
  checked,
  onCheckedChange,
}: {
  label: string
  checked: boolean
  onCheckedChange: (checked: boolean) => void
}) {
  useUiLanguage()

  return (
    <label className="flex min-w-0 cursor-pointer items-center gap-2 rounded-lg border border-border/70 px-3 py-2 text-sm hover:bg-accent">
      <Checkbox checked={checked} onCheckedChange={(value) => onCheckedChange(value === true)} />
      <span className="truncate">{label}</span>
    </label>
  )
}
