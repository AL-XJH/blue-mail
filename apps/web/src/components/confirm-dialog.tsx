import { type UiText, uiText } from "@/lib/language"
import * as React from "react"
import { LoaderCircle, TriangleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
import { PasswordInput } from "@/components/ui/password-input"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

type ConfirmDialogProps = {
  open: boolean
  title: UiText
  description?: UiText
  confirmText?: UiText
  confirmDisabled?: boolean
  cancelText?: UiText
  destructive?: boolean
  pending?: boolean
  requirePassword?: boolean
  onOpenChange: (open: boolean) => void
  onConfirm: (password?: string) => void
}

export function ConfirmDialog({
  open,
  title,
  description,
  confirmText = "确认",
  confirmDisabled = false,
  cancelText = "取消",
  destructive = false,
  pending = false,
  requirePassword = false,
  onOpenChange,
  onConfirm,
}: ConfirmDialogProps) {
  const [password, setPassword] = React.useState("")
  const descriptionId = React.useId()
  const disabled = !open || pending || confirmDisabled || (requirePassword && !password.trim())
  React.useEffect(() => {
    if (!open || !requirePassword) setPassword("")
  }, [open, requirePassword])

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (pending && !nextOpen) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent
        className="w-[calc(100%-2rem)] max-w-md grid-cols-[minmax(0,1fr)] gap-4 bg-card p-5 sm:p-6"
        aria-describedby={description ? descriptionId : undefined}
        closeDisabled={pending}
        aria-busy={pending}
      >
        <DialogHeader className="text-left">
          <div className="flex items-center gap-3 pr-6">
            {destructive && (
              <span
                aria-hidden="true"
                className="grid size-9 shrink-0 place-items-center rounded-lg border border-destructive/25 bg-destructive/10 text-destructive dark:bg-destructive/15 dark:text-rose-300"
              >
                <TriangleAlert className="size-5" />
              </span>
            )}
            <DialogTitle className="min-w-0 wrap-anywhere leading-snug">
              {uiText(title)}
            </DialogTitle>
          </div>
        </DialogHeader>
        {description && (
          <div
            id={descriptionId}
            className="wrap-anywhere whitespace-pre-line text-sm leading-6 text-foreground/80"
          >
            {uiText(description)}
          </div>
        )}
        <form
          className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            // Portal 中的提交也会沿 React 组件树冒泡，不能触发外层编辑表单。
            event.stopPropagation()
            if (!disabled) onConfirm(requirePassword ? password : undefined)
          }}
        >
          {requirePassword && (
            <PasswordInput
              className="h-11 sm:h-10"
              key={pending ? "submitting" : "editing"}
              disabled={pending}
              required
              autoComplete="current-password"
              aria-label={uiText("你的当前密码")}
              placeholder={uiText("你的当前密码")}
              value={password}
              onChange={(event) => setPassword(event.target.value)}
            />
          )}
          <DialogFooter className="border-t border-border/70 pt-4 sm:flex-wrap [&>button]:h-auto [&>button]:min-h-11 [&>button]:min-w-0 [&>button]:wrap-anywhere [&>button]:whitespace-normal sm:[&>button]:min-h-9">
            <Button
              type="button"
              variant="outline"
              onClick={() => onOpenChange(false)}
              disabled={pending}
            >
              {uiText(cancelText)}
            </Button>
            <Button
              type="submit"
              variant={destructive ? "destructive" : "default"}
              disabled={disabled}
            >
              {pending && <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />}
              {pending ? uiText("处理中...") : uiText(confirmText)}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
