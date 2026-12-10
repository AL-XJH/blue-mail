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
export function UserAvatar({
  src,
  name,
  className,
  fallbackClassName,
  fallbackText = "?",
  imageClassName,
}: UserAvatarProps) {
  const [failedSrc, setFailedSrc] = React.useState<string | null>(null)
  const failed = Boolean(src) && failedSrc === src
  const showFallback = !src || failed
  // 名称为空时使用中性占位符，避免写死中文。
  const initial = Array.from(name.trim())[0]?.toUpperCase() || fallbackText

  return (
    <Avatar
      className={cn(
        "bg-muted transition-colors duration-200",
        showFallback && "text-foreground",
        className
      )}
    >
      {src && !failed ? (
        <AvatarImage
          src={src}
          alt={name}
          className={cn("transition-opacity duration-200", imageClassName)}
          onLoadingStatusChange={(status) => {
            if (status === "error") setFailedSrc(src)
          }}
        />
      ) : null}
      {showFallback ? (
        <AvatarFallback className={cn("bg-transparent", fallbackClassName)}>
          {initial}
        </AvatarFallback>
      ) : null}
    </Avatar>
  )
}
