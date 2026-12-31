import { adminApi } from "@/lib/admin-api"
import { StartupReady } from "@/components/route-startup"
import * as React from "react"
import { useIsMutating, useQuery, useQueryClient } from "@tanstack/react-query"
import { RefreshCcw } from "lucide-react"
import { refreshAfterWrite } from "@/lib/query-cache"
import type {
  DomainACMEChallenge,
  DomainCertificatePayload,
  DomainCertificateSource,
  DomainCertificateStatus,
  DomainDNSProvider,
} from "@/lib/api-types"
import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { authSessionGeneration } from "@/lib/auth-session"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import { errorMessage } from "@/lib/ui-errors"
import { cn, formatDateTime } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"

const certificateQueryKey = ["admin", "domain-certificate"]

const sourceOptions: [DomainCertificateSource, string][] = [
  ["none", "无（仅 HTTP）"],
  ["manual", "手动上传 PEM"],
  ["acme_dns", "ACME 自动签发（Let's Encrypt）"],
]
const sourceLabels = Object.fromEntries(sourceOptions) as Record<DomainCertificateSource, string>

const challengeOptions: [DomainACMEChallenge, string][] = [
  ["http-01", "HTTP-01 文件验证（80 端口，无需 DNS 凭据）"],
  ["dns-01", "DNS-01 接口验证（需要 DNS 服务商 API Token）"],
]

const dnsProviderOptions: [DomainDNSProvider, string][] = [
  ["cloudflare", "Cloudflare"],
  ["alidns", "阿里云 DNS"],
  ["dnspod", "腾讯云 DNSPod"],
]

// 各服务商 API Token 的格式，显示在 Token 输入框的占位符里。
const dnsTokenFormats: Record<DomainDNSProvider, string> = {
  cloudflare: "请输入 API Token",
  alidns: "AccessKeyId:AccessKeySecret",
  dnspod: "SecretId:SecretKey",
}

type CertificateDraft = {
  accessUrl: string
  publicHostname: string
  source: DomainCertificateSource
  certificatePem: string
  privateKeyPem: string
  dnsApiToken: string
  dnsProvider: DomainDNSProvider
  challenge: DomainACMEChallenge
  domain: string
  acmeEmail: string
  autoRenew: boolean
}

function draftFromStatus(status: DomainCertificateStatus): CertificateDraft {
  return {
    accessUrl: status.accessUrl,
    publicHostname: status.publicHostname,
    source: status.source,
    certificatePem: "",
    privateKeyPem: "",
    dnsApiToken: "",
    dnsProvider: status.acme.dnsProvider || "cloudflare",
    challenge: status.acme.challenge || "http-01",
    domain: status.acme.domain,
    acmeEmail: status.acme.email,
    autoRenew: status.acme.autoRenew,
  }
}

// 服务端约定：accessUrl / publicHostname 传空串表示保持原值，因此这两项按输入原样提交。
// Token 只在用户输入了新值时才随请求发送。
function buildPayload(draft: CertificateDraft): DomainCertificatePayload {
  const base: DomainCertificatePayload = {
    accessUrl: draft.accessUrl.trim(),
    publicHostname: draft.publicHostname.trim(),
    source: draft.source,
  }
  if (draft.source === "manual") {
    return { ...base, certificatePem: draft.certificatePem, privateKeyPem: draft.privateKeyPem }
  }
  if (draft.source === "acme_dns") {
    const token = draft.dnsApiToken.trim()
    const acme = {
      challenge: draft.challenge,
      domain: draft.domain.trim(),
      acmeEmail: draft.acmeEmail.trim(),
      autoRenew: draft.autoRenew,
    }
    if (draft.challenge === "http-01") return { ...base, ...acme }
    return {
      ...base,
      ...acme,
      dnsProvider: draft.dnsProvider,
      ...(token ? { dnsApiToken: token } : {}),
    }
  }
  return base
}

function formatLocalDate(value: string) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return "-"
  return date.toLocaleDateString("zh-CN", { year: "numeric", month: "2-digit", day: "2-digit" })
}

function StatusRow({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex items-center justify-between gap-3 rounded-lg bg-muted/30 px-3 py-2 text-sm">
      <span className="shrink-0 text-muted-foreground">{label}</span>
      <span className="min-w-0 truncate font-medium tabular-nums text-foreground">{value}</span>
    </div>
  )
}

