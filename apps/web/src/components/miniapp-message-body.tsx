import { useMemo } from "react"
import { Paperclip, PenLine } from "lucide-react"
import type { MailMessage } from "@/lib/api"
import { isPlausibleRecipient, storedRecipientInput } from "@/lib/compose-address"
import { uiText } from "@/lib/language"
import {
  attachmentHref,
  extractAddress,
  inlineImageSources,
  indexMailAttachments,
  readerAddressInput,
} from "@/lib/mail-format"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { Button } from "@/components/ui/button"

// Reply-To 是未经解析的头。普通回复只取首选地址，已发送邮件保留原 To 列表。
// 不能无损回填时留空，避免分隔符改变收件人或把一项展开成多项。
function replyTarget(message: MailMessage, sent: boolean) {
  if (!sent) return readerAddressInput([extractAddress(message.replyTo?.trim() || message.from)])
  if (!message.to?.length || !message.to.every(isPlausibleRecipient)) return undefined
  return storedRecipientInput(message.to)
}

export default function MiniAppMessageBody({
  message,
  sent,
  onReply,
}: {
  message: MailMessage
  sent: boolean
  onReply?: (to?: string) => void
}) {
  const { files, invalidCount } = useMemo(
    () => indexMailAttachments(message, message.attachments ?? []),
    [message]
  )
  const cidImages = useMemo(() => inlineImageSources(message), [message])
  return (
    <>
      <div className="min-w-0 bg-card p-2 sm:p-3">
        <MailHtmlFrame
          bodyHtml={message.bodyHtml}
          bodyText={message.bodyText}
          cidImages={cidImages}
          minHeight={160}
          findQuery=""
        />
      </div>
      {files.length || invalidCount ? (
        <div className="space-y-2 border-t border-border/70 bg-muted/30 p-3">
          <h3 className="text-sm font-medium text-muted-foreground">
            {uiText("附件")} · {files.length}
          </h3>
          {invalidCount > 0 && (
            <p role="status" className="text-sm text-warning-strong">
              {uiText("部分附件信息异常，无法下载")}
            </p>
          )}
          {files.map((item) => (
            // 复用主站附件下载接口（服务端授权），Mini App 内只提供下载。
            <Button
              asChild
              key={item.id}
              variant="ghost"
              size="sm"
              className="h-auto min-h-11 w-full justify-start gap-2 whitespace-normal border-border/80 bg-card px-3 py-2 text-left text-sm font-normal hover:border-brand/30 hover:bg-brand-soft/50"
            >
              <a href={attachmentHref(message, item.id)} download={item.filename}>
                <Paperclip className="size-4 shrink-0 text-brand-strong" />
                <span className="min-w-0 wrap-anywhere leading-5">{item.filename}</span>
              </a>
            </Button>
          ))}
        </div>
      ) : null}
      {onReply && (
        <div className="border-t border-border/70 p-3 pb-[calc(0.75rem+max(env(safe-area-inset-bottom),var(--tg-safe-area-inset-bottom,0px)))]">
          <Button
            type="button"
            className="h-11 w-full bg-brand-strong text-base font-semibold text-background hover:bg-brand-strong/90 active:bg-brand-strong/90"
            onClick={() => onReply(replyTarget(message, sent))}
          >
            <PenLine className="size-4" /> {uiText("回复")}
          </Button>
        </div>
      )}
    </>
  )
}
