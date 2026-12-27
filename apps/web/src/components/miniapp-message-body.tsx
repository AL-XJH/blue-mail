import { useMemo } from "react"
import { Paperclip } from "lucide-react"
import type { MailMessage } from "@/lib/api"
import { attachmentHref, inlineImageSources } from "@/lib/mail-format"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { Button } from "@/components/ui/button"

export default function MiniAppMessageBody({ message }: { message: MailMessage }) {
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
        <div className="space-y-1 border-t border-border/60 px-3 py-2.5">
          {message.attachments.map((item) => (
            // 复用主站附件下载接口（服务端授权），Mini App 内只提供下载。
            <Button
              asChild
              key={item.id}
              variant="ghost"
              size="sm"
              className="h-auto w-full justify-start gap-1.5 px-2 py-1.5 text-xs font-normal text-muted-foreground"
            >
              <a href={attachmentHref(message, item.id)} download={item.filename}>
                <Paperclip className="size-3 shrink-0" />
                <span className="truncate">{item.filename}</span>
              </a>
            </Button>
          ))}
        </div>
      ) : null}
    </>
  )
}
