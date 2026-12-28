import { uiText } from "@/lib/language"
import * as React from "react"
import { Eye, EyeOff } from "lucide-react"
import { Input } from "@/components/ui/input"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

type PasswordInputProps = Omit<React.InputHTMLAttributes<HTMLInputElement>, "type">

export const PasswordInput = React.forwardRef<HTMLInputElement, PasswordInputProps>(
  (
    { className, disabled, onBlur, onKeyDown, onKeyUp, "aria-describedby": description, ...props },
    ref
  ) => {
    const [show, setShow] = React.useState(false)
    const [capsLock, setCapsLock] = React.useState(false)
    const capsLockId = React.useId()
    const container = React.useRef<HTMLDivElement>(null)
    // 同一个组件可能被复用于另一个字段。保存后受控值也可能直接清空，
    // 不触发表单 reset。新一轮输入需要重新显式选择显示。
    const empty = props.value === ""
    React.useLayoutEffect(() => {
      setShow(false)
      setCapsLock(false)
    }, [props.id, props.name, props.form, disabled])
    React.useLayoutEffect(() => {
      if (empty) setShow(false)
    }, [empty])
    React.useLayoutEffect(() => {
      if (!show && !capsLock) return
      const input = container.current?.querySelector("input")
      const form = input?.form
      const hide = () => {
        setShow(false)
        setCapsLock(false)
      }
      const hideIfCleared = () => {
        if (!input?.value) setShow(false)
      }
      const hideIfInactive = () => {
        if (document.visibilityState === "hidden" || input?.matches(":disabled")) hide()
      }
      // 个人资料页保存时只禁用外层 fieldset，输入框自身的 disabled 属性不会变化。
      // 让浏览器判断实际禁用状态，保留第一个 legend 内可编辑控件的例外。
      const observer = new MutationObserver(hideIfInactive)
      for (
        let group = input?.closest("fieldset");
        group;
        group = group.parentElement?.closest("fieldset")
      ) {
        observer.observe(group, { attributeFilter: ["disabled"] })
      }
      hideIfInactive()
      form?.addEventListener("reset", hide)
      input?.addEventListener("input", hideIfCleared)
      document.addEventListener("visibilitychange", hideIfInactive)
      window.addEventListener("pagehide", hide)
      return () => {
        observer.disconnect()
        document.removeEventListener("visibilitychange", hideIfInactive)
        form?.removeEventListener("reset", hide)
        input?.removeEventListener("input", hideIfCleared)
        window.removeEventListener("pagehide", hide)
      }
    }, [show, capsLock, props.form])

    function updateCapsLock(event: React.KeyboardEvent<HTMLInputElement>) {
      if (event.currentTarget.readOnly || event.currentTarget.matches(":disabled")) return
      setCapsLock(event.getModifierState("CapsLock"))
    }

    return (
      <>
        <div ref={container} className="relative">
          <Input
            {...props}
            ref={ref}
            type={show ? "text" : "password"}
            className={cn("pr-10", className)}
            disabled={disabled}
            aria-describedby={
              capsLock ? [description, capsLockId].filter(Boolean).join(" ") : description
            }
            onKeyDown={(event) => {
              onKeyDown?.(event)
              updateCapsLock(event)
            }}
            onKeyUp={(event) => {
              onKeyUp?.(event)
              updateCapsLock(event)
            }}
            onBlur={(event) => {
              setCapsLock(false)
              onBlur?.(event)
            }}
          />
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className={cn(
              "absolute inset-y-0 right-1 my-auto h-8 w-8 text-muted-foreground hover:text-foreground",
              "focus-visible:inset-ring-2 focus-visible:inset-ring-ring focus-visible:ring-0 focus-visible:ring-offset-0",
              "aria-pressed:bg-brand-soft aria-pressed:text-brand-strong aria-pressed:hover:bg-brand-soft aria-pressed:hover:text-brand-strong",
              "forced-colors:focus-visible:outline-solid forced-colors:focus-visible:outline-2 forced-colors:focus-visible:-outline-offset-2 forced-colors:focus-visible:outline-[ButtonText] forced-colors:aria-pressed:border-[ButtonText]"
            )}
            disabled={disabled}
            aria-pressed={show}
            // 鼠标点击显隐时保留输入框焦点，用户可以直接继续输入。
            // 键盘激活仍保留按钮焦点，避免破坏 Tab 导航顺序。
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => setShow((visible) => !visible)}
          >
            {show ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
            <span className="sr-only">{show ? uiText("隐藏密码") : uiText("显示密码")}</span>
          </Button>
        </div>
        <p
          id={capsLockId}
          role="status"
          className={capsLock ? "mt-1 text-xs text-warning-strong" : "sr-only"}
        >
          {capsLock && uiText("大写锁定（Caps Lock）已开启")}
        </p>
      </>
    )
  }
)
PasswordInput.displayName = "PasswordInput"
