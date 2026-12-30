import { adminApi } from "@/lib/admin-api"
import {
  mailboxUnchanged,
  mailboxWriteKey,
  useAdminMailboxWrite,
  type MailboxEdit,
  type MailboxOwner,
} from "@/hooks/use-admin-mailbox-write"
import { parsePermissionQuota } from "@/lib/validation"
import { DirectorySelect } from "@/components/ui/directory-select"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { useIsMutating, useMutation, useQuery } from "@tanstack/react-query"
import { MoreHorizontal, Plus } from "lucide-react"
import type { Mailbox as MailboxType } from "@/lib/api-types"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { StatusBadge } from "@/components/status-badge"
import { useIsMobile } from "@/hooks/use-mobile"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import { Empty, ListSkeleton } from "@/components/admin-fields"
import { PaginationBar } from "@/components/ui/pagination-bar"
import { Field, SelectField } from "@/components/admin-form-fields"
import { useAddressList, type AddressListRequest } from "@/hooks/use-admin-address-list"
import { AddressListFilters, DomainSelect } from "@/components/admin-addresses"

export function MailboxesSection({
  mailboxes,
  request,
}: {
  mailboxes: MailboxType[]
  request: AddressListRequest
}) {
  useUiLanguage()

  const isMobile = useIsMobile()
  const [editing, setEditing] = React.useState<MailboxType | null>(null)
  const [removing, setRemoving] = React.useState<MailboxType | null>(null)
  const user = useMe().data?.user
  const busy = useIsMutating({ mutationKey: mailboxWriteKey }) > 0
  const disabled = busy || request.isPending || request.isError || request.isFetching
  const canCreate = hasPermission(user, "admin.mailboxes.create")
  const canUpdate = hasPermission(user, "admin.mailboxes.update")
  const canDelete = hasPermission(user, "admin.mailboxes.delete")
  const loading = request.isPending
  const { slice, filters, setPage } = useAddressList(mailboxes)
  const remove = useAdminMailboxWrite(() => setRemoving(null))
  const removalChanged =
    removing && (!mailboxUnchanged(mailboxes, removing) || !canDelete || request.isError)
  const renderActions = (mailbox: MailboxType) => (
    <MailboxActions
      mailbox={mailbox}
      disabled={disabled}
      onEdit={canUpdate ? () => setEditing(mailbox) : undefined}
      onDelete={canDelete ? () => setRemoving(mailbox) : undefined}
    />
  )
  return (
    <Card className="@container min-w-0">
      <CardHeader className="p-4 @lg:p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <CardTitle>{uiText("邮箱列表")}</CardTitle>
          {canCreate && <CreateMailboxDialog disabled={busy} />}
        </div>
      </CardHeader>
      <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5 space-y-4">
        <AddressListFilters
          {...filters}
          request={request}
          placeholder={uiText("搜索邮箱地址、名称或归属用户")}
        />
        {loading && <ListSkeleton />}
        {isMobile ? (
          <div className="space-y-3">
            {slice.rows.map((mailbox) => (
              <div
                key={mailbox.id}
                className="min-w-0 rounded-lg border border-border/80 bg-muted/20 p-3 transition-colors focus-within:border-brand/40"
              >
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="wrap-anywhere text-sm font-semibold leading-5">
                      {mailbox.address}
                    </div>
                    <div className="mt-1 wrap-anywhere text-xs leading-5 text-muted-foreground">
                      {uiText("归属")} · {mailbox.userEmail || mailbox.userId}
                    </div>
                  </div>
                  {renderActions(mailbox)}
                </div>
                <div className="mt-3 flex flex-wrap items-center gap-x-2 gap-y-1.5 border-t border-border/60 pt-2.5">
                  <StatusBadge tone={mailbox.status === "active" ? "success" : "muted"}>
                    {mailbox.status === "active" ? uiText("启用") : uiText("停用")}
                  </StatusBadge>
                  <span className="min-w-0 wrap-anywhere text-xs leading-5 tabular-nums text-muted-foreground">
                    {mailbox.displayName || uiText("未命名")}
                    {" · "}
                    {mailbox.quotaMb > 0
                      ? uiText("{0} MB 配额", [mailbox.quotaMb])
                      : uiText("不限配额")}
                  </span>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <Table className="table-fixed wrap-anywhere @max-[40rem]:text-[13px] @max-[40rem]:[&_td]:px-1 @max-[40rem]:[&_th]:px-1">
            <TableHeader>
              <TableRow>
                <TableHead className="w-[31%]">{uiText("地址")}</TableHead>
                <TableHead className="w-[20%]">{uiText("归属用户")}</TableHead>
                <TableHead className="w-[15%]">{uiText("名称")}</TableHead>
                <TableHead className="w-[13%] whitespace-nowrap">{uiText("配额")}</TableHead>
                <TableHead className="w-[12%] whitespace-nowrap">{uiText("状态")}</TableHead>
                <TableHead className="w-[9%] text-right">
                  <span className="sr-only">{uiText("操作")}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {slice.rows.map((mailbox) => (
                <TableRow key={mailbox.id}>
                  <TableCell className="min-w-0 font-medium">
                    <span className="block truncate" title={mailbox.address}>
                      {mailbox.address}
                    </span>
                  </TableCell>
                  <TableCell className="min-w-0 text-muted-foreground">
                    <span className="block truncate" title={mailbox.userEmail || mailbox.userId}>
                      {mailbox.userEmail || mailbox.userId}
                    </span>
                  </TableCell>
                  <TableCell className="min-w-0">
                    <span className="block truncate" title={mailbox.displayName || undefined}>
                      {mailbox.displayName || ""}
                    </span>
                  </TableCell>
                  <TableCell className="whitespace-nowrap text-xs">
                    {mailbox.quotaMb > 0
                      ? `${uiText("{0}", [mailbox.quotaMb])} MB`
                      : uiText("不限")}
                  </TableCell>
                  <TableCell className="whitespace-nowrap">
                    <StatusBadge tone={mailbox.status === "active" ? "success" : "muted"}>
                      {mailbox.status === "active" ? uiText("启用") : uiText("停用")}
                    </StatusBadge>
                  </TableCell>
                  <TableCell className="text-right">{renderActions(mailbox)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {!loading && !request.isError && !filters.count && (
          <Empty text={uiText(filters.total ? "没有匹配的邮箱账号" : "暂无邮箱账号")} />
        )}
        <PaginationBar
          page={slice.page}
          totalPages={slice.totalPages}
          totalItems={filters.count}
          onPageChange={setPage}
        />
      </CardContent>
      {canUpdate && editing && (
        <EditMailboxDialog
          key={editing.id}
          mailbox={editing}
          canTransfer={user?.role === "admin"}
          changed={request.isError || !mailboxUnchanged(mailboxes, editing)}
          disabled={disabled}
          open
          onOpenChange={(open) => {
            if (!open) setEditing(null)
          }}
        />
      )}
      <ConfirmDialog
        open={!!removing}
        title="删除邮箱？"
        description={
          removalChanged
            ? "邮箱已变化，请关闭后重新核对"
            : uiMessage("将删除 {0} 和其中邮件。", [removing?.address || ""])
        }
        confirmText="删除邮箱"
        destructive
        pending={remove.isPending}
        confirmDisabled={disabled || !!removalChanged}
        onOpenChange={(open) => {
          if (!open) setRemoving(null)
        }}
        onConfirm={(password) =>
          removing && password && remove.submit({ kind: "delete", mailbox: removing, password })
        }
        requirePassword
      />
    </Card>
  )
}

function MailboxActions({
  mailbox,
  disabled,
  onEdit,
  onDelete,
}: {
  mailbox: MailboxType
  disabled: boolean
  onEdit?: () => void
  onDelete?: () => void
}) {
  useUiLanguage()

  if (!onEdit && !onDelete) return null
  return (
    <div className="flex justify-end" data-row-actions="mailbox">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className="size-9 shrink-0 border-border/70 bg-card text-muted-foreground hover:border-brand/30 hover:text-brand-strong data-[state=open]:bg-brand-soft data-[state=open]:text-brand-strong md:size-8"
            disabled={disabled}
            aria-label={uiText("邮箱操作：{0}", [mailbox.address])}
            title={uiText("邮箱操作")}
          >
            <MoreHorizontal className="h-4 w-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {onEdit && <DropdownMenuItem onSelect={onEdit}>{uiText("编辑邮箱")}</DropdownMenuItem>}
          {onEdit && onDelete && <DropdownMenuSeparator />}
          {onDelete && (
            <DropdownMenuItem className="text-destructive dark:text-rose-300" onSelect={onDelete}>
              {uiText("删除邮箱")}
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function EditMailboxDialog({
  mailbox,
  disabled,
  changed,
  canTransfer,
  open,
  onOpenChange,
}: {
  mailbox: MailboxType
  disabled: boolean
  changed: boolean
  canTransfer: boolean
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  const owners = useMailboxOwners(open && canTransfer)
  const ownerId = React.useId()
  // 已停用的当前主人仍可保留，不能把邮箱改归属给其他停用用户。
  const users = React.useMemo(
    () =>
      owners.data?.items.filter((u) => u.disabled === false || u.id === mailbox.userId) ?? [
        { id: mailbox.userId, email: mailbox.userEmail || mailbox.userId, disabled: false },
      ],
    [owners.data, mailbox.userId, mailbox.userEmail]
  )
  const [userId, setUserId] = React.useState(mailbox.userId)
  const [status, setStatus] = React.useState(mailbox.status)
  const ownerChanged = userId !== mailbox.userId
  const selected = users.find((item) => item.id === userId && item.disabled === false)
  const targetUnavailable =
    ownerChanged && (!canTransfer || !selected || owners.isError || owners.isFetching)
  // 把新主人与本次影响统计绑定，避免刷新后在确认框中悄悄替换收件人。
  const transferImpact = useMutation({
    networkMode: "always",
    retry: false,
    mutationFn: async ({ patch, owner }: { patch: MailboxEdit; owner: MailboxOwner }) => ({
      patch,
      owner,
      impact: await adminApi.mailboxTransferImpact(mailbox.id),
    }),
  })
  const preview = transferImpact.data
  const impact = preview?.impact
  const targetChanged =
    !ownerChanged ||
    targetUnavailable ||
    preview?.owner.id !== userId ||
    preview?.owner.email !== selected?.email
  const mut = useAdminMailboxWrite(() => onOpenChange(false), transferImpact.reset)
  const blocked = disabled || changed || mut.isPending || targetUnavailable
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent closeDisabled={mut.isPending} aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle>{uiText("编辑邮箱")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (blocked || !transferImpact.isIdle) return
            const form = new FormData(e.currentTarget)
            const quotaMb = parseQuotaMb(form)
            if (quotaMb === null) {
              toast({
                title: uiText("配额无效"),
                description: uiText("配额请填 0 或正整数（0 为不限）"),
              })
              return
            }
            // 旧列表中的 userId 可能已失效。普通保存带上原归属会意外触发反向转移。
            const displayName = String(form.get("displayName") || "").trim()
            const patch: MailboxEdit = {}
            if (displayName !== mailbox.displayName) patch.displayName = displayName
            if (quotaMb !== mailbox.quotaMb) patch.quotaMb = quotaMb
            if (status !== mailbox.status) patch.status = status
            if (ownerChanged) {
              if (selected)
                transferImpact.mutate({ patch, owner: { id: selected.id, email: selected.email } })
            } else mut.submit({ kind: "update", mailbox, patch })
          }}
        >
          <fieldset
            disabled={mut.isPending || !transferImpact.isIdle}
            className="min-w-0 space-y-4"
          >
            <Field name="address" label={uiText("邮箱地址")} value={mailbox.address} readOnly />
            <div className="space-y-2">
              <Label htmlFor={ownerId}>{uiText("归属用户")}</Label>
              <DirectorySelect
                id={ownerId}
                value={userId}
                onValueChange={setUserId}
                disabled={!canTransfer || !owners.data || owners.isError}
                items={users}
                itemLabel={(u) => (u.disabled ? u.email + uiText("（已停用）") : u.email)}
              />
            </div>
            {canTransfer && owners.isError && <OwnerLoadError retry={owners.refetch} />}
            <div className="grid grid-cols-2 gap-3">
              <Field
                name="displayName"
                label={uiText("显示名称")}
                defaultValue={mailbox.displayName}
                maxLength={80}
              />
              <Field
                name="quotaMb"
                label={uiText("配额 MB（0 为不限）")}
                type="number"
                defaultValue={String(mailbox.quotaMb)}
              />
            </div>
            <SelectField
              label={uiText("状态")}
              value={status}
              onValueChange={(value) => setStatus(value as MailboxType["status"])}
              items={[
                ["active", "启用"],
                ["disabled", "停用"],
              ]}
            />
          </fieldset>
          {ownerChanged && !selected && (
            <p role="alert" className="text-sm text-destructive">
              {uiText("所属用户已变化，请重新选择")}
            </p>
          )}
          {changed && (
            <p role="alert" className="text-sm text-destructive">
              {uiText("邮箱已变化，请关闭后重新编辑。")}
            </p>
          )}
          <DialogFooter>
            <Button disabled={blocked || !transferImpact.isIdle}>
              {mut.isPending ? uiText("保存中...") : uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog
        open={!transferImpact.isIdle}
        title={
          preview
            ? uiMessage("把 {0} 转移给 {1}？", [mailbox.address, preview.owner.email])
            : uiMessage("把 {0} 转移给另一个用户？", [mailbox.address])
        }
        description={
          changed || (preview && targetChanged)
            ? "邮箱或所属用户已变化，请取消后重新核对"
            : impact
              ? {
                  key: "",
                  lines: [
                    uiMessage("这次保存会立刻、不可逆地清掉旧主人这侧的数据：", []),
                    uiMessage("· 删除 {0} 封从外部账号导入的本地邮件（远端原信不受影响）", [
                      impact.importedMessages,
                    ]),
                    uiMessage("· 删除 {0} 个外部账号配置", [impact.externalAccounts]),
                    uiMessage("· 取消 {0} 封待发送邮件", [impact.scheduledSends]),
                    uiMessage("· 撤销 {0} 条共享", [impact.activeShares]),
                    uiMessage("取消后可以重新选择归属，不会改动任何数据。", []),
                  ],
                }
              : transferImpact.isError
                ? uiMessage("无法读取影响范围，请关闭后重试。", [])
                : uiMessage("正在统计这次转移会清掉的数据…", [])
        }
        confirmText="确认转移"
        confirmDisabled={!impact || blocked || targetChanged}
        destructive
        pending={mut.isPending}
        onOpenChange={(next) => {
          if (!next && !mut.isPending) transferImpact.reset()
        }}
        onConfirm={() => {
          // #23：看不到影响范围（加载中/失败）时不允许执行不可逆转移。
          if (!impact || blocked || targetChanged) return
          mut.submit({
            kind: "update",
            mailbox,
            patch: preview.patch,
            owner: preview.owner,
            impact,
          })
        }}
      />
    </Dialog>
  )
}

// 列表已有归属地址，只有添加和编辑弹窗需要全量用户。共用用户管理页的缓存。
function useMailboxOwners(open: boolean) {
  return useQuery({
    queryKey: ["admin", "users"],
    queryFn: ({ signal }) => adminApi.users(signal),
    enabled: open,
  })
}

function OwnerLoadError({ retry }: { retry: () => void }) {
  return (
    <div role="alert" className="flex items-center gap-2 text-sm text-destructive">
      {uiText("用户列表加载失败")}
      <Button type="button" variant="outline" size="sm" onClick={() => retry()}>
        {uiText("重试")}
      </Button>
    </div>
  )
}

function CreateMailboxDialog({ disabled }: { disabled: boolean }) {
  useUiLanguage()

  const [open, setOpen] = React.useState(false)
  const owners = useMailboxOwners(open)
  const ownerId = React.useId()
  const dialogDomains = useQuery({
    queryKey: ["admin", "domains"],
    queryFn: ({ signal }) => adminApi.domains(signal),
    enabled: open,
    staleTime: 60_000,
  })
  const resolvedDomains = dialogDomains.data?.items
  const [selectedDomain, setDomainId] = React.useState("")
  const [userId, setUserId] = React.useState("")
  const activeUsers = React.useMemo(
    () => (open ? (owners.data?.items ?? []).filter((user) => user.disabled === false) : []),
    [open, owners.data]
  )
  // 首次加载后固定默认选择。刷新改变排序时不能把正在填写的邮箱分给另一人。
  React.useEffect(() => {
    if (!open) return
    if (!selectedDomain && resolvedDomains?.[0]) setDomainId(resolvedDomains[0].id)
    if (!userId && activeUsers[0]) setUserId(activeUsers[0].id)
  }, [open, selectedDomain, resolvedDomains, userId, activeUsers])
  const domain = resolvedDomains?.find((item) => item.id === selectedDomain)
  const owner = activeUsers.find((user) => user.id === userId)
  const mut = useAdminMailboxWrite(() => setOpen(false))
  const blocked =
    disabled ||
    mut.isPending ||
    !domain ||
    !owner ||
    owners.isError ||
    owners.isFetching ||
    dialogDomains.isError ||
    dialogDomains.isFetching
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button disabled={disabled}>
          <Plus className="h-4 w-4" />
          {uiText("添加邮箱")}
        </Button>
      </DialogTrigger>
      <DialogContent aria-describedby={undefined} data-blue-mail-i18n-ignore>
        <DialogHeader>
          <DialogTitle>{uiText("添加邮箱")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (blocked || !domain || !owner) return
            const form = new FormData(e.currentTarget)
            const quotaMb = parseQuotaMb(form)
            if (quotaMb === null) {
              toast({
                title: uiText("配额无效"),
                description: uiText("配额请填 0 或正整数（0 为不限）"),
              })
              return
            }
            mut.submit({
              kind: "create",
              domain,
              owner: { id: owner.id, email: owner.email },
              localPart: String(form.get("localPart") || ""),
              displayName: String(form.get("displayName") || ""),
              quotaMb,
            })
          }}
        >
          <fieldset className="min-w-0 space-y-4" disabled={mut.isPending}>
            <DomainSelect
              domains={resolvedDomains ?? []}
              value={domain?.id ?? ""}
              onChange={setDomainId}
            />
            {dialogDomains.isError && (
              <div role="alert">
                {uiText("域名列表加载失败")}{" "}
                <Button
                  type="button"
                  variant="outline"
                  disabled={dialogDomains.isFetching}
                  onClick={() => void dialogDomains.refetch()}
                >
                  {uiText("重试")}
                </Button>
              </div>
            )}
            <div className="grid grid-cols-2 gap-3">
              <Field name="localPart" label={uiText("账号")} placeholder="alice" />
              <Field
                name="displayName"
                label={uiText("显示名")}
                placeholder="Alice"
                maxLength={80}
              />
            </div>
            <div className="space-y-2">
              <Label htmlFor={ownerId}>{uiText("所属用户")}</Label>
              <DirectorySelect
                id={ownerId}
                value={owner?.id ?? ""}
                onValueChange={setUserId}
                items={activeUsers}
                itemLabel={(user) => user.email}
                disabled={activeUsers.length === 0}
              />
            </div>
            {owners.isPending && <p role="status">{uiText("正在加载用户…")}</p>}
            {owners.isError && <OwnerLoadError retry={owners.refetch} />}
            {owners.isSuccess && activeUsers.length === 0 && (
              <Empty text={uiText("请先在用户管理中创建并启用用户")} />
            )}
            <Field
              name="quotaMb"
              label={uiText("配额 MB（0 为不限）")}
              type="number"
              defaultValue="1024"
            />
          </fieldset>
          <DialogFooter>
            <Button disabled={blocked}>
              {mut.isPending ? uiText("创建中...") : uiText("添加邮箱")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// 配额 0 表示不限，必须原样提交；空值/小数/负数不能被静默改成默认 1024，
// 否则用户清空输入框保存会得到「邮箱已更新」而配额其实变了。
function parseQuotaMb(form: FormData): number | null {
  return parsePermissionQuota(String(form.get("quotaMb") ?? "").trim())
}
