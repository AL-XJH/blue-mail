import { adminApi } from "@/lib/admin-api"
import { DomainCollectionDialog } from "@/components/domain-collection-dialog"
import { dnsCheckMessage, dnsStatusLabel } from "@/lib/diagnostic-messages"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { copyToClipboard } from "@/lib/clipboard"
import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  CircleCheck,
  CircleHelp,
  CircleX,
  ClipboardList,
  Copy,
  Plus,
  Power,
  PowerOff,
  RefreshCcw,
  Trash2,
} from "lucide-react"
import type { DNSRecord, Domain } from "@/lib/api-types"
import { cn } from "@/lib/utils"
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
import { Separator } from "@/components/ui/separator"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { dnsTone, type PendingConfirm } from "@/components/admin-config"
import { StatusBadge } from "@/components/status-badge"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import { authSessionGeneration } from "@/lib/auth-session"
import { domainWriteKey, domainWriteOptions } from "@/lib/admin-domain-write"
import { adminActionIconClassName, Empty, ListSkeleton } from "@/components/admin-fields"
import { PaginationBar } from "@/components/ui/pagination-bar"
import { Field } from "@/components/admin-form-fields"
import { useAddressList, type AddressListRequest } from "@/hooks/use-admin-address-list"
import { AddressListFilters } from "@/components/admin-addresses"

