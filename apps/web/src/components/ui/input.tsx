import * as React from "react"

import { cn } from "@/lib/utils"

// 注册页同时使用这两种原生控件，共用样式和分块，避免单独加载选择框。
const controlClass =
  "h-9 w-full ui-field rounded-lg border bg-background/60 px-3 py-1 text-base shadow-[var(--control-shadow)] transition-[border-color,box-shadow,background-color] duration-200 disabled:cursor-not-allowed disabled:opacity-50 md:text-sm"

const Input = React.forwardRef<HTMLInputElement, React.ComponentProps<"input">>(
  ({ className, type, ...props }, ref) => (
    <input
      type={type}
      className={cn(
        controlClass,
        "flex file:border-0 file:bg-transparent file:text-sm file:font-medium file:text-foreground placeholder:text-muted-foreground",
        className
      )}
      ref={ref}
      {...props}
    />
  )
)
Input.displayName = "Input"

const NativeSelect = React.forwardRef<HTMLSelectElement, React.ComponentProps<"select">>(
  ({ className, ...props }, ref) => (
    <select
      ref={ref}
      className={cn(controlClass, "min-w-0 truncate [&>option]:bg-background", className)}
      {...props}
    />
  )
)
NativeSelect.displayName = "NativeSelect"

export { Input, NativeSelect }
