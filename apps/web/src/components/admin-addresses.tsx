import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { DirectorySelect } from "@/components/ui/directory-select"
import { DomainCollectionDialog } from "@/components/domain-collection-dialog"
import { dnsCheckMessage, dnsStatusLabel } from "@/lib/diagnostic-messages"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { copyToClipboard } from "@/lib/clipboard"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { CheckCircle2, Copy, MoreHorizontal, Plus, RefreshCcw, Search, Trash2 } from "lucide-react"
import { api, Alias, DNSRecord, Domain, Mailbox as MailboxType } from "@/lib/api"
import { cn } from "@/lib/utils"
import { useMinSpin } from "@/lib/use-min-spin"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Badge } from "@/components/ui/badge"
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
import { Separator } from "@/components/ui/separator"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ConfirmDialog } from "@/components/confirm-dialog"
import {
  dnsTone,
  destructiveOutlineClass,
  paginateSlice,
  type PendingConfirm,
} from "@/components/admin-config"
import { StatusBadge } from "@/components/status-badge"
import { useIsMobile } from "@/hooks/use-mobile"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import { aliasListState, invalidateAdmin, refreshAliases } from "@/lib/admin-cache"
import { authSessionGeneration } from "@/lib/auth-session"
import { domainWriteKey, domainWriteOptions } from "@/lib/admin-domain-write"
import { Empty, ListSkeleton, PaginationBar } from "@/components/admin-fields"
import { Field, SelectField } from "@/components/admin-form-fields"

export function DomainsSection({
  domains,
  request,
}: {
  domains: Domain[]
  request: AddressListRequest
}) {
  useUiLanguage()

  const loading = request.isPending
  const { slice: domainSlice, filters, setPage } = useAddressList(domains)
  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(user, "admin.domains.create")
  const canUpdate = hasPermission(user, "admin.domains.update")
  const canDelete = hasPermission(user, "admin.domains.delete")
  const canViewDNS = hasPermission(user, "admin.dns.view")
  const writing = useIsMutating({ mutationKey: domainWriteKey }) > 0
  const write = useMutation({
    ...domainWriteOptions(qc),
    onSuccess: (_, change, context) => {
      if (context.generation !== authSessionGeneration()) return
      setPendingConfirm(null)
      toast({ title: uiText(change.kind === "delete" ? "域名已删除" : "域名已更新") })
    },
    onError: (error, change, context) => {
      if (context?.generation !== authSessionGeneration()) return
      setPendingConfirm(null)
      toast({
        title: uiText(change.kind === "delete" ? "删除失败" : "更新失败"),
        description: errorMessage(error),
      })
    },
  })
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
          <CardTitle>{uiText("域名管理")}</CardTitle>
          {canCreate && <CreateDomainDialog />}
        </div>
      </CardHeader>
      <CardContent className="space-y-3">
        <AddressListFilters
          {...filters}
          request={request}
          placeholder={uiText("搜索域名、DKIM 选择器或 DNS 状态")}
        />
        {loading && <ListSkeleton />}
        {!loading &&
          domainSlice.rows.map((domain) => (
            <div
              key={domain.id}
              className="flex flex-col gap-3 rounded-lg bg-muted/40 p-4 md:flex-row md:items-center md:justify-between"
            >
              <div className="min-w-0 flex-1">
                <div className="break-all font-medium">{domain.name}</div>
                <div className="break-all text-xs text-muted-foreground">
                  {uiText("选择器：")}
                  {domain.dkimSelector}
                </div>
              </div>
              <div className="flex shrink-0 flex-wrap items-center gap-2">
                <StatusBadge tone={domain.status === "active" ? "success" : "muted"}>
                  {domain.status === "active" ? uiText("启用") : uiText("停用")}
                </StatusBadge>
                <StatusBadge tone={dnsTone(domain.dnsStatus)}>
                  {dnsStatusLabel(domain.dnsStatus)}
                </StatusBadge>
                {canViewDNS && <DomainDNSDialog domain={domain} />}
                {user?.role === "admin" && canUpdate && (
                  <DomainCollectionDialog domainId={domain.id} domainName={domain.name} />
                )}
                {canUpdate && (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={writing}
                    onClick={() => {
                      if (domain.status !== "active") {
                        write.mutate({ kind: "update", domain, status: "active" })
                        return
                      }
                      setPendingConfirm({
                        title: uiText("停用域名？"),
                        description: uiMessage(
                          "停用后 {0} 下的所有邮箱将立即停止收信，已存在的邮件仍保留。重新启用后恢复收信。",
                          [domain.name]
                        ),
                        confirmText: "停用域名",
                        action: "update",
                        onConfirm: () =>
                          write.mutate({ kind: "update", domain, status: "disabled" }),
                      })
                    }}
                  >
                    {domain.status === "active" ? uiText("停用") : uiText("启用")}
                  </Button>
                )}
                {canDelete && (
                  <Button
                    variant="outline"
                    size="sm"
                    className={destructiveOutlineClass}
                    disabled={writing}
                    onClick={() =>
                      setPendingConfirm({
                        title: uiText("删除域名？"),
                        description: uiMessage(
                          "将从服务器移除域名 {0}。域名下仍有邮箱时无法删除，请先删除或迁移这些邮箱。",
                          [domain.name]
                        ),
                        confirmText: "删除域名",
                        action: "remove",
                        onConfirm: () => write.mutate({ kind: "delete", domain }),
                      })
                    }
                  >
                    <Trash2 className="h-4 w-4" />
                    {uiText("删除")}
                  </Button>
                )}
              </div>
            </div>
          ))}
        {!loading && !request.isError && !filters.count && (
          <Empty text={uiText(filters.total ? "没有匹配的域名" : "暂无域名")} />
        )}
        <PaginationBar
          page={domainSlice.page}
          totalPages={domainSlice.totalPages}
          totalItems={filters.count}
          onPageChange={setPage}
        />
      </CardContent>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive={pendingConfirm?.action !== "update"}
        pending={write.isPending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={(password) => pendingConfirm?.onConfirm(password)}
        requirePassword={pendingConfirm?.requirePassword ?? false}
      />
    </Card>
  )
}

