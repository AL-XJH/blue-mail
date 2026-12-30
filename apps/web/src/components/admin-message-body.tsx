import * as React from "react"
import type { MailMessage } from "@/lib/api"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { inlineImageSources } from "@/lib/mail-inline-images"

export default function AdminMessageBody({
  message,
  canDownload,
}: {
  message: MailMessage
  canDownload: boolean
}) {
  const cidImages = React.useMemo(
    () =>
      canDownload
        ? inlineImageSources(
            message,
            (attachment) => `/api/admin/attachments/${encodeURIComponent(attachment.id)}?inline=1`
          )
        : {},
    [message, canDownload]
  )

  return (
    <MailHtmlFrame
      bodyHtml={message.bodyHtml}
      bodyText={message.bodyText || message.snippet}
      cidImages={cidImages}
    />
  )
}
