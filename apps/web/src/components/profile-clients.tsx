import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Copy } from "lucide-react"
import type { Mailbox } from "@/lib/api"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { DirectorySelect } from "@/components/ui/directory-select"
import { Separator } from "@/components/ui/separator"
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
      <CardHeader>
        <CardTitle>{uiText("第三方客户端")}</CardTitle>
        <p className="text-sm text-muted-foreground">
          {uiText("在 Thunderbird、Apple Mail 或手机邮件客户端中手动添加邮箱时，请使用以下配置。")}
        </p>
      </CardHeader>
      <CardContent className="space-y-5">
        {failed ? (
          <div role="alert" className="flex items-center justify-between gap-2 text-sm">
            {uiText("无法加载客户端配置")}
            <Button type="button" variant="outline" size="sm" disabled={retrying} onClick={onRetry}>
              {uiText("重试")}
            </Button>
          </div>
        ) : loading ? (
          <p role="status" className="text-sm text-muted-foreground">
            {uiText("正在加载客户端配置...")}
          </p>
        ) : !selected ? (
          <EmptyState text={uiText("暂无邮箱账号，创建邮箱后可查看客户端配置")} />
        ) : !server ? (
          <EmptyState text={uiText("服务端尚未配置客户端连接域名，暂时无法显示客户端配置。")} />
        ) : (
          <>
            <div className="flex flex-col gap-3 sm:flex-row sm:items-end">
              <div className="min-w-0 flex-1">
                <Field label={uiText("选择邮箱")}>
                  <DirectorySelect
                    id={mailboxSelectId}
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
            <div className="space-y-3 rounded-lg bg-muted p-4">
              <ClientConfigRow label={uiText("服务器")} value={server} onCopy={onCopy} />
              <ClientConfigRow label={uiText("用户名")} value={selected.address} onCopy={onCopy} />
              {groups.map(({ title, rows }) => (
                <React.Fragment key={title}>
                  <Separator />
                  <p className="text-sm font-medium">{title}</p>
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
                <p className="text-sm text-muted-foreground">
                  {uiText("当前账号没有发信权限，无法使用 SMTP。")}
                </p>
              )}
            </div>
            <p className="text-sm text-muted-foreground">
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
    <div className="grid items-center gap-1 text-sm sm:grid-cols-[100px_minmax(0,1fr)]">
      <div className="text-muted-foreground">{label}</div>
      <div className="flex min-w-0 items-center justify-between gap-2">
        <code className="min-w-0 select-all wrap-anywhere text-xs">{value}</code>
        <div className="flex shrink-0 items-center gap-1">
          {security && (
            <span className="text-xs font-medium text-success-strong dark:text-success">
              {security}
            </span>
          )}
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-7"
            aria-label={uiText("复制{0} {1}", [label, security ?? ""]).trim()}
            onClick={() => onCopy(value)}
          >
            <Copy className="h-4 w-4" />
          </Button>
        </div>
      </div>
    </div>
  )
}