function DomainDNSDialog({ domain }: { domain: Domain }) {
  useUiLanguage()

  return (
    <Dialog>
      <DialogTrigger asChild>
        <Button variant="outline" size="sm">
          DNS
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[86vh] overflow-y-auto sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle className="pr-10 break-all">{domain.name} DNS</DialogTitle>
        </DialogHeader>
        <DNSPanel domain={domain} embedded />
      </DialogContent>
    </Dialog>
  )
}

type AddressListRequest = {
  isPending: boolean
  isError: boolean
  isFetching: boolean
  refetch: () => void
}

function useAddressList<T extends MailboxType | Alias | Domain>(
  items: T[],
  domainNames?: Map<string, string>
) {
  const [keyword, setKeyword] = React.useState("")
  const [status, setStatus] = React.useState("all")
  const [page, setPage] = React.useState(1)
  const filtered = React.useMemo(() => {
    if (!keyword && status === "all") return items
    return items.filter((item) => {
      const enabled = "enabled" in item ? item.enabled : item.status === "active"
      if (status !== "all" && enabled !== (status === "active")) return false
      if (!keyword) return true
      const fields =
        "address" in item
          ? [item.address, item.displayName, item.userEmail, item.userId]
          : "source" in item
            ? [item.source, item.destination, domainNames?.get(item.domainId) || item.domainId]
            : [item.name, item.dkimSelector, item.dnsStatus, dnsStatusLabel(item.dnsStatus)]
      return fields.some((field) => field?.toLowerCase().includes(keyword))
    })
  }, [items, keyword, status, domainNames])
  const onSearch = React.useCallback((next: string) => {
    setKeyword(next)
    setPage(1)
  }, [])
  return {
    slice: paginateSlice(filtered, page),
    setPage,
    filters: {
      onSearch,
      status,
      onStatusChange: (next: string) => {
        setStatus(next)
        setPage(1)
      },
      count: filtered.length,
      total: items.length,
    },
  }
}

function AddressListFilters({
  placeholder,
  request,
  onSearch,
  status,
  onStatusChange,
  count,
  total,
}: ReturnType<typeof useAddressList>["filters"] & {
  placeholder: string
  request: AddressListRequest
}) {
  // 输入过程留在工具栏内，避免每个按键都重绘整页行操作菜单。
  const [query, setQuery] = React.useState("")
  const keyword = useDebouncedValue(query.trim().toLowerCase(), 200)
  React.useEffect(() => onSearch(keyword), [keyword, onSearch])
  const spinning = useMinSpin(request.isFetching)
  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative w-full sm:w-auto sm:flex-1 sm:max-w-md">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
          <Input
            type="search"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={placeholder}
            aria-label={placeholder}
            className="pl-9"
          />
        </div>
        <Select value={status} onValueChange={onStatusChange}>
          <SelectTrigger className="w-28" aria-label={uiText("筛选状态")}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">{uiText("全部状态")}</SelectItem>
            <SelectItem value="active">{uiText("启用")}</SelectItem>
            <SelectItem value="disabled">{uiText("停用")}</SelectItem>
          </SelectContent>
        </Select>
        {!request.isPending && (!request.isError || total > 0) && (
          <span role="status" className="text-xs tabular-nums text-muted-foreground">
            {uiText("显示 {0} / {1} 条", [count, total])}
          </span>
        )}
        <Button
          type="button"
          className="ml-auto"
          variant="outline"
          size="sm"
          disabled={request.isFetching}
          onClick={() => request.refetch()}
        >
          <RefreshCcw className={cn("h-4 w-4", spinning && "animate-spin")} />
          {request.isError ? uiText("重试") : uiText("刷新")}
        </Button>
      </div>
      {request.isError && (
        <p role="alert" className="text-sm text-destructive">
          {uiText(total ? "刷新失败，当前显示上次加载的数据。" : "列表加载失败，请重试。")}
        </p>
      )}
    </div>
  )
}

