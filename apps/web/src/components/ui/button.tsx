import * as React from "react"
import { Slot } from "@radix-ui/react-slot"
import { cva, type VariantProps } from "class-variance-authority"

import { cn } from "@/lib/utils"

const buttonVariants = cva(
  "ui-button inline-flex items-center justify-center gap-2 whitespace-nowrap rounded-lg text-sm font-medium transition-[color,background-color,border-color,box-shadow,translate,scale] focus-visible:outline-hidden focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background disabled:pointer-events-none disabled:opacity-50 disabled:active:translate-y-0 disabled:active:scale-100 motion-safe:active:translate-y-px motion-safe:active:scale-[0.99] active:shadow-none [&_svg]:pointer-events-none [&_svg]:size-4 [&_svg]:shrink-0",
  {
    variants: {
      variant: {
        default:
          "border border-transparent bg-[hsl(var(--button-ink))] text-[hsl(var(--button-ink-foreground))] shadow-[var(--button-ink-shadow)] hover:bg-[hsl(var(--button-ink-hover))] hover:shadow-[var(--button-ink-shadow-hover)] active:bg-[hsl(var(--button-ink-active))]",
        destructive:
          "border border-transparent bg-destructive text-destructive-foreground shadow-none hover:bg-[hsl(var(--destructive-hover))] hover:shadow-none active:bg-[hsl(var(--destructive-active))]",
        outline:
          "border border-input bg-card text-foreground shadow-[var(--control-shadow)] hover:border-brand/30 hover:bg-accent/70 hover:text-accent-foreground hover:shadow-[var(--control-shadow-hover)] active:border-brand/40 active:bg-accent",
        secondary:
          "border border-transparent bg-secondary text-secondary-foreground shadow-[var(--control-shadow)] hover:bg-secondary/75 hover:shadow-[var(--control-shadow-hover)] active:bg-secondary",
        ghost:
          "border border-transparent hover:bg-accent/80 hover:text-accent-foreground active:bg-accent",
        link: "text-brand-strong underline-offset-4 hover:underline motion-safe:active:translate-y-0 motion-safe:active:scale-100",
      },
      size: {
        default: "h-9 px-4 py-2",
        sm: "h-8 gap-1.5 px-3 text-xs",
        lg: "h-10 px-8",
        icon: "size-9 shrink-0",
      },
    },
    compoundVariants: [
      {
        variant: "ghost",
        size: "icon",
        className:
          "text-icon-muted hover:text-icon-hover focus-visible:text-icon-hover aria-pressed:text-icon-selected data-[state=open]:text-icon-selected",
      },
      // 列表与工具栏保留轻量的危险图标，带文字的删除与确认仍使用实心底色。
      {
        variant: "destructive",
        size: "icon",
        className:
          "bg-transparent text-destructive hover:bg-destructive/10 active:bg-destructive/20",
      },
    ],
    defaultVariants: {
      variant: "default",
      size: "default",
    },
  }
)

interface ButtonProps
  extends React.ButtonHTMLAttributes<HTMLButtonElement>, VariantProps<typeof buttonVariants> {
  asChild?: boolean
}

// 图标工具按钮的类名组合重复度高，保留少量最近使用的最终样式。
const ghostIconClassCache = new Map<string, string>()

function resolveButtonClassName({
  variant,
  size,
  className,
}: Pick<ButtonProps, "variant" | "size" | "className">) {
  if (
    variant !== "ghost" ||
    size !== "icon" ||
    typeof className !== "string" ||
    className.length > 256
  )
    return cn(buttonVariants({ variant, size, className }))
  const cached = ghostIconClassCache.get(className)
  if (cached !== undefined) {
    ghostIconClassCache.delete(className)
    ghostIconClassCache.set(className, cached)
    return cached
  }
  const resolved = cn(buttonVariants({ variant, size, className }))
  ghostIconClassCache.set(className, resolved)
  if (ghostIconClassCache.size > 8) {
    const oldest = ghostIconClassCache.keys().next().value
    if (oldest !== undefined) ghostIconClassCache.delete(oldest)
  }
  return resolved
}

const Button = React.forwardRef<HTMLButtonElement, ButtonProps>(
  ({ className, variant, size, asChild = false, ...props }, ref) => {
    const Comp = asChild ? Slot : "button"
    return (
      <Comp className={resolveButtonClassName({ variant, size, className })} ref={ref} {...props} />
    )
  }
)
Button.displayName = "Button"

export { Button }
