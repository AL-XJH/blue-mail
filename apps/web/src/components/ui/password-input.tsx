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
    return (
      <div className="relative">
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
