import { UiLabel } from "@/lib/language"
import * as React from "react"
import * as DialogPrimitive from "@radix-ui/react-dialog"
import { X } from "lucide-react"

import { Button } from "@/components/ui/button"
import { cn, isComposing } from "@/lib/utils"

const Dialog = DialogPrimitive.Root

const DialogTrigger = DialogPrimitive.Trigger

const DialogPortal = DialogPrimitive.Portal

const DialogOverlay = React.forwardRef<
  React.ElementRef<typeof DialogPrimitive.Overlay>,
  React.ComponentPropsWithoutRef<typeof DialogPrimitive.Overlay>
>(({ className, ...props }, ref) => (
  <DialogPrimitive.Overlay
    ref={ref}
    className={cn(
      "fixed inset-0 z-50 bg-foreground/40 backdrop-blur-[3px] dark:bg-black/55 ui-motion data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0",
      className
    )}
    {...props}
  />
))
DialogOverlay.displayName = DialogPrimitive.Overlay.displayName

const DialogContent = React.forwardRef<
  React.ElementRef<typeof DialogPrimitive.Content>,
  React.ComponentPropsWithoutRef<typeof DialogPrimitive.Content> & {
    closeLabel?: string
    closeDisabled?: boolean
  }
>(
  (
    {
      className,
      children,
      closeLabel = "关闭",
      closeDisabled = false,
      onScroll,
      onEscapeKeyDown,
      ...props
    },
    ref
  ) => {
    const closeAnchorRef = React.useRef<HTMLDivElement>(null)

    const handleScroll = (event: React.UIEvent<HTMLDivElement>) => {
      if (closeAnchorRef.current) {
        const { scrollLeft, scrollTop } = event.currentTarget
        closeAnchorRef.current.style.transform = `translate(${scrollLeft}px, ${scrollTop}px)`
      }
      onScroll?.(event)
    }

    return (
      <DialogPortal>
        <DialogOverlay />
        <DialogPrimitive.Content
          ref={ref}
          className={cn(
            "fixed left-[50%] top-[50%] z-50 grid max-h-[90svh] w-[calc(100%-2rem)] max-w-lg translate-x-[-50%] translate-y-[-50%] gap-4 overflow-y-auto rounded-lg border border-border/80 bg-background/95 p-6 shadow-[var(--overlay-shadow)] backdrop-blur-xl ui-motion data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=closed]:zoom-out-[0.98] data-[state=open]:zoom-in-[0.98] data-[state=closed]:slide-out-to-bottom-1 data-[state=open]:slide-in-from-bottom-1.5",
            className
          )}
          {...props}
          onScroll={handleScroll}
          onEscapeKeyDown={(event) => {
            if (isComposing(event)) {
              event.preventDefault()
              return
            }
            onEscapeKeyDown?.(event)
          }}
        >
          {children}
          <div ref={closeAnchorRef} className="absolute right-3 top-4 z-10 sm:right-4">
            <DialogPrimitive.Close asChild disabled={closeDisabled}>
              <Button variant="ghost" size="icon" className="size-8 bg-background/90">
                <X />
                <span className="sr-only">
                  <UiLabel text={closeLabel} />
                </span>
              </Button>
            </DialogPrimitive.Close>
          </div>
        </DialogPrimitive.Content>
      </DialogPortal>
    )
  }
)
DialogContent.displayName = DialogPrimitive.Content.displayName

const DialogHeader = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => (
  <div
    className={cn("flex min-w-0 flex-col space-y-1.5 pr-8 text-center sm:text-left", className)}
    {...props}
  />
)
DialogHeader.displayName = "DialogHeader"

const DialogFooter = ({ className, ...props }: React.HTMLAttributes<HTMLDivElement>) => (
  <div
    className={cn(
      "flex min-w-0 flex-col-reverse gap-2 sm:flex-row sm:flex-wrap sm:justify-end [&>button]:max-w-full",
      className
    )}
    {...props}
  />
)
DialogFooter.displayName = "DialogFooter"

const DialogTitle = React.forwardRef<
  React.ElementRef<typeof DialogPrimitive.Title>,
  React.ComponentPropsWithoutRef<typeof DialogPrimitive.Title>
>(({ className, ...props }, ref) => (
  <DialogPrimitive.Title
    ref={ref}
    className={cn("wrap-anywhere text-lg font-semibold leading-snug tracking-tight", className)}
    {...props}
  />
))
DialogTitle.displayName = DialogPrimitive.Title.displayName

export { Dialog, DialogTrigger, DialogContent, DialogHeader, DialogFooter, DialogTitle }
