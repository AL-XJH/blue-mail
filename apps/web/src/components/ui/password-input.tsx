import { uiText } from "@/lib/language"
import * as React from "react"
import { Eye, EyeOff } from "lucide-react"
import { Input } from "@/components/ui/input"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

type PasswordInputProps = Omit<React.InputHTMLAttributes<HTMLInputElement>, "type">

export const PasswordInput = React.forwardRef<HTMLInputElement, PasswordInputProps>(
  ({ className, disabled, ...props }, ref) => {
    const [show, setShow] = React.useState(false)
    const container = React.useRef<HTMLDivElement>(null)
    // 保存后直接清空受控值不会触发表单 reset，下一份凭据应恢复遮蔽。
    React.useLayoutEffect(() => {
      if (props.value === "") setShow(false)
    }, [props.value])
    React.useEffect(() => {
      if (!show) return
      // reset 会清空输入值，但不会重置 React 的明文开关。绑定实际所属表单（含 form 属性）。
      const form = container.current?.querySelector("input")?.form
      if (!form) return
      const hide = () => setShow(false)
      form.addEventListener("reset", hide)
      return () => form.removeEventListener("reset", hide)
    }, [show, props.form])
    return (
      <div ref={container} className="relative">
        <Input
          {...props}
          ref={ref}
          type={show ? "text" : "password"}
          className={cn("pr-10", className)}
          disabled={disabled}
        />
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="absolute inset-y-0 right-1 my-auto h-8 w-8 text-muted-foreground hover:text-foreground"
          disabled={disabled}
          aria-pressed={show}
          // 鼠标点击显隐时保留输入框焦点，用户可以直接继续输入。
          // 键盘激活仍保留按钮焦点，避免破坏 Tab 导航顺序。
          onMouseDown={(event) => event.preventDefault()}
          onClick={() => setShow(!show)}
        >
          {show ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
          <span className="sr-only">{show ? uiText("隐藏密码") : uiText("显示密码")}</span>
        </Button>
      </div>
    )
  }
)
PasswordInput.displayName = "PasswordInput"
