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
// 图片错误也可能只是暂时离线。短期合并失败请求，限制常驻内存中的发件人数量。
const failedAvatarSrcs = new Map<string, number>()
const FAILURE_TTL = 5 * 60_000
const FAILURE_LIMIT = 256

function recentlyFailed(failedAt: number | undefined) {
  if (failedAt === undefined) return false
  const age = Date.now() - failedAt
  return age >= 0 && age < FAILURE_TTL
}

function rememberFailure(src: string) {
  failedAvatarSrcs.delete(src)
  const failedAt = Date.now()
  failedAvatarSrcs.set(src, failedAt)
  if (failedAvatarSrcs.size > FAILURE_LIMIT) {
    const oldest = failedAvatarSrcs.keys().next().value
    if (oldest !== undefined) failedAvatarSrcs.delete(oldest)
  }
  return failedAt
}

export function SenderAvatar(props: SenderAvatarProps) {
  const { name, address } = props
  const [showSenderAvatars] = useShowSenderAvatars()

  if (!showSenderAvatars) return null

  const mailbox = extractAddress(address)
  const separator = mailbox.lastIndexOf("@")
  const domain =
    separator > 0
      ? mailbox
          .slice(separator + 1)
          .trim()
          .toLowerCase()
      : ""
  let src = ""
  if (domain) {
    const params = new URLSearchParams({ domain })
    if (name?.trim()) params.set("name", name.trim())
    src = `/api/mail/sender-avatar?${params.toString()}`
  }
  return <SenderAvatarContent key={src} src={src} {...props} />
}

function SenderAvatarContent({
  src,
  name,
  address,
  size = 28,
  className,
}: SenderAvatarProps & { src: string }) {
  // 只在挂载时复用同源图片的失败记录。另一个列表项失败不能撤下已加载的图片，
  // 也不能中断本行尚未完成的请求。更换来源由 key 重置本行状态。
  const [failedAt, setFailedAt] = React.useState(() => failedAvatarSrcs.get(src))
  if (src && !recentlyFailed(failedAt)) {
    return (
      <img
        src={src}
        alt=""
        width={size}
        height={size}
        loading="lazy"
        decoding="async"
        referrerPolicy="no-referrer"
        onLoad={() => {
          failedAvatarSrcs.delete(src)
          setFailedAt(undefined)
        }}
        onError={() => setFailedAt(rememberFailure(src))}
        className={cn(
          "shrink-0 rounded-md border border-foreground/10 bg-card object-contain",
          className
        )}
        style={{ width: size, height: size }}
      />
    )
  }

  return (
    <span
      aria-hidden="true"
      className={cn(
        "flex shrink-0 items-center justify-center rounded-md border border-brand/20 bg-brand-soft font-semibold leading-none text-brand-strong",
        size >= 40 ? "text-sm" : "text-xs",
        className
      )}
      style={{ width: size, height: size }}
    >
      {accountInitial(name || "", address)}
    </span>
  )
}
