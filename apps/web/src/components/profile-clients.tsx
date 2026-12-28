import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { CircleAlert, Copy } from "lucide-react"
import type { Mailbox } from "@/lib/api"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { DirectorySelect } from "@/components/ui/directory-select"
import { Skeleton } from "@/components/ui/skeleton"
import { Field, EmptyState } from "@/components/profile-fields"

const incoming = [
  { protocol: "IMAP", port: 993, security: "SSL/TLS" },
  { protocol: "POP3", port: 995, security: "SSL/TLS" },
]
const outgoing = [
  { protocol: "SMTP", port: 465, security: "SSL/TLS" },
  { protocol: "SMTP", port: 587, security: "STARTTLS" },
]

export default function ClientSettingsSection({
  mailboxes,
  selectedMailboxId,
  hostname,
  canSend,
  loading,
  failed,
  retrying,
  onRetry,
  onSelectMailbox,
  onCopy,
}: {
  mailboxes: Mailbox[]
  selectedMailboxId: string
  hostname?: string
  canSend: boolean
  loading: boolean
  failed: boolean
  retrying: boolean
  onRetry: () => void
  onSelectMailbox: (id: string) => void
  onCopy: (text: string) => void
}) {
  useUiLanguage()
  const mailboxSelectId = React.useId()
  const selected = mailboxes.find((item) => item.id === selectedMailboxId) || mailboxes[0]
  // 未配置时不猜测主机名。显示和复制共用一份清单，密码只由用户在客户端内填写。
  const server = (hostname || "").trim()
  const groups = [{ title: uiText("收信方式任选一种"), rows: incoming }]
  if (canSend) groups.push({ title: uiText("发信方式任选一种，需开启身份验证"), rows: outgoing })
  function copySettings() {
    if (!selected || !server || failed) return
    onCopy(
      [
        uiText("用户名 {0}", [selected.address]),
        uiText("服务器 {0}", [server]),
        ...groups.flatMap(({ rows }) =>
          rows.map(({ protocol, port, security }) => [protocol, port, security].join(" · "))
        ),
      ].join("\n")
    )
  }

  return (
    <Card>
      <CardHeader className="p-4 sm:p-6">
        <CardTitle>{uiText("第三方客户端")}</CardTitle>
        <p className="text-sm leading-relaxed text-muted-foreground">
          {uiText("在 Thunderbird、Apple Mail 或手机邮件客户端中手动添加邮箱时，请使用以下配置。")}
        </p>
      </CardHeader>
      <CardContent className="@container space-y-4 px-4 pb-4 sm:px-6 sm:pb-6">
        {failed ? (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-destructive/30 bg-destructive/5 p-3 text-sm"
          >
            <span className="flex items-center gap-2 text-destructive dark:text-rose-300">
              <CircleAlert aria-hidden="true" className="size-4 shrink-0" />
              {uiText("无法加载客户端配置")}
            </span>
            <Button type="button" variant="outline" size="sm" disabled={retrying} onClick={onRetry}>
              {uiText("重试")}
            </Button>
          </div>
        ) : loading ? (
          <div role="status" aria-busy="true" className="space-y-4">
            <span className="sr-only">{uiText("正在加载客户端配置...")}</span>
            <div aria-hidden="true" className="grid gap-3 @xl:grid-cols-[1fr_12rem] @xl:items-end">
              <div className="space-y-2">
                <Skeleton className="h-4 w-16" />
                <Skeleton className="h-9" />
              </div>
              <Skeleton className="h-9" />
            </div>
            <div aria-hidden="true" className="divide-y rounded-lg border">
              {["w-2/3", "w-1/2", "w-3/5", "w-2/3"].map((width, index) => (
                <div key={index} className="flex items-center gap-3 px-3 py-4">
                  <Skeleton className="h-4 w-12" />
                  <Skeleton className={"h-4 " + width} />
                  <Skeleton className="ml-auto size-6 shrink-0" />
                </div>
              ))}
            </div>
          </div>
        ) : !selected ? (
          <EmptyState text={uiText("暂无邮箱账号，创建邮箱后可查看客户端配置")} />
        ) : !server ? (
          <EmptyState text={uiText("服务端尚未配置客户端连接域名，暂时无法显示客户端配置。")} />
        ) : (
          <>
            <div className="flex flex-col gap-3 @xl:flex-row @xl:items-end">
              <div className="min-w-0 flex-1">
                <Field label={uiText("选择邮箱")}>
                  <DirectorySelect
                    id={mailboxSelectId}
                    triggerClassName="gap-2 [&>span]:truncate [&>svg]:shrink-0"
                    value={selected.id}
                    items={mailboxes}
                    itemLabel={(mailbox) => mailbox.address}
                    onValueChange={onSelectMailbox}
                  />
                </Field>
              </div>
              <Button type="button" variant="outline" onClick={copySettings}>
                <Copy />
                {uiText("复制配置（不含密码）")}
              </Button>
            </div>
            <div className="divide-y divide-border/80 rounded-lg border border-border/80">
              <ClientConfigRow label={uiText("服务器")} value={server} onCopy={onCopy} />
              <ClientConfigRow label={uiText("用户名")} value={selected.address} onCopy={onCopy} />
              {groups.map(({ title, rows }) => (
                <React.Fragment key={title}>
                  <p className="bg-muted/60 px-3 py-2.5 text-sm font-medium leading-relaxed @xl:px-4">
                    {title}
                  </p>
                  {rows.map(({ protocol, port, security }) => (
                    <ClientConfigRow
                      key={port}
                      label={protocol}
                      value={server + ":" + port}
                      security={security}
                      onCopy={onCopy}
                    />
                  ))}
                </React.Fragment>
              ))}
              {!canSend && (
                <p className="px-3 py-3 text-sm leading-relaxed text-muted-foreground @xl:px-4">
                  {uiText("当前账号没有发信权限，无法使用 SMTP。")}
                </p>
              )}
            </div>
            <p className="text-sm leading-relaxed text-muted-foreground">
              {uiText("请使用完整邮箱地址和该邮箱的登录密码。端口为默认值，如有调整请联系管理员。")}
            </p>
          </>
        )}
      </CardContent>
    </Card>
  )
}

function ClientConfigRow({
  label,
  value,
  security,
  onCopy,
}: {
  label: string
  value: string
  security?: string
  onCopy: (text: string) => void
}) {
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-3 py-2.5 @xl:grid-cols-[4.5rem_minmax(0,1fr)_auto] @xl:px-4 @xl:py-2">
      <div className="text-sm font-medium text-muted-foreground">{label}</div>
      <code className="col-span-full row-start-2 min-w-0 select-all wrap-anywhere text-[13px] leading-5 @xl:col-span-1 @xl:col-start-2 @xl:row-start-1">
        {value}
      </code>
      <div className="flex items-center gap-2">
        {security && (
          <Badge
            variant="success"
            className="justify-center px-2 tabular-nums dark:text-success-strong"
          >
            {security}
          </Badge>
        )}
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="text-muted-foreground hover:bg-brand-soft hover:text-brand-strong @xl:size-8"
          aria-label={uiText("复制{0} {1}", [label, security ?? ""]).trim()}
          onClick={() => onCopy(value)}
        >
          <Copy className="h-4 w-4" />
        </Button>
      </div>
    </div>
  )
}
