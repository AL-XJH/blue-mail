import { DomainCollectionDialog } from "@/components/domain-collection-dialog"
import { dnsCheckMessage, dnsStatusLabel } from "@/lib/diagnostic-messages"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { copyToClipboard } from "@/lib/clipboard"
import * as React from "react"
import { useIsMutating, useQuery, useQueryClient } from "@tanstack/react-query"
import {
  CheckCircle2,
  CircleHelp,
  CircleX,
  ClipboardList,
  Copy,
  Plus,
  RefreshCcw,
  Trash2,
} from "lucide-react"
import { adminApi } from "@/lib/admin-api"
import type { DNSRecord, Domain } from "@/lib/api-types"
import { cn } from "@/lib/utils"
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
import { dnsTone, destructiveOutlineClass, type PendingConfirm } from "@/components/admin-config"
import { StatusBadge } from "@/components/status-badge"
import { useSessionMutation } from "@/hooks/use-credential-mutation"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import { authSessionGeneration } from "@/lib/auth-session"
import { domainListState } from "@/lib/admin-cache"
import { refreshAfterWrite } from "@/lib/query-cache"
import { domainWriteKey, domainWriteOptions } from "@/lib/admin-domain-write"
import { Empty, ListSkeleton, PaginationBar } from "@/components/admin-fields"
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
  const write = useSessionMutation({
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
  function submit(change: Parameters<typeof write.mutate>[0]) {
    if (!qc.isMutating({ mutationKey: domainWriteKey })) write.mutate(change)
  }
  const blocked = writing || request.isFetching || request.isError
  return (
    <Card className="@container min-w-0">
      <CardHeader className="p-4 @lg:p-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <CardTitle>{uiText("域名管理")}</CardTitle>
          {canCreate && <CreateDomainDialog writing={writing} />}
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
              <div className="grid grid-cols-2 gap-2 empty:hidden @min-[23rem]:flex @min-[23rem]:flex-wrap @min-[37rem]:justify-end [&>button]:h-9">
                {canViewDNS && <DomainDNSDialog domain={domain} />}
                {user?.role === "admin" && canUpdate && (
                  <DomainCollectionDialog domainId={domain.id} domainName={domain.name} />
                )}
                {canUpdate && (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={blocked}
                    onClick={() => {
                      if (domain.status !== "active") {
                        submit({ kind: "update", domain, status: "active" })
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
                        onConfirm: () => submit({ kind: "update", domain, status: "disabled" }),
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
                    className={cn(
                      destructiveOutlineClass,
                      "dark:text-rose-300 dark:hover:text-rose-200"
                    )}
                    disabled={blocked}
                    onClick={() =>
                      setPendingConfirm({
                        title: uiText("删除域名？"),
                        description: uiMessage(
                          "将从服务器移除域名 {0}。域名下仍有邮箱时无法删除，请先删除或迁移这些邮箱。",
                          [domain.name]
                        ),
                        confirmText: "删除域名",
                        action: "remove",
                        onConfirm: () => submit({ kind: "delete", domain }),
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
        confirmDisabled={blocked}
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
      <DialogContent className="max-h-[86dvh] w-[calc(100%-1.5rem)] grid-cols-[minmax(0,1fr)] overflow-y-auto p-4 sm:max-w-3xl sm:p-6">
        <DialogHeader>
          <DialogTitle className="pr-7 text-left leading-snug wrap-anywhere">
            {domain.name} DNS
          </DialogTitle>
        </DialogHeader>
        <DNSPanel
          key={JSON.stringify([domain.name, domain.dkimSelector])}
          domain={domain}
          embedded
        />
      </DialogContent>
    </Dialog>
  )
}

function CreateDomainDialog({ writing }: { writing: boolean }) {
  useUiLanguage()

  const qc = useQueryClient()
  const [open, setOpen] = React.useState(false)
  const mut = useSessionMutation({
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
        <Button variant="outline" disabled={writing}>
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
            if (qc.isMutating({ mutationKey: domainWriteKey })) return
            mut.mutate({
              kind: "create",
              name: String(new FormData(e.currentTarget).get("name") || ""),
            })
          }}
        >
          <Field
            disabled={writing}
            name="name"
            label={uiText("域名")}
            placeholder="example.com"
            maxLength={253}
          />
          <DialogFooter>
            <Button disabled={writing}>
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
    queryKey: ["dns-records", domain?.id, domain?.name, domain?.dkimSelector],
    queryFn: ({ signal }) => adminApi.dnsRecords(domain!.id, domain!.name, signal),
    enabled: !!domain,
  })
  // 检测会写入服务端域名状态。跨弹窗共用在途锁，离线时也不能排队重放。
  const checkKey = ["admin-dns-check", domain?.id]
  const checking = useIsMutating({ mutationKey: checkKey }) > 0
  const check = useSessionMutation({
    mutationKey: checkKey,
    mutationFn: (target: Domain) => {
      const state = domainListState(qc)
      const current = state?.data?.items.find((row) => row.id === target.id)
      if (
        state?.status !== "success" ||
        !current ||
        current.name !== target.name ||
        current.dkimSelector !== target.dkimSelector ||
        current.createdAt !== target.createdAt
      )
        throw new ApiError(409, "域名状态已变化，请刷新后重试")
      return adminApi.checkDns(target.id, target.name)
    },
    onSuccess: (res) => {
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
    onSettled: (_, error) => {
      // 即使回执丢失，检测结果也可能已保存。只刷新目录，不重新执行检测。
      if (error instanceof ApiError && [400, 401, 403, 429].includes(error.status)) return
      return refreshAfterWrite(qc, ["admin", "domains"])
    },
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
        {records.isSuccess &&
          records.data.items.map((r) => <DNSRecordRow key={`${r.type}-${r.name}`} record={r} />)}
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
                      : "border-destructive/25 bg-destructive/5 text-destructive dark:text-rose-300"
                )}
              >
                <span className="mt-1 shrink-0 [&>svg]:size-4" aria-hidden="true">
                  {v.uncertain ? <CircleHelp /> : v.ok ? <CheckCircle2 /> : <CircleX />}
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
      onClick={() => {
        if (!qc.isMutating({ mutationKey: checkKey })) check.mutate(domain)
      }}
      disabled={checking}
    >
      <RefreshCcw className={cn("h-4 w-4", checking && "motion-safe:animate-spin")} />
      {checking ? uiText("检测中...") : uiText("检测")}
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
    <div className="min-w-0 rounded-lg border border-border/80 bg-card p-3">
      <div className="mb-2 flex items-center justify-between">
        <Badge className="font-mono tracking-wide">{record.type}</Badge>
        <Button
          size="sm"
          variant="ghost"
          className="h-8 gap-1.5 text-xs text-brand-strong hover:bg-brand-soft hover:text-brand-strong"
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
