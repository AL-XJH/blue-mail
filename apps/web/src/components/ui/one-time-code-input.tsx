import * as React from "react"
import { Input } from "@/components/ui/input"
import { toast } from "@/hooks/use-toast"
import { uiText } from "@/lib/language"

type CodeProps = Pick<
  React.ComponentProps<typeof Input>,
  | "id"
  | "name"
  | "autoFocus"
  | "autoComplete"
  | "className"
  | "placeholder"
  | "disabled"
  | "required"
  | "aria-label"
> & { value?: string; onValueChange?: (code: string) => void }

function normalizeCode(text: string) {
  return text
    .replace(/[０-９]/g, (digit) => String(digit.charCodeAt(0) - 0xff10))
    .replace(/[\s-]/g, "")
}

export const OneTimeCodeInput = React.forwardRef<HTMLInputElement, CodeProps>(
  ({ onValueChange, ...props }, ref) => (
    <Input
      ref={ref}
      inputMode="numeric"
      autoComplete="one-time-code"
      minLength={6}
      maxLength={6}
      pattern="[0-9]{6}"
      {...props}
      onChange={(event) => {
        const input = event.currentTarget
        const code = normalizeCode(input.value).replace(/\D/g, "")
        if (input.value !== code) input.value = code
        onValueChange?.(code)
      }}
      onPaste={(event) => {
        // 浏览器会先按 maxLength 截断「012 345」，等到 change 再处理已经丢了一位。
        event.preventDefault()
        const input = event.currentTarget
        const code = normalizeCode(event.clipboardData.getData("text"))
        const start = code.length === 6 ? 0 : (input.selectionStart ?? 0)
        const end = code.length === 6 ? input.value.length : (input.selectionEnd ?? start)
        if (!/^\d+$/.test(code) || input.value.length - (end - start) + code.length > 6) {
          toast({ title: uiText("请粘贴 6 位数字验证码"), variant: "destructive" })
          return
        }
        input.setRangeText(code, start, end, "end")
        onValueChange?.(input.value)
      }}
    />
  )
)
OneTimeCodeInput.displayName = "OneTimeCodeInput"