export function DomainsSection({
  domains,
  request,
}: {
  domains: Domain[]
  request: AddressListRequest
}) {
  useUiLanguage()

  const loading = request.isPending
  const { slice: domainSlice, filters, setPage } = useAddressList(domains, undefined, request)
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
    <Card className="@container min-w-0">
      <CardHeader className="p-4 @lg:p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <CardTitle>{uiText("域名管理")}</CardTitle>
          {canCreate && <CreateDomainDialog />}
        </div>
      </CardHeader>
      <CardContent className="px-4 pb-4 @lg:px-5 @lg:pb-5 space-y-3">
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
              className="flex flex-col gap-3 rounded-lg border border-border/80 bg-muted/20 p-3 transition-colors focus-within:border-brand/40 @min-[37rem]:flex-row @min-[37rem]:items-center @min-[37rem]:p-4"
            >
              <div className="min-w-0 flex-1">
                <div className="wrap-anywhere font-semibold">{domain.name}</div>
                <div className="mt-0.5 wrap-anywhere text-xs leading-5 text-muted-foreground">
                  {uiText("选择器：")}
                  {domain.dkimSelector}
                </div>
                <div className="mt-2 flex flex-wrap items-center gap-2">
                  <StatusBadge tone={domain.status === "active" ? "success" : "muted"}>
                    {domain.status === "active" ? uiText("启用") : uiText("停用")}
                  </StatusBadge>
                  <StatusBadge tone={dnsTone(domain.dnsStatus)}>
                    {dnsStatusLabel(domain.dnsStatus)}
                  </StatusBadge>
                </div>
              </div>
              <div className="grid min-w-0 max-w-full grid-cols-2 gap-2 empty:hidden @min-[23rem]:flex @min-[23rem]:flex-wrap @min-[37rem]:justify-end [&>button]:h-9 [&>button]:min-w-0 [&>button]:max-w-full">
                {canViewDNS && <DomainDNSDialog domain={domain} />}
                {user?.role === "admin" && canUpdate && (
                  <DomainCollectionDialog domainId={domain.id} domainName={domain.name} />
                )}
                {canUpdate && (
                  <Button
                    variant="outline"
                    size="sm"
                    className={adminActionIconClassName}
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
                    <ActionLabel icon={domain.status === "active" ? PowerOff : Power}>
                      {domain.status === "active" ? uiText("停用") : uiText("启用")}
                    </ActionLabel>
                  </Button>
                )}
                {canDelete && (
                  <Button
                    variant="destructive"
                    size="sm"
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
                    <ActionLabel icon={Trash2}>{uiText("删除")}</ActionLabel>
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
        <Button
          variant="outline"
          size="sm"
          className={cn("min-w-0 max-w-full", adminActionIconClassName)}
        >
          <ActionLabel icon={ClipboardList}>DNS</ActionLabel>
        </Button>
      </DialogTrigger>
      <DialogContent className="max-h-[86dvh] w-[calc(100%-1.5rem)] grid-cols-[minmax(0,1fr)] overflow-y-auto p-4 sm:max-w-3xl sm:p-6">
        <DialogHeader>
          <DialogTitle className="pr-7 text-left leading-snug wrap-anywhere">
            {domain.name} DNS
          </DialogTitle>
        </DialogHeader>
        <DNSPanel domain={domain} embedded />
      </DialogContent>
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
        <Button size="sm" className="min-w-0 max-w-full">
          <ActionLabel icon={Plus}>{uiText("域名")}</ActionLabel>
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
            <Button className="min-w-0" disabled={mut.isPending}>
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

function DNSPanel({ domain, embedded = false }: { domain?: Domain; embedded?: boolean }) {
  useUiLanguage()

  const me = useMe()
  const user = me.data?.user
  const canCheckDNS = hasPermission(user, "admin.dns.check")
  const qc = useQueryClient()
  const records = useQuery({
    queryKey: ["dns-records", domain?.id],
    queryFn: () => adminApi.dnsRecords(domain!.id),
    enabled: !!domain,
  })
  const check = useMutation({
    mutationFn: () => adminApi.checkDns(domain!.id),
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
        {records.isLoading && <Empty state="loading" text={uiText("正在读取 DNS 记录...")} />}
        {records.isError && (
          <div role="alert">
            <Empty state="error" text={uiText("无法加载 DNS 记录，请关闭后重试")} />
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
            <ClipboardList aria-hidden="true" className="size-4" />
            {uiText("检测结果")}
          </div>
          <div className="mt-2 space-y-2">
            {Object.entries(check.data.checks).map(([k, v]) => (
              <div
                key={k}
                className={cn(
                  "flex items-start gap-2 rounded-lg border px-3 py-2 text-sm leading-6 wrap-anywhere",
                  v.uncertain
                    ? "border-warning-border bg-warning-soft text-warning-strong"
                    : v.ok
                      ? "border-success-border bg-success-soft text-success-strong"
                      : "border-destructive/25 bg-destructive/5 text-destructive"
                )}
              >
                <span className="mt-1 shrink-0 [&>svg]:size-4" aria-hidden="true">
                  {v.uncertain ? <CircleHelp /> : v.ok ? <CircleCheck /> : <CircleX />}
                </span>
                <div className="min-w-0">
                  <span className="font-semibold">{uiText(dnsCheckLabel(k))}:</span>{" "}
                  {dnsCheckMessage(v.message, v.ok)}
                </div>
              </div>
            ))}
          </div>
        </>
      )}
    </>
  )
  const checkButton = canCheckDNS ? (
    <Button
      variant="outline"
      size="sm"
      className={cn("min-w-0 max-w-full", adminActionIconClassName)}
      onClick={() => check.mutate()}
      disabled={check.isPending}
      aria-busy={check.isPending}
    >
      <ActionLabel
        icon={RefreshCcw}
        pendingText={check.isPending ? uiText("检测中...") : undefined}
      >
        {uiText("检测")}
      </ActionLabel>
    </Button>
  ) : null
  const header = (
    <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
      <CardTitle className="min-w-0 max-w-full wrap-anywhere">{uiText("DNS 记录")}</CardTitle>
      {checkButton}
    </div>
  )
  if (embedded)
    return (
      <div className="min-w-0 space-y-4">
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
          <div className="min-w-0 max-w-full font-medium wrap-anywhere">{uiText("DNS 记录")}</div>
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
    return "声明哪些服务器有权使用你的域名发件。"
  if (record.type === "MX")
    return uiText("确保 {0} 的 A 记录已指向你的服务器 IP，邮件才能到达。", [record.name])
  return ""
}

function DNSRecordRow({ record }: { record: DNSRecord }) {
  useUiLanguage()

  const text = `${record.type} ${record.name} ${record.value}`
  const desc = dnsDescription(record)
  return (
    <div className="min-w-0 rounded-lg border border-border/80 bg-card p-3">
      <div className="mb-2 flex flex-wrap items-center gap-2">
        <Badge className="font-mono tracking-wide">{record.type}</Badge>
        <Button
          size="sm"
          variant="outline"
          className={cn("ml-auto max-w-full", adminActionIconClassName)}
          onClick={() => {
            void copyToClipboard(text).then((ok) =>
              toast({ title: uiText(ok ? "已复制" : "复制失败，请手动选择") })
            )
          }}
        >
          <Copy aria-hidden="true" />
          <span className="truncate">{uiText("复制")}</span>
        </Button>
      </div>
      {desc && (
        <p className="mb-3 text-xs leading-5 wrap-anywhere text-muted-foreground">{uiText(desc)}</p>
      )}
      <div className="space-y-1.5 rounded-lg bg-muted/60 px-3 py-2 font-mono text-[13px] leading-5 wrap-anywhere tabular-nums [&_span]:font-sans [&_span]:text-xs [&_span]:text-muted-foreground">
        <div>
          <span>{uiText("名称：")}</span> {record.name}
        </div>
        <div>
          <span>{uiText("值：")}</span> {record.value}
        </div>
        <div>
          <span>TTL:</span> {uiText("{0}", [record.ttl])}s
        </div>
      </div>
    </div>
  )
}
