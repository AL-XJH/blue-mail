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
  return (
    text
      // 全角、阿拉伯和波斯数字的零都位于 16 的倍数处，低四位即数字值。
      .replace(/[０-９٠-٩۰-۹]/g, (digit) => String(digit.charCodeAt(0) & 0xf))
      // 复制分组验证码时，排版可能用连字符或不换行连字符替换 ASCII 短横线。
      .replace(/[\s‐‑-]/g, "")
  )
}

function typedDigits(text: string) {
  return normalizeCode(text).replace(/\D/g, "")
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
        const { value, selectionStart, selectionEnd, selectionDirection } = input
        const code = typedDigits(value)
        if (value !== code) {
          // 直接赋值会将插入点移到末尾。按选区两端之前保留下来的数字数量复位。
          input.value = code
          if (selectionStart !== null && selectionEnd !== null) {
            input.setSelectionRange(
              typedDigits(value.slice(0, selectionStart)).length,
              typedDigits(value.slice(0, selectionEnd)).length,
              selectionDirection ?? "none"
            )
          }
        }
        onValueChange?.(code)
      }}
      onPaste={(event) => {
        // 浏览器会先按 maxLength 截断「012 345」，等到 change 再处理已经丢了一位。
        event.preventDefault()
        const input = event.currentTarget
        if (input.matches(":disabled")) return
        let code: string
        try {
          code = normalizeCode(event.clipboardData.getData("text"))
        } catch {
          // WebView 可能禁用剪贴板读取。保留当前内容并走下方的无效粘贴提示。
          code = ""
        }
        const start = code.length === 6 ? 0 : (input.selectionStart ?? 0)
        const end = code.length === 6 ? input.value.length : (input.selectionEnd ?? start)
        if (!/^\d+$/.test(code) || input.value.length - (end - start) + code.length > 6) {
          toast({ title: uiText("请粘贴 6 位数字验证码"), variant: "destructive" })
          return
        }
        input.setRangeText(code, start, end, "end")
        // setRangeText 不派发 input。走与键入相同的路径，让 React 同步受控值、
        // 表单监听器和上次输入记录，否则紧接着清空可能漏掉一次 change。
        input.dispatchEvent(new Event("input", { bubbles: true, composed: true }))
      }}
    />
  )
)
OneTimeCodeInput.displayName = "OneTimeCodeInput"
