import * as React from "react"

import { cn } from "@/lib/utils"

const NativeSelect = React.forwardRef<HTMLSelectElement, React.ComponentProps<"select">>(
  ({ className, ...props }, ref) => (
    <select
      ref={ref}
      className={cn(
        "h-9 w-full min-w-0 truncate rounded-lg border border-input bg-background/60 px-3 py-1 text-base shadow-[var(--control-shadow)] transition-[border-color,box-shadow,background-color] duration-200 hover:border-input/80 focus-visible:border-brand/50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-brand/20 disabled:cursor-not-allowed disabled:opacity-50 md:text-sm [&>option]:bg-background",
        className
      )}
      {...props}
    />
  )
)
NativeSelect.displayName = "NativeSelect"

export { NativeSelect }
