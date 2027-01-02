import * as React from "react"

import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar"
import { cn } from "@/lib/utils"

type UserAvatarProps = {
  src?: string | null
  name: string
  className?: string
  fallbackClassName?: string
  fallbackText?: string
  imageClassName?: string
}

/**
 * Avatar with no letter flash while the remote image is still loading.
 * The fallback initial is only rendered when there is no image or it failed.
 */
export const UserAvatar = React.memo(function UserAvatar(props: UserAvatarProps) {
  // 图片来源改变时同时重置加载状态与失败记录，移除再上传同一地址也能重试。
  return <AvatarContent key={props.src} {...props} />
})

function AvatarContent({
  src,
  name,
  className,
  fallbackClassName,
  fallbackText = "?",
  imageClassName,
}: UserAvatarProps) {
  const [failed, setFailed] = React.useState(false)
  const lastRetry = React.useRef<number | null>(null)
  React.useEffect(() => {
    if (!src || !failed) return
    const retry = () => {
      const now = performance.now()
      if (lastRetry.current !== null && now - lastRetry.current < 30_000) return
      lastRetry.current = now
      setFailed(false)
    }
    window.addEventListener("online", retry)
    return () => window.removeEventListener("online", retry)
  }, [src, failed])
  const showFallback = !src || failed
  // 有图片时不解析名称。回退时按码点读取首字，避免拆开代理对。
  const first = showFallback ? name.trimStart().codePointAt(0) : undefined

  return (
    <Avatar
      className={cn(
        "bg-muted transition-colors after:pointer-events-none after:absolute after:inset-0 after:rounded-[inherit] after:border after:border-foreground/10",
        showFallback && "bg-brand-soft font-semibold text-brand-strong",
        className
      )}
    >
      {src && !failed ? (
        <AvatarImage
          src={src}
          alt={name}
          className={cn(
            "object-cover ui-motion motion-safe:animate-in motion-safe:fade-in-0",
            imageClassName
          )}
          onLoadingStatusChange={(status) => {
            if (status === "error") setFailed(true)
          }}
        />
      ) : null}
      {showFallback ? (
        <AvatarFallback className={cn("bg-transparent", fallbackClassName)}>
          {first === undefined ? fallbackText : String.fromCodePoint(first).toUpperCase()}
        </AvatarFallback>
      ) : null}
    </Avatar>
  )
}
