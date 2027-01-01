import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { useIsMutating } from "@tanstack/react-query"
import { Ellipsis, Plus } from "lucide-react"
import type { Alias, Domain } from "@/lib/api"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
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
import { hasPermission } from "@/lib/permissions"
import { aliasWriteKey, reviewedAlias, useAdminAliasWrite } from "@/hooks/use-admin-alias-write"
import { Empty, ListSkeleton } from "@/components/admin-fields"
import { PaginationBar } from "@/components/ui/pagination-bar"
import { Field } from "@/components/admin-form-fields"
import { useAddressList, type AddressListRequest } from "@/hooks/use-admin-address-list"
import { AddressListFilters, DomainSelect } from "@/components/admin-addresses"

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
  const [removing, setRemoving] = React.useState<Alias | null>(null)
  const busy = useIsMutating({ mutationKey: aliasWriteKey }) > 0
  const disabled = busy || request.isPending || request.isError || request.isFetching
  const canCreate = hasPermission(user, "admin.aliases.create")
  const canUpdate = hasPermission(user, "admin.aliases.update")
  const canDelete = hasPermission(user, "admin.aliases.delete")
  const domainNames = React.useMemo(
    () => new Map(domains.map((domain) => [domain.id, domain.name])),
    [domains]
  )
  const loading = request.isPending
  const { slice, filters, setPage } = useAddressList(aliases, domainNames, request)
  const write = useAdminAliasWrite(() => setRemoving(null))
  const changed = removing && (!reviewedAlias(aliases, removing) || !canDelete || request.isError)
  const renderActions = (alias: Alias) => (
    <AliasActions
      alias={alias}
      disabled={disabled}
      onToggle={canUpdate ? () => write.submit({ kind: "toggle", alias }) : undefined}
      onDelete={canDelete ? () => setRemoving(alias) : undefined}
    />
  )
  return (
    <Card className="@container min-w-0">
      <CardHeader className="p-4 @lg:p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="min-w-0 flex-auto @lg:flex-1">
            <CardTitle>{uiText("地址别名投递")}</CardTitle>
            <p className="mt-1.5 text-sm leading-6 text-muted-foreground">
              {uiText(
                "将某个收件地址投递到目标邮箱；用户收件后的自动转发请在“个人设置 → 收件规则”中配置。"
              )}
            </p>
          </div>
          {canCreate && <CreateAliasDialog domains={domains} disabled={busy} />}
        </div>
      </CardHeader>
      <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5 space-y-4">
        <AddressListFilters
          {...filters}
          request={request}
          placeholder={uiText("搜索来源、目标或域名")}
        />
        {loading && <ListSkeleton />}
        {isMobile ? (
          <div className="space-y-3">
            {slice.rows.map((alias) => (
              <div
                key={alias.id}
                className="min-w-0 rounded-lg border border-border/80 bg-muted/20 p-3 transition-colors focus-within:border-brand/40"
              >
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="wrap-anywhere text-sm font-semibold leading-5">
                      {alias.source}
                    </div>
                    <div className="mt-1 wrap-anywhere text-xs leading-5 text-muted-foreground">
                      {alias.destination}
                    </div>
                  </div>
                  {renderActions(alias)}
                </div>
                <div className="mt-3 flex flex-wrap items-center gap-2 border-t border-border/60 pt-2.5">
                  <StatusBadge tone={alias.enabled ? "success" : "muted"}>
                    {alias.enabled ? uiText("启用") : uiText("停用")}
                  </StatusBadge>
                  <Badge variant="outline" className="min-w-0 max-w-full wrap-anywhere">
                    {domainNames.get(alias.domainId) || alias.domainId}
                  </Badge>
                </div>
              </div>
            ))}
          </div>
        ) : (
          <Table className="table-fixed wrap-anywhere @max-[40rem]:text-[13px] @max-[40rem]:[&_td]:px-1 @max-[40rem]:[&_th]:px-1">
            <TableHeader>
              <TableRow>
                <TableHead>{uiText("来源")}</TableHead>
                <TableHead className="w-1/3">{uiText("目标")}</TableHead>
                <TableHead>{uiText("域名")}</TableHead>
                <TableHead className="w-14 @min-[40rem]:w-16">{uiText("状态")}</TableHead>
                <TableHead className="w-12 text-right">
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
                  <TableCell className="text-right">{renderActions(alias)}</TableCell>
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
        open={!!removing}
        title="删除别名？"
        description={
          changed
            ? "别名或投递目标已变化，请关闭后重新核对"
            : uiMessage("{0} 将不再转发到 {1}。", [
                removing?.source || "",
                removing?.destination || "",
              ])
        }
        confirmText="删除别名"
        destructive
        pending={write.isPending}
        confirmDisabled={disabled || !!changed}
        onOpenChange={(open) => {
          if (!open) setRemoving(null)
        }}
        onConfirm={() => removing && write.submit({ kind: "delete", alias: removing })}
      />
    </Card>
  )
}

function AliasActions({
  alias,
  disabled,
  onToggle,
  onDelete,
}: {
  alias: Alias
  disabled: boolean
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
            className="border-border/70 bg-card hover:border-brand/30 data-[state=open]:bg-brand-soft md:size-8"
            disabled={disabled}
            aria-label={uiText("别名操作：{0}", [alias.source])}
            title={uiText("别名操作")}
          >
            <Ellipsis className="h-4 w-4" />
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
            <DropdownMenuItem variant="destructive" onSelect={onDelete}>
              {uiText("删除别名")}
            </DropdownMenuItem>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function CreateAliasDialog({ domains, disabled }: { domains: Domain[]; disabled: boolean }) {
  useUiLanguage()

  const [open, setOpen] = React.useState(false)
  const [domainId, setDomainId] = React.useState("")
  React.useEffect(() => {
    if (!domainId && domains[0]) setDomainId(domains[0].id)
  }, [domains, domainId])
  const domain = domains.find((item) => item.id === domainId)
  const mut = useAdminAliasWrite(() => setOpen(false))
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button size="sm" className="min-w-0 max-w-full" disabled={disabled}>
          <ActionLabel icon={Plus}>{uiText("添加别名")}</ActionLabel>
        </Button>
      </DialogTrigger>
      <DialogContent closeDisabled={mut.isPending} aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle>{uiText("创建别名/转发")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (disabled || mut.isPending || !domain) return
            const form = new FormData(e.currentTarget)
            mut.submit({
              kind: "create",
              domain,
              source: String(form.get("source") ?? ""),
              destination: String(form.get("destination") ?? ""),
            })
          }}
        >
          <fieldset disabled={mut.isPending} className="min-w-0 space-y-4">
            <DomainSelect domains={domains} value={domain?.id ?? ""} onChange={setDomainId} />
            <Field
              name="source"
              label={uiText("来源")}
              placeholder={uiText("sales 或 sales@example.com")}
            />
            <Field name="destination" label={uiText("目标邮箱")} placeholder="alice@example.com" />
          </fieldset>
          {domainId && !domain && (
            <p role="alert" className="text-sm text-destructive">
              {uiText("域名已变化，请重新选择")}
            </p>
          )}
          <DialogFooter>
            <Button className="min-w-0" disabled={disabled || mut.isPending || !domain}>
              <ActionLabel
                icon={Plus}
                pendingText={mut.isPending ? uiText("创建中...") : undefined}
              >
                {uiText("创建")}
              </ActionLabel>
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
