import { useMemo } from "react"
import { Paperclip, PenLine } from "lucide-react"
import type { MailMessage } from "@/lib/api"
import { isPlausibleRecipient, storedRecipientInput } from "@/lib/compose-address"
import { uiText } from "@/lib/language"
import {
  attachmentHref,
  extractAddress,
  inlineImageSources,
  readerAddressInput,
} from "@/lib/mail-format"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { Button } from "@/components/ui/button"

// Reply-To 是未经解析的头。普通回复只取首选地址，已发送邮件保留原 To 列表。
// 不能无损回填时留空，避免分隔符改变收件人或把一项展开成多项。
function replyTarget(message: MailMessage, sent: boolean) {
  if (!sent) return readerAddressInput([extractAddress(message.replyTo?.trim() || message.from)])
  if (!message.to.every(isPlausibleRecipient)) return undefined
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
  const cidImages = useMemo(() => inlineImageSources(message), [message])
  return (
    <>
      <div className="bg-card px-2 py-2">
        <MailHtmlFrame
          bodyHtml={message.bodyHtml}
          bodyText={message.bodyText}
          cidImages={cidImages}
          minHeight={160}
        />
      </div>
      {message.attachments?.length ? (
        <div className="space-y-2 border-t border-border/70 bg-muted/30 p-3">
          {message.attachments.map((item) => (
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
        <div className="border-t border-border/70 p-3">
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
