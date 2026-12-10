import { type UiText, uiText } from "@/lib/language"
import * as React from "react"
import { TriangleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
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
  cancelText = "取消",
  destructive = false,
  pending = false,
  requirePassword = false,
  onOpenChange,
  onConfirm,
}: ConfirmDialogProps) {
  const [password, setPassword] = React.useState("")
  React.useEffect(() => {
    if (!open) setPassword("")
  }, [open])

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (pending && !nextOpen) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent aria-describedby={undefined}>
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
            <DialogTitle className="min-w-0">{uiText(title)}</DialogTitle>
          </div>
        </DialogHeader>
        {description && (
          <div className="whitespace-pre-line text-sm text-muted-foreground">
            {uiText(description)}
          </div>
        )}
        {requirePassword && (
          <Input
            type="password"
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
            type="button"
            variant={destructive ? "destructive" : "default"}
            onClick={() => onConfirm(requirePassword ? password : undefined)}
            disabled={pending || (requirePassword && !password.trim())}
          >
            {pending ? uiText("处理中...") : uiText(confirmText)}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