export function MailboxesSection({
  mailboxes,
  request,
}: {
  mailboxes: MailboxType[]
  request: AddressListRequest
}) {
  useUiLanguage()

  const isMobile = useIsMobile()
  const [editingId, setEditingId] = React.useState<string | null>(null)
  const editingMailbox = editingId ? mailboxes.find((item) => item.id === editingId) : undefined
  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(user, "admin.mailboxes.create")
  const canUpdate = hasPermission(user, "admin.mailboxes.update")
  const canDelete = hasPermission(user, "admin.mailboxes.delete")
  const loading = request.isPending
  const { slice, filters, setPage } = useAddressList(mailboxes)
  const remove = useCredentialMutation({
    mutationFn: (input: { id: string; password?: string }) =>
      api.deleteMailbox(input.id, input.password),
    onSuccess: () => {
      setPendingConfirm(null)
      invalidateAdmin(qc)
      toast({ title: uiText("邮箱已删除") })
    },
    onError: (e) => toast({ title: uiText("删除失败"), description: errorMessage(e) }),
  })
  const renderActions = (mailbox: MailboxType) => (
    <MailboxActions
      mailbox={mailbox}
      onEdit={canUpdate ? () => setEditingId(mailbox.id) : undefined}
      onDelete={
        canDelete
          ? () =>
              setPendingConfirm({
                title: uiText("删除邮箱？"),
                description: uiMessage("将删除 {0} 和其中邮件。", [mailbox.address]),
                confirmText: "删除邮箱",
                requirePassword: true,
                onConfirm: (password) => remove.mutate({ id: mailbox.id, password }),
              })
          : undefined
      }
    />
  )
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
          <CardTitle>{uiText("邮箱列表")}</CardTitle>
          {canCreate && <CreateMailboxDialog />}
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        <AddressListFilters
          {...filters}
          request={request}
          placeholder={uiText("搜索邮箱地址、名称或归属用户")}
        />
        {loading && <ListSkeleton />}
        {isMobile ? (
          <div className="space-y-3">
            {slice.rows.map((mailbox) => (
              <div key={mailbox.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="truncate font-medium">{mailbox.address}</div>
                    <div className="truncate text-xs text-muted-foreground">
                      {uiText("归属")} · {mailbox.userEmail || mailbox.userId}
                    </div>
                  </div>
                  {renderActions(mailbox)}
                </div>
                <div className="mt-3 flex flex-wrap items-center gap-x-2 gap-y-1">
                  <StatusBadge tone={mailbox.status === "active" ? "success" : "muted"}>
                    {mailbox.status === "active" ? uiText("启用") : uiText("停用")}
                  </StatusBadge>
                  <span className="text-xs text-muted-foreground">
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
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{uiText("地址")}</TableHead>
                <TableHead>{uiText("归属用户")}</TableHead>
                <TableHead>{uiText("名称")}</TableHead>
                <TableHead>{uiText("配额")}</TableHead>
                <TableHead>{uiText("状态")}</TableHead>
                <TableHead className="w-16 text-right">
                  <span className="sr-only">{uiText("操作")}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {slice.rows.map((mailbox) => (
                <TableRow key={mailbox.id}>
                  <TableCell className="font-medium">{mailbox.address}</TableCell>
                  <TableCell className="text-muted-foreground">
                    {mailbox.userEmail || mailbox.userId}
                  </TableCell>
                  <TableCell>{mailbox.displayName}</TableCell>
                  <TableCell>
                    {mailbox.quotaMb > 0
                      ? `${uiText("{0}", [mailbox.quotaMb])} MB`
                      : uiText("不限")}
                  </TableCell>
                  <TableCell>
                    <StatusBadge tone={mailbox.status === "active" ? "success" : "muted"}>
                      {mailbox.status === "active" ? uiText("启用") : uiText("停用")}
                    </StatusBadge>
                  </TableCell>
                  <TableCell>{renderActions(mailbox)}</TableCell>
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
      {canUpdate && editingMailbox && (
        <EditMailboxDialog
          key={editingMailbox.id}
          mailbox={editingMailbox}
          open
          onOpenChange={(open) => {
            if (!open) setEditingId(null)
          }}
        />
      )}
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive
        pending={remove.isPending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={(password) => pendingConfirm?.onConfirm(password)}
        requirePassword={pendingConfirm?.requirePassword ?? false}
      />
    </Card>
  )
}

export function AliasesSection({
  aliases,
  domains,
  request,
}: {
  aliases: Alias[]
  domains: Domain[]
  request: AddressListRequest
}) {
  useUiLanguage()

  const isMobile = useIsMobile()
  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(user, "admin.aliases.create")
  const canUpdate = hasPermission(user, "admin.aliases.update")
  const canDelete = hasPermission(user, "admin.aliases.delete")
  const domainNames = React.useMemo(
    () => new Map(domains.map((domain) => [domain.id, domain.name])),
    [domains]
  )
  const loading = request.isPending
  const { slice, filters, setPage } = useAddressList(aliases, domainNames)
  const update = useMutation({
    mutationFn: async (alias: Alias) => {
      const before = aliasListState(qc)
      // 只发送状态，避免用列表里的旧地址覆盖其他管理员刚修改的转发目标。
      const result = await api.updateAlias(alias.id, { enabled: !alias.enabled })
      if (!refreshAliases(qc, { kind: "toggle", alias, before, result }))
        throw new ApiError(0, "响应内容格式错误")
    },
    onSuccess: () => toast({ title: uiText("别名已更新") }),
    onError: (e) => toast({ title: uiText("更新失败"), description: errorMessage(e) }),
  })
  const remove = useMutation({
    mutationFn: async (alias: Alias) => {
      const before = aliasListState(qc)
      const result = await api.deleteAlias(alias.id)
      if (!refreshAliases(qc, { kind: "delete", alias, before, result }))
        throw new ApiError(0, "响应内容格式错误")
    },
    onSuccess: () => {
      setPendingConfirm(null)
      toast({ title: uiText("别名已删除") })
    },
    onError: (e) => toast({ title: uiText("删除失败"), description: errorMessage(e) }),
  })
  const renderActions = (alias: Alias) => (
    <AliasActions
      alias={alias}
      onToggle={canUpdate ? () => update.mutate(alias) : undefined}
      onDelete={
        canDelete
          ? () =>
              setPendingConfirm({
                title: uiText("删除别名？"),
                description: uiMessage("{0} 将不再转发到 {1}。", [alias.source, alias.destination]),
                confirmText: "删除别名",
                onConfirm: () => remove.mutate(alias),
              })
          : undefined
      }
    />
  )
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
          <div>
            <CardTitle>{uiText("地址别名投递")}</CardTitle>
            <p className="mt-1 text-sm text-muted-foreground">
              {uiText(
                "将某个收件地址投递到目标邮箱；用户收件后的自动转发请在“个人设置 → 收件规则”中配置。"
              )}
            </p>
          </div>
          {canCreate && <CreateAliasDialog domains={domains} />}
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        <AddressListFilters
          {...filters}
          request={request}
          placeholder={uiText("搜索来源、目标或域名")}
        />
        {loading && <ListSkeleton />}
        {isMobile ? (
          <div className="space-y-3">
            {slice.rows.map((alias) => (
              <div key={alias.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="truncate font-medium">{alias.source}</div>
                    <div className="truncate text-xs text-muted-foreground">
                      {alias.destination}
                    </div>
                  </div>
                  {renderActions(alias)}
                </div>
                <div className="mt-3 flex flex-wrap gap-2">
                  <StatusBadge tone={alias.enabled ? "success" : "muted"}>
                    {alias.enabled ? uiText("启用") : uiText("停用")}
                  </StatusBadge>
                  <Badge variant="outline">
                    {domainNames.get(alias.domainId) || alias.domainId}
                  </Badge>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{uiText("来源")}</TableHead>
                <TableHead>{uiText("目标")}</TableHead>
                <TableHead>{uiText("域名")}</TableHead>
                <TableHead>{uiText("状态")}</TableHead>
                <TableHead className="w-16 text-right">
                  <span className="sr-only">{uiText("操作")}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {slice.rows.map((alias) => (
                <TableRow key={alias.id}>
                  <TableCell className="font-medium">{alias.source}</TableCell>
                  <TableCell>{alias.destination}</TableCell>
                  <TableCell className="text-muted-foreground">
                    {domainNames.get(alias.domainId) || alias.domainId}
                  </TableCell>
                  <TableCell>
                    <StatusBadge tone={alias.enabled ? "success" : "muted"}>
                      {alias.enabled ? uiText("启用") : uiText("停用")}
                    </StatusBadge>
                  </TableCell>
                  <TableCell>{renderActions(alias)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {!loading && !request.isError && !filters.count && (
          <Empty text={uiText(filters.total ? "没有匹配的别名转发" : "暂无别名转发")} />
        )}
        <PaginationBar
          page={slice.page}
          totalPages={slice.totalPages}
          totalItems={filters.count}
          onPageChange={setPage}
        />
      </CardContent>
      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("删除")}
        destructive
        pending={remove.isPending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={(password) => pendingConfirm?.onConfirm(password)}
        requirePassword={pendingConfirm?.requirePassword ?? false}
      />
    </Card>
  )
}

function MailboxActions({
  mailbox,
  onEdit,
  onDelete,
}: {
  mailbox: MailboxType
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
            className="h-8 w-8 text-muted-foreground hover:text-foreground"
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
            <DropdownMenuItem className="text-destructive" onSelect={onDelete}>
              {uiText("删除邮箱")}
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function AliasActions({
  alias,
  onToggle,
  onDelete,
}: {
  alias: Alias
  onToggle?: () => void
  onDelete?: () => void
}) {
  useUiLanguage()

  if (!onToggle && !onDelete) return null
  return (
    <div className="flex justify-end" data-row-actions="alias">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className="h-8 w-8 text-muted-foreground hover:text-foreground"
            aria-label={uiText("别名操作：{0}", [alias.source])}
            title={uiText("别名操作")}
          >
            <MoreHorizontal className="h-4 w-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {onToggle && (
            <DropdownMenuItem onSelect={onToggle}>
              {alias.enabled ? uiText("停用") : uiText("启用")}
            </DropdownMenuItem>
          )}
          {onToggle && onDelete && <DropdownMenuSeparator />}
          {onDelete && (
            <DropdownMenuItem className="text-destructive" onSelect={onDelete}>
              {uiText("删除别名")}
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function EditMailboxDialog({
  mailbox,
  open,
  onOpenChange,
}: {
  mailbox: MailboxType
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  const qc = useQueryClient()
  const owners = useMailboxOwners(open)
  const ownerId = React.useId()
  // 已停用的当前主人仍可保留，不能把邮箱改归属给其他停用用户。
  const users = React.useMemo(
    () =>
      owners.data?.items.filter((u) => !u.disabled || u.id === mailbox.userId) ?? [
        { id: mailbox.userId, email: mailbox.userEmail || mailbox.userId, disabled: false },
      ],
    [owners.data, mailbox.userId, mailbox.userEmail]
  )
  const [initial] = React.useState(mailbox)
  const [userId, setUserId] = React.useState(initial.userId)
  const [status, setStatus] = React.useState(initial.status)
  const ownerChanged = userId !== initial.userId
  const ownerStale = mailbox.userId !== initial.userId
  type MailboxUpdate = Parameters<typeof api.updateMailbox>[1]
  // 每次提交独立统计。取消后 reset 解除本次订阅，旧请求即使迟到也不能解锁下一次确认。
  const transferImpact = useMutation({
    mutationFn: async (patch: MailboxUpdate) => ({
      patch,
      impact: await api.mailboxTransferImpact(mailbox.id),
    }),
  })
  const pendingSave = transferImpact.data?.patch
  const impact = transferImpact.data?.impact
  const mut = useMutation({
    mutationFn: (patch: MailboxUpdate) => api.updateMailbox(mailbox.id, patch),
    onSuccess: () => {
      invalidateAdmin(qc)
      onOpenChange(false)
      toast({ title: uiText("邮箱已更新") })
    },
    onError: (e) => {
      transferImpact.reset()
      toast({ title: uiText("更新失败"), description: errorMessage(e) })
    },
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("编辑邮箱")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending || !transferImpact.isIdle || ownerStale) return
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
            const patch: MailboxUpdate = {}
            if (displayName !== initial.displayName) patch.displayName = displayName
            if (quotaMb !== initial.quotaMb) patch.quotaMb = quotaMb
            if (status !== initial.status) patch.status = status
            if (ownerChanged) transferImpact.mutate({ ...patch, userId })
            else mut.mutate(patch)
          }}
        >
          <Field name="address" label={uiText("邮箱地址")} value={mailbox.address} readOnly />
          <div className="space-y-2">
            <Label htmlFor={ownerId}>{uiText("归属用户")}</Label>
            <DirectorySelect
              id={ownerId}
              value={userId}
              onValueChange={setUserId}
              disabled={!owners.data}
              items={users}
              itemLabel={(u) => (u.disabled ? u.email + uiText("（已停用）") : u.email)}
            />
          </div>
          {owners.isError && <OwnerLoadError retry={owners.refetch} />}
          <div className="grid grid-cols-2 gap-3">
            <Field
              name="displayName"
              label={uiText("显示名称")}
              defaultValue={initial.displayName}
              maxLength={80}
            />
            <Field
              name="quotaMb"
              label={uiText("配额 MB（0 为不限）")}
              type="number"
              defaultValue={String(initial.quotaMb)}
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
          {ownerStale && (
            <p role="alert" className="text-sm text-destructive">
              {uiText("邮箱归属已变更，请关闭后重新编辑。")}
            </p>
          )}
          <DialogFooter>
            <Button disabled={mut.isPending || ownerStale}>
              {mut.isPending ? uiText("保存中...") : uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog
        open={!ownerStale && !transferImpact.isIdle}
        title={uiMessage("把 {0} 转移给另一个用户？", [mailbox.address])}
        description={
          impact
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
        confirmDisabled={!impact}
        destructive
        pending={mut.isPending}
        onOpenChange={(next) => {
          if (!next && !mut.isPending) transferImpact.reset()
        }}
        onConfirm={() => {
          // #23：看不到影响范围（加载中/失败）时不允许执行不可逆转移。
          if (!impact || ownerStale || !ownerChanged) return
          if (pendingSave && !mut.isPending) mut.mutate(pendingSave)
        }}
      />
    </Dialog>
  )
}

function CreateDomainDialog() {
  useUiLanguage()

  const qc = useQueryClient()
  const [open, setOpen] = React.useState(false)
  const mut = useMutation({
    ...domainWriteOptions(qc),
    onSuccess: (_, _change, context) => {
      if (context.generation !== authSessionGeneration()) return
      setOpen(false)
      toast({ title: uiText("域名已创建") })
    },
    onError: (error, _change, context) => {
      if (context?.generation !== authSessionGeneration()) return
      toast({ title: uiText("创建失败"), description: errorMessage(error) })
    },
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button variant="outline">
          <Plus className="h-4 w-4" />
          {uiText("域名")}
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("添加域名")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending) return
            mut.mutate({
              kind: "create",
              name: String(new FormData(e.currentTarget).get("name") || ""),
            })
          }}
        >
          <Field
            disabled={mut.isPending}
            name="name"
            label={uiText("域名")}
            placeholder="example.com"
            maxLength={253}
          />
          <DialogFooter>
            <Button disabled={mut.isPending}>
              {mut.isPending ? uiText("创建中...") : uiText("创建")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// 列表已有归属地址，只有添加和编辑弹窗需要全量用户。共用用户管理页的缓存。
function useMailboxOwners(open: boolean) {
  return useQuery({ queryKey: ["admin", "users"], queryFn: api.users, enabled: open })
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

function CreateMailboxDialog() {
  useUiLanguage()

  const qc = useQueryClient()
  const [open, setOpen] = React.useState(false)
  const owners = useMailboxOwners(open)
  const ownerId = React.useId()
  const dialogDomains = useQuery({
    queryKey: ["admin", "domains"],
    queryFn: api.domains,
    enabled: open,
    staleTime: 60_000,
  })
  const resolvedDomains = dialogDomains.data?.items
  const [selectedDomain, setDomainId] = React.useState("")
  const [userId, setUserId] = React.useState("")
  const activeUsers = React.useMemo(
    () => (open ? (owners.data?.items ?? []).filter((user) => !user.disabled) : []),
    [open, owners.data]
  )
  // 首次加载后固定默认选择。刷新改变排序时不能把正在填写的邮箱分给另一人。
  React.useEffect(() => {
    if (!open) return
    if (!selectedDomain && resolvedDomains?.[0]) setDomainId(resolvedDomains[0].id)
    if (!userId && activeUsers[0]) setUserId(activeUsers[0].id)
  }, [open, selectedDomain, resolvedDomains, userId, activeUsers])
  const domainId = resolvedDomains?.some((d) => d.id === selectedDomain) ? selectedDomain : ""
  const selectedUserId = activeUsers.some((user) => user.id === userId) ? userId : ""
  const mut = useMutation({
    mutationFn: ({ form, quotaMb }: { form: FormData; quotaMb: number }) =>
      api.createMailbox({
        domainId,
        localPart: String(form.get("localPart")),
        displayName: String(form.get("displayName")),
        quotaMb,
        userId: selectedUserId,
      }),
    onSuccess: () => {
      invalidateAdmin(qc)
      setOpen(false)
      toast({ title: uiText("邮箱已创建") })
    },
    onError: (e) => toast({ title: uiText("创建失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button>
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
            if (mut.isPending || !domainId || !selectedUserId) return
            const form = new FormData(e.currentTarget)
            const quotaMb = parseQuotaMb(form)
            if (quotaMb === null) {
              toast({
                title: uiText("配额无效"),
                description: uiText("配额请填 0 或正整数（0 为不限）"),
              })
              return
            }
            mut.mutate({ form, quotaMb })
          }}
        >
          <DomainSelect domains={resolvedDomains ?? []} value={domainId} onChange={setDomainId} />
          <div className="grid grid-cols-2 gap-3">
            <Field name="localPart" label={uiText("账号")} placeholder="alice" />
            <Field name="displayName" label={uiText("显示名")} placeholder="Alice" maxLength={80} />
          </div>
          <div className="space-y-2">
            <Label htmlFor={ownerId}>{uiText("所属用户")}</Label>
            <DirectorySelect
              id={ownerId}
              value={selectedUserId}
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
          <DialogFooter>
            <Button disabled={mut.isPending || !domainId || !selectedUserId}>
              {mut.isPending ? uiText("创建中...") : uiText("添加邮箱")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function CreateAliasDialog({ domains }: { domains: Domain[] }) {
  useUiLanguage()

  const qc = useQueryClient()
  const [open, setOpen] = React.useState(false)
  const [domainId, setDomainId] = React.useState("")
  React.useEffect(() => {
    if (!domainId && domains[0]) setDomainId(domains[0].id)
  }, [domains, domainId])
  const mut = useMutation({
    mutationFn: (form: FormData) =>
      api.createAlias({
        domainId,
        source: String(form.get("source")),
        destination: String(form.get("destination")),
        enabled: true,
      }),
    onSuccess: () => {
      refreshAliases(qc)
      setOpen(false)
      toast({ title: uiText("别名已创建") })
    },
    onError: (e) => toast({ title: uiText("创建失败"), description: errorMessage(e) }),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button size="sm">
          <Plus className="h-4 w-4" />
          {uiText("添加别名")}
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("创建别名/转发")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending) return
            mut.mutate(new FormData(e.currentTarget))
          }}
        >
          <DomainSelect domains={domains} value={domainId} onChange={setDomainId} />
          <Field
            name="source"
            label={uiText("来源")}
            placeholder={uiText("sales 或 sales@example.com")}
          />
          <Field name="destination" label={uiText("目标邮箱")} placeholder="alice@example.com" />
          <DialogFooter>
            <Button disabled={mut.isPending || !domainId}>
              {mut.isPending ? uiText("创建中...") : uiText("创建")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function DNSPanel({ domain, embedded = false }: { domain?: Domain; embedded?: boolean }) {
  useUiLanguage()

  const me = useMe()
  const user = me.data?.user
  const canCheckDNS = hasPermission(user, "admin.dns.check")
  const qc = useQueryClient()
  const records = useQuery({
    queryKey: ["dns-records", domain?.id],
    queryFn: () => api.dnsRecords(domain!.id),
    enabled: !!domain,
  })
  const check = useMutation({
    mutationFn: () => api.checkDns(domain!.id),
    onSuccess: (res) => {
      qc.invalidateQueries({ queryKey: ["admin", "domains"] })
      toast({
        title:
          res.status === "ok"
            ? "DNS 检测通过"
            : res.status === "unknown"
              ? "DNS 检测未能判定"
              : "DNS 检测未通过",
        description: Object.values(res.checks)
          .map((c) => c.message)
          .join("；"),
      })
    },
    onError: (e) => toast({ title: uiText("DNS 检测失败"), description: errorMessage(e) }),
  })
  if (!domain)
    return (
      <Card>
        <CardContent className="p-6 text-muted-foreground">{uiText("请选择域名")}</CardContent>
      </Card>
    )
  const content = (
    <>
      <p className="mb-3 text-sm text-muted-foreground">
        {uiText("以下为需要在域名 DNS 管理中添加的记录：")}
      </p>
      <div className="space-y-3">
        {records.isLoading && <Empty text={uiText("正在读取 DNS 记录...")} />}
        {records.isError && (
          <div role="alert">
            <Empty text={uiText("无法加载 DNS 记录，请关闭后重试")} />
          </div>
        )}
        {records.data?.items.map((r) => (
          <DNSRecordRow key={`${r.type}-${r.name}`} record={r} />
        ))}
      </div>
      {check.data && (
        <>
          <Separator className="my-4" />
          <div className="flex items-center gap-2 text-sm font-medium text-muted-foreground">
            <CheckCircle2 className="h-4 w-4" />
            {uiText("检测结果")}
          </div>
          <div className="mt-2 space-y-2">
            {Object.entries(check.data.checks).map(([k, v]) => (
              <div key={k} className="flex items-center gap-2 text-sm">
                <CheckCircle2
                  className={`h-4 w-4 shrink-0 ${v.ok ? "text-success-strong dark:text-success" : "text-destructive"}`}
                />
                <span className="font-medium">{uiText(dnsCheckLabel(k))}:</span>{" "}
                {dnsCheckMessage(v.message, v.ok)}
              </div>
            ))}
          </div>
        </>
      )}
    </>
  )
  const checkButton = canCheckDNS ? (
    <Button variant="outline" size="sm" onClick={() => check.mutate()} disabled={check.isPending}>
      <RefreshCcw className={cn("h-4 w-4", check.isPending && "animate-spin")} />
      {check.isPending ? uiText("检测中...") : uiText("检测")}
    </Button>
  ) : null
  const header = (
    <div className="flex items-center justify-between">
      <CardTitle>{uiText("DNS 记录")}</CardTitle>
      {checkButton}
    </div>
  )
  if (embedded)
    return (
      <div className="space-y-4">
        <div className="flex items-center justify-between">
          <div className="font-medium">{uiText("DNS 记录")}</div>
          {checkButton}
        </div>
        {content}
      </div>
    )
  return (
    <Card>
      <CardHeader>{header}</CardHeader>
      <CardContent>{content}</CardContent>
    </Card>
  )
}

function dnsCheckLabel(key: string): string {
  if (key === "helo_spf") return "HELO SPF"
  return key.toUpperCase()
}

function dnsDescription(record: DNSRecord): string {
  if (record.type === "TXT" && record.name.startsWith("_dmarc"))
    return "声明域名的 DMARC 策略（如何处理未通过 SPF/DKIM 验证的邮件）。"
  if (record.type === "TXT" && record.value.includes("DKIM1"))
    return "DKIM 公钥。收件服务器用此密钥验证邮件是否由你发出。"
  if (record.type === "TXT" && record.value === "v=spf1 a -all")
    return "授权邮件服务器主机名用于 SMTP HELO，避免对方报告 HELO 未发布 SPF。"
  if (record.type === "TXT" && record.value.includes("spf1"))
    return "声明哪些服务器有权使用你的域名发件，防止伪造。"
  if (record.type === "MX")
    return uiText("确保 {0} 的 A 记录已指向你的服务器 IP，邮件才能到达。", [record.name])
  return ""
}

function DNSRecordRow({ record }: { record: DNSRecord }) {
  useUiLanguage()

  const text = `${record.type} ${record.name} ${record.value}`
  const desc = dnsDescription(record)
  return (
    <div className="rounded-xl border border-border/70 bg-card p-3">
      <div className="mb-2 flex items-center justify-between">
        <Badge variant="outline" className="font-mono">
          {record.type}
        </Badge>
        <Button
          size="sm"
          variant="ghost"
          className="h-7 gap-1 text-xs"
          onClick={() => {
            void copyToClipboard(text).then((ok) =>
              toast({ title: uiText(ok ? "已复制" : "复制失败，请手动选择") })
            )
          }}
        >
          <Copy className="h-3.5 w-3.5" />
          {uiText("复制")}
        </Button>
      </div>
      {desc && <p className="mb-2 text-xs text-muted-foreground">{uiText(desc)}</p>}
      <div className="break-all font-mono text-xs text-muted-foreground">
        <div>
          <span className="text-foreground">{uiText("名称：")}</span> {record.name}
        </div>
        <div>
          <span className="text-foreground">{uiText("值：")}</span> {record.value}
        </div>
        <div>
          <span className="text-foreground">TTL:</span> {uiText("{0}", [record.ttl])}s
        </div>
      </div>
    </div>
  )
}

// 配额 0 表示不限，必须原样提交；空值/小数/负数不能被静默改成默认 1024，
// 否则用户清空输入框保存会得到「邮箱已更新」而配额其实变了。
function parseQuotaMb(form: FormData): number | null {
  const raw = String(form.get("quotaMb") ?? "").trim()
  if (raw === "") return null
  const n = Number(raw)
  return Number.isInteger(n) && n >= 0 ? n : null
}
function DomainSelect({
  domains,
  value,
  onChange,
}: {
  domains: Domain[]
  value: string
  onChange: (value: string) => void
}) {
  useUiLanguage()

  return (
    <div className="space-y-2">
      <Label>{uiText("域名")}</Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger>
          <SelectValue placeholder={uiText("选择域名")} />
        </SelectTrigger>
        <SelectContent>
          {domains.map((d) => (
            <SelectItem key={d.id} value={d.id}>
              {d.name}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}
