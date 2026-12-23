import * as React from "react"

import { accountInitial, extractAddress } from "@/lib/mail-format"
import { useShowSenderAvatars } from "@/lib/sender-avatars"
import { cn } from "@/lib/utils"

type SenderAvatarProps = {
  name?: string
  address?: string
  size?: 28 | 40
  className?: string
}

/**
 * Same-origin brand mark for the sender. The API resolves the domain/name from
 * a local mapping table and returns a local file; no third-party image request
 * is made by the browser. Unknown senders keep the existing initial avatar.
 */
// 跨组件、跨邮件记住已失败的头像地址：未知发件人只请求一次，不在每行/每封信重复 404。
const failedAvatarSrcs = new Set<string>()

export function SenderAvatar({ name, address, size = 28, className }: SenderAvatarProps) {
  const [showSenderAvatars] = useShowSenderAvatars()
  // 失败状态绑定到具体头像地址，换发件人时首帧就能直接渲染新图，不必等 effect 复位。
  const [failedSrc, setFailedSrc] = React.useState<string | null>(null)
  const domain = extractAddress(address).split("@")[1]?.trim().toLowerCase() || ""

  if (!showSenderAvatars) return null

  if (domain) {
    const params = new URLSearchParams({ domain })
    if (name?.trim()) params.set("name", name.trim())
    const src = `/api/mail/sender-avatar?${params.toString()}`
    if (src !== failedSrc && !failedAvatarSrcs.has(src)) {
      return (
        <img
          src={src}
          alt=""
          width={size}
          height={size}
          loading="lazy"
          decoding="async"
          referrerPolicy="no-referrer"
          onError={() => {
            failedAvatarSrcs.add(src)
            setFailedSrc(src)
          }}
          className={cn(
            "shrink-0 rounded-[4px] bg-background object-contain ring-1 ring-inset ring-border/50",
            className
          )}
          style={{ width: size, height: size }}
        />
      )
    }
  }

  return (
    <span
      aria-hidden="true"
      className={cn(
        "flex shrink-0 items-center justify-center rounded-full bg-brand-soft font-semibold text-brand-strong ring-1 ring-inset ring-brand/20",
        size >= 40 ? "text-sm" : "text-xs",
        className
      )}
      style={{ width: size, height: size }}
    >
      {accountInitial(name || "", address)}
    </span>
  )
}
