import { type UiText, uiText } from "@/lib/language"
import * as React from "react"
import { TriangleAlert } from "lucide-react"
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
        aria-describedby={description ? descriptionId : undefined}
        closeDisabled={pending}
        aria-busy={pending}
      >
        <DialogHeader>
          <div className="flex items-center justify-center gap-3 sm:justify-start">
            {destructive && (
              <span
                aria-hidden="true"
                className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-destructive/20 bg-destructive/10 text-destructive dark:border-destructive/30 dark:bg-destructive/15"
              >
                <TriangleAlert className="h-4 w-4" />
              </span>
            )}
            <DialogTitle className="min-w-0 wrap-anywhere pr-5">{uiText(title)}</DialogTitle>
          </div>
        </DialogHeader>
        {description && (
          <div
            id={descriptionId}
            className="wrap-anywhere whitespace-pre-line text-sm text-muted-foreground"
          >
            {uiText(description)}
          </div>
        )}
        <form
          className="grid gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            // Portal 中的提交也会沿 React 组件树冒泡，不能触发外层编辑表单。
            event.stopPropagation()
            if (!disabled) onConfirm(requirePassword ? password : undefined)
          }}
        >
          {requirePassword && (
            <PasswordInput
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
          <DialogFooter>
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
              {pending ? uiText("处理中...") : uiText(confirmText)}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
