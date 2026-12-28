import * as React from "react"
import { PasswordInput } from "@/components/ui/password-input"
import { uiText } from "@/lib/language"
import { cn } from "@/lib/utils"
import { newPasswordProblem } from "@/lib/validation"

export function NewPasswordInput({
  id,
  name,
  className,
}: {
  id: string
  name: string
  className?: string
}) {
  const input = React.useRef<HTMLInputElement>(null)
  const [problem, setProblem] = React.useState("")
  const hintId = React.useId()
  React.useEffect(() => {
    const form = input.current?.form
    const reset = () => setProblem("")
    form?.addEventListener("reset", reset)
    return () => form?.removeEventListener("reset", reset)
  }, [])

  // 保留整段粘贴内容，避免两次粘贴同一长密码都被截短后仍通过确认。
  return (
    <div className="space-y-1.5">
      <PasswordInput
        ref={input}
        id={id}
        name={name}
        required
        minLength={10}
        autoComplete="new-password"
        className={cn(
          "aria-invalid:border-destructive aria-invalid:ring-destructive/20",
          className
        )}
        aria-describedby={hintId}
        aria-invalid={!!problem}
        onChange={({ currentTarget }) =>
          setProblem(currentTarget.value ? newPasswordProblem(currentTarget.value) : "")
        }
      />
      <p
        id={hintId}
        aria-live="polite"
        className={cn(
          "flex items-start gap-1.5 text-xs leading-5 transition-colors",
          problem ? "text-destructive dark:text-rose-300" : "text-muted-foreground"
        )}
      >
        <span
          aria-hidden="true"
          className="mt-0.5 grid size-4 shrink-0 place-items-center rounded-full border-[1.5px] border-current font-bold leading-none"
        >
          {problem ? "!" : "i"}
        </span>
        <span className="text-balance">
          {uiText(problem || "至少 10 个字符，包含字母和数字，最多 72 字节")}
        </span>
      </p>
    </div>
  )
}