export function DomainCertificateSection() {
  const me = useMe()
  const user = me.data?.user
  const qc = useQueryClient()
  const id = React.useId()
  const canView = hasPermission(user, "admin.settings.view")
  const canUpdate = hasPermission(user, "admin.settings.update")
  // 离开证书页后请求仍可能进行，重进时也要锁住两个写入口。
  const writing = useIsMutating({ mutationKey: certificateQueryKey }) > 0
  const busy = () => qc.isMutating({ mutationKey: certificateQueryKey }) > 0
  const status = useQuery({
    queryKey: certificateQueryKey,
    queryFn: adminApi.domainCertificate,
    enabled: !!user && canView && !writing,
  })
  const [draft, setDraft] = React.useState<CertificateDraft | null>(null)
  const renewViaHttp =
    status.data?.source === "acme_dns" && status.data.acme.challenge === "http-01"
  // 独立检测，避免轮询覆盖草稿。反向代理也能通过公网 80 端口提供验证文件。
  const ports = useQuery({
    queryKey: ["admin", "domain-certificate-ports"],
    queryFn: ({ signal }) => adminApi.domainCertificatePorts(signal),
    enabled: !!user && canView && !writing && (draft?.source === "acme_dns" || renewViaHttp),
    retry: false,
    refetchInterval: 15000,
    refetchOnMount: "always",
    refetchOnWindowFocus: "always",
    gcTime: 0,
  })
  // 表单只在首次加载和保存成功时按服务端快照回填。后台刷新（窗口聚焦等）只更新顶部只读区，
  // 不覆盖管理员正在编辑的内容。私钥和 Token 服务端不回显，保存后回填会清空这两个输入。
  React.useEffect(() => {
    // 重进时上一个实例可能仍在保存，失效的缓存也会在首次回查期间作为 data 返回。
    if (canView && !writing && !draft && status.isSuccess && status.fetchStatus === "idle") {
      setDraft(draftFromStatus(status.data))
    }
  }, [canView, writing, draft, status.data, status.isSuccess, status.fetchStatus])
  const publishStatus = (next: DomainCertificateStatus) => {
    // 保存前发起的状态查询不能覆盖写入响应。
    void qc.cancelQueries({ queryKey: certificateQueryKey, exact: true })
    qc.setQueryData(certificateQueryKey, next)
  }
  const [mutationError, setMutationError] = React.useState<Error | null>(null)
  const refreshSettings = () => {
    void refreshAfterWrite(qc, ["admin", "settings"])
    void refreshAfterWrite(qc, ["public-settings"])
    void refreshAfterWrite(qc, ["dns-records"])
  }
  const save = useCredentialMutation({
    mutationKey: certificateQueryKey,
    onMutate: authSessionGeneration,
    mutationFn: (payload: DomainCertificatePayload) => adminApi.saveDomainCertificate(payload),
    onSuccess: (next, _, generation) => {
      if (generation !== authSessionGeneration()) return
      publishStatus(next)
      setDraft(draftFromStatus(next))
      refreshSettings()
      toast({ title: "域名证书设置已保存" })
    },
    onError: (error, _, generation) => {
      if (generation !== authSessionGeneration()) return
      setMutationError(error)
      // 写入后读取快照也可能失败。保留非敏感草稿，重新核对访问地址与证书。
      void refreshAfterWrite(qc, certificateQueryKey)
      refreshSettings()
    },
  })
  const renew = useCredentialMutation({
    mutationKey: certificateQueryKey,
    onMutate: authSessionGeneration,
    mutationFn: () => adminApi.renewDomainCertificate(),
    onSuccess: (next, _, generation) => {
      if (generation !== authSessionGeneration()) return
      publishStatus(next)
      toast({ title: "证书已续期" })
    },
    onError: (error, _, generation) => {
      if (generation !== authSessionGeneration()) return
      setMutationError(error)
      void refreshAfterWrite(qc, certificateQueryKey)
    },
  })

  if (!canView) return <StartupReady />
  if (!status.data || !draft) {
    if (status.isError && !writing) {
      return (
        <div role="alert" className="flex items-center gap-3 text-sm text-destructive">
          <StartupReady />
          {errorMessage(status.error)}
          <Button
            type="button"
            variant="outline"
            disabled={status.isFetching}
            onClick={() => void status.refetch()}
          >
            重试
          </Button>
        </div>
      )
    }
    return (
      <p role="status" className="text-sm text-muted-foreground">
        <StartupReady
          waiting={!status.isPaused && (status.isLoading || (status.isSuccess && !draft))}
        />
        加载中...
      </p>
    )
  }

  const current = status.data
  const locked = !canUpdate || writing
  const httpUnavailable = !ports.isSuccess || !ports.data.http01Available
  const renewBlocked = locked || (renewViaHttp && httpUnavailable)
  const portHint = ports.isError
    ? "HTTP-01 需使用 80 端口，暂时无法检测，请稍后重试或使用 DNS-01。"
    : !ports.data
      ? "HTTP-01 需使用 80 端口，正在检测…"
      : ports.data.http01Available
        ? "HTTP-01 验证文件可通过 80 端口访问。"
        : ports.data.reason === "port_80_required"
          ? `HTTP-01 需使用 80 端口。80 或 443 端口可能被占用，当前映射为 ${ports.data.httpPort}/${ports.data.httpsPort}，请检查端口映射或反向代理。`
          : "HTTP-01 需使用 80 端口。端口可能被占用或验证文件无法访问，请检查代理转发。"
  const needsSecret = draft.source === "manual" || draft.source === "acme_dns"
  // 已保存的 Token 属于原服务商，切换服务商后必须重新填写。
  const canReuseToken =
    current.acme.apiTokenConfigured && draft.dnsProvider === current.acme.dnsProvider
  const tokenRequired =
    draft.source === "acme_dns" && draft.challenge === "dns-01" && !canReuseToken
  const saveBlocked =
    locked ||
    (draft.source === "acme_dns" && draft.challenge === "http-01" && httpUnavailable) ||
    (needsSecret && !current.secretKeyConfigured) ||
    (tokenRequired && !draft.dnsApiToken.trim())
  const expiry = current.certificate ? formatLocalDate(current.certificate.notAfter) : "未配置"
  const lastRenewed = current.acme.lastRenewedAt
    ? formatDateTime(current.acme.lastRenewedAt) || "-"
    : "-"

  const update = (patch: Partial<CertificateDraft>) =>
    setDraft((prev) => (prev ? { ...prev, ...patch } : prev))
  const onSubmit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (saveBlocked || busy()) return
    setMutationError(null)
    const payload = buildPayload(draft)
    // 普通设置管理员只能维护证书，不能把打开表单时的旧访问地址写回。
    if (user?.role !== "admin") {
      delete payload.accessUrl
      delete payload.publicHostname
    }
    update({ certificatePem: "", privateKeyPem: "", dnsApiToken: "" })
    save.mutate(payload)
  }
  const onRenew = () => {
    if (renewBlocked || busy()) return
    setMutationError(null)
    renew.mutate()
  }

  return (
    <div className="space-y-6">
      <StartupReady />
      <Card>
        <CardHeader className="flex-row items-center justify-between space-y-0">
          <CardTitle>当前状态</CardTitle>
          {current.source === "acme_dns" && canUpdate && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={renewBlocked}
              title={renewViaHttp ? portHint : undefined}
              onClick={onRenew}
            >
              <RefreshCcw className={cn(renew.isPending && "motion-safe:animate-spin")} />
              {renew.isPending ? "续期中..." : "手动续期"}
            </Button>
          )}
        </CardHeader>
        <CardContent className="space-y-3">
          <StatusRow label="访问地址" value={current.accessUrl || "-"} />
          <StatusRow label="域名" value={current.publicHostname || "-"} />
          <StatusRow label="证书来源" value={sourceLabels[current.source] ?? "-"} />
          {current.source === "acme_dns" ? (
            <StatusRow
              label="验证方式"
              value={
                challengeOptions.find(([value]) => value === current.acme.challenge)?.[1] ??
                current.acme.challenge
              }
            />
          ) : null}
          {renewViaHttp && draft.source !== "acme_dns" && (
            <p role="status" className="text-sm text-muted-foreground">
              {portHint}
            </p>
          )}
          <StatusRow label="到期时间" value={expiry} />
          <StatusRow label="最近续期" value={lastRenewed} />
          {current.acme.lastError ? (
            <div className="rounded-lg border border-warning-border bg-warning-soft px-3 py-2 text-sm text-warning-strong">
              <p className="font-medium">最近一次续期失败</p>
              <p className="break-words">{current.acme.lastError}</p>
            </div>
          ) : null}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>证书配置</CardTitle>
        </CardHeader>
        <CardContent>
          <form className="space-y-5" onSubmit={onSubmit}>
            {mutationError ? (
              <div
                role="alert"
                className="rounded-lg border border-destructive/40 bg-destructive/10 px-3 py-2 text-sm text-destructive"
              >
                {errorMessage(mutationError)}
              </div>
            ) : null}

            <div className="grid gap-4 md:grid-cols-2">
              <div className="space-y-2">
                <Label htmlFor={`${id}-access-url`}>访问地址</Label>
                <Input
                  id={`${id}-access-url`}
                  type="url"
                  placeholder="http://203.0.113.5"
                  value={draft.accessUrl}
                  disabled={locked || user?.role !== "admin"}
                  onChange={(event) => update({ accessUrl: event.target.value })}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor={`${id}-hostname`}>域名（可选）</Label>
                <Input
                  id={`${id}-hostname`}
                  aria-describedby={`${id}-hostname-hint`}
                  placeholder="mail.example.com"
                  value={draft.publicHostname}
                  disabled={locked || user?.role !== "admin"}
                  onChange={(event) => update({ publicHostname: event.target.value })}
                />
                <p id={`${id}-hostname-hint`} className="text-xs text-muted-foreground">
                  不填域名时用 http://IP:端口 访问。
                </p>
              </div>
            </div>

            <div className="space-y-2">
              <Label htmlFor={`${id}-source`}>证书来源</Label>
              <Select
                value={draft.source}
                disabled={locked}
                onValueChange={(value) =>
                  update({
                    source: value as DomainCertificateSource,
                    certificatePem: "",
                    privateKeyPem: "",
                    dnsApiToken: "",
                  })
                }
              >
                <SelectTrigger id={`${id}-source`}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {sourceOptions.map(([value, label]) => (
                    <SelectItem key={value} value={value}>
                      {label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            {draft.source === "manual" ? (
              <div className="space-y-4">
                <div className="space-y-2">
                  <Label htmlFor={`${id}-cert-pem`}>证书链 PEM（叶子证书在前）</Label>
                  <Textarea
                    id={`${id}-cert-pem`}
                    required
                    spellCheck={false}
                    className="min-h-40 font-mono text-xs"
                    placeholder="-----BEGIN CERTIFICATE-----"
                    value={draft.certificatePem}
                    disabled={locked}
                    onChange={(event) => update({ certificatePem: event.target.value })}
                  />
                </div>
                <div className="space-y-2">
                  <Label htmlFor={`${id}-key-pem`}>私钥 PEM（保存时需重新粘贴）</Label>
                  <Textarea
                    id={`${id}-key-pem`}
                    required
                    autoComplete="off"
                    spellCheck={false}
                    className="min-h-40 font-mono text-xs"
                    placeholder="-----BEGIN PRIVATE KEY-----"
                    value={draft.privateKeyPem}
                    disabled={locked}
                    onChange={(event) => update({ privateKeyPem: event.target.value })}
                  />
                </div>
              </div>
            ) : null}

            {draft.source === "acme_dns" ? (
              <div className="grid gap-4 md:grid-cols-2">
                <div className="space-y-2 md:col-span-2">
                  <Label htmlFor={`${id}-challenge`}>验证方式</Label>
                  <Select
                    value={draft.challenge}
                    disabled={locked}
                    onValueChange={(value) =>
                      update({ challenge: value as DomainACMEChallenge, dnsApiToken: "" })
                    }
                  >
                    <SelectTrigger
                      id={`${id}-challenge`}
                      aria-describedby={`${id}-ports`}
                      title={portHint}
                    >
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {challengeOptions.map(([value, label]) => (
                        <SelectItem
                          key={value}
                          value={value}
                          disabled={value === "http-01" && httpUnavailable}
                          title={value === "http-01" ? portHint : undefined}
                          className="data-[disabled]:pointer-events-auto data-[disabled]:cursor-not-allowed"
                        >
                          {value === "http-01" && httpUnavailable
                            ? "HTTP-01 文件验证（需使用 80 端口）"
                            : label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  <div className="flex flex-wrap items-center gap-2">
                    <p
                      role="status"
                      id={`${id}-ports`}
                      className={cn(
                        "flex-1 text-xs",
                        httpUnavailable
                          ? "text-warning-strong dark:text-warning"
                          : "text-muted-foreground"
                      )}
                    >
                      {portHint}
                    </p>
                    {httpUnavailable && (
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        disabled={writing || ports.isFetching}
                        onClick={() => void ports.refetch()}
                      >
                        重新检测
                      </Button>
                    )}
                  </div>
                  <p className="text-xs text-muted-foreground">
                    {draft.challenge === "http-01"
                      ? "需要域名的 A 记录指向本机，且 80 端口从公网可达；签发和续期时会访问 /.well-known/acme-challenge/。"
                      : "在 DNS 服务商侧自动写入 _acme-challenge 记录，适合没有公网 80 端口或需要通配符的场景。"}
                  </p>
                </div>
                <div className="space-y-2">
                  <Label htmlFor={`${id}-acme-domain`}>证书域名（必填）</Label>
                  <Input
                    id={`${id}-acme-domain`}
                    required
                    placeholder="mail.example.com"
                    value={draft.domain}
                    disabled={locked}
                    onChange={(event) => update({ domain: event.target.value })}
                  />
                </div>
                <div className="space-y-2">
                  <Label htmlFor={`${id}-acme-email`}>ACME 注册邮箱（必填）</Label>
                  <Input
                    id={`${id}-acme-email`}
                    type="email"
                    required
                    value={draft.acmeEmail}
                    disabled={locked}
                    onChange={(event) => update({ acmeEmail: event.target.value })}
                  />
                </div>
                {draft.challenge === "dns-01" ? (
                  <>
                    <div className="space-y-2">
                      <Label htmlFor={`${id}-dns-provider`}>DNS 服务商</Label>
                      <Select
                        value={draft.dnsProvider}
                        disabled={locked}
                        onValueChange={(value) =>
                          update({ dnsProvider: value as DomainDNSProvider, dnsApiToken: "" })
                        }
                      >
                        <SelectTrigger id={`${id}-dns-provider`}>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {dnsProviderOptions.map(([value, label]) => (
                            <SelectItem key={value} value={value}>
                              {label}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                    <div className="space-y-2">
                      <Label htmlFor={`${id}-token`}>
                        {canReuseToken ? "API Token（留空则保持不变）" : "API Token（必填）"}
                      </Label>
                      <Input
                        id={`${id}-token`}
                        type="password"
                        required={tokenRequired}
                        autoComplete="off"
                        placeholder={
                          canReuseToken
                            ? current.acme.apiTokenHint || "已配置"
                            : dnsTokenFormats[draft.dnsProvider]
                        }
                        value={draft.dnsApiToken}
                        disabled={locked}
                        onChange={(event) => update({ dnsApiToken: event.target.value })}
                      />
                    </div>
                  </>
                ) : null}
                <div className="flex items-center justify-between gap-3 rounded-lg border border-border/70 px-3 py-2 md:col-span-2">
                  <Label htmlFor={`${id}-auto-renew`}>到期前 30 天自动续期</Label>
                  <Switch
                    id={`${id}-auto-renew`}
                    checked={draft.autoRenew}
                    disabled={locked}
                    onCheckedChange={(checked) => update({ autoRenew: checked })}
                  />
                </div>
              </div>
            ) : null}

            {!current.secretKeyConfigured ? (
              <p className="rounded-lg border border-warning-border bg-warning-soft px-3 py-2 text-sm text-warning-strong">
                服务端未配置 BLUE_MAIL_NOTIFICATION_SECRET_KEY，无法保存证书私钥与 DNS Token
              </p>
            ) : null}

            {canUpdate ? (
              <div className="flex justify-end">
                <Button type="submit" disabled={saveBlocked}>
                  {save.isPending ? "保存中..." : "保存设置"}
                </Button>
              </div>
            ) : null}
          </form>
        </CardContent>
      </Card>
    </div>
  )
}
