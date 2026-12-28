import * as React from "react"
import { cn } from "@/lib/utils"
import { uiText } from "@/lib/language"
import { Input } from "@/components/ui/input"
import { Button } from "@/components/ui/button"
import type { Contact } from "@/lib/api-types"
import {
  contactSuggestions,
  selectedRecipientSegment,
  insertSuggestedRecipient,
} from "@/lib/compose-recipients"

type RecipientInputProps = {
  name?: string
  value: string
  onChange: (value: string) => void
  onEdited?: () => void
  placeholder?: string
  ariaLabel?: string
  className?: string
  contacts: Contact[]
}

// 收件人输入框：联系人联想只在「当前这一段」里匹配，回车/点击选中后把这一段
// 换成「姓名 <地址>」并保留其他收件人。输入法组合期间的 Enter 归输入法，
// 不能拿来选中建议（中文/日文姓名几乎都会碰到）。
export function RecipientInput({
  name,
  value,
  onChange,
  onEdited,
  placeholder,
  ariaLabel,
  className,
  contacts,
}: RecipientInputProps) {
  const [open, setOpen] = React.useState(false)
  const [selection, setSelection] = React.useState<{ start: number; end: number }>()
  const pendingCaret = React.useRef<{ value: string; caret: number } | null>(null)
  const [active, setActive] = React.useState(0)
  const composingRef = React.useRef(false)
  const inputRef = React.useRef<HTMLInputElement>(null)
  const listboxId = React.useId()
  const optionId = (index: number) => `${listboxId}-option-${index}`

  function trackSelection(input: HTMLInputElement) {
    const { selectionStart: start, selectionEnd: end } = input
    if (start === null || end === null) return
    setSelection((prev) => (prev?.start === start && prev.end === end ? prev : { start, end }))
  }

  const segment = React.useMemo(
    () => selection && selectedRecipientSegment(value, selection.start, selection.end),
    [selection, value]
  )
  const suggestions = React.useMemo(
    () => (segment ? contactSuggestions(contacts, value, undefined, segment) : []),
    [contacts, segment, value]
  )

  React.useLayoutEffect(() => {
    const next = pendingCaret.current
    pendingCaret.current = null
    if (next && value === next.value) inputRef.current?.setSelectionRange(next.caret, next.caret)
  }, [value, open])

  React.useEffect(() => {
    setActive(0)
  }, [segment?.start, segment?.text])

  React.useEffect(() => {
    setActive((index) => (index < suggestions.length ? index : 0))
  }, [suggestions.length])

  const commit = (contact: Contact) => {
    // 鼠标选择和键盘提交都核对实时选区，避免 selectionchange 尚未派发时误替换。
    const input = inputRef.current
    if (!input || !segment || input.value !== value || composingRef.current) return
    if (
      (input.selectionStart ?? -1) < segment.start ||
      (input.selectionEnd ?? Infinity) > segment.start + segment.text.length
    )
      return
    const next = insertSuggestedRecipient(value, contact, segment)
    pendingCaret.current = next
    onEdited?.()
    onChange(next.value)
    setSelection({ start: next.caret, end: next.caret })
    setOpen(false)
    setActive(0)
    inputRef.current?.focus()
  }

  const expanded = open && suggestions.length > 0
  const activeIndex = expanded ? Math.min(active, suggestions.length - 1) : 0

  return (
    <div
      className="relative min-w-0 flex-1"
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setOpen(false)
      }}
    >
      <Input
        ref={inputRef}
        name={name}
        placeholder={placeholder}
        aria-label={ariaLabel}
        autoComplete="off"
        aria-autocomplete="list"
        aria-controls={expanded ? listboxId : undefined}
        aria-activedescendant={expanded ? optionId(activeIndex) : undefined}
        aria-expanded={expanded}
        role="combobox"
        value={value}
        onChange={(event) => {
          trackSelection(event.currentTarget)
          onEdited?.()
          onChange(event.target.value)
          setOpen(true)
        }}
        onSelect={(event) => trackSelection(event.currentTarget)}
        onFocus={(event) => {
          trackSelection(event.currentTarget)
          setOpen(true)
        }}
        onCompositionStart={() => {
          composingRef.current = true
        }}
        onCompositionEnd={(event) => {
          composingRef.current = false
          trackSelection(event.currentTarget)
          onChange(event.currentTarget.value)
          setOpen(true)
        }}
        onKeyDown={(event) => {
          if (
            event.nativeEvent.isComposing ||
            event.nativeEvent.keyCode === 229 ||
            composingRef.current
          )
            return
          if (!expanded) {
            if (event.key === "Escape") {
              setOpen(false)
              return
            }
            if (event.key === "ArrowDown" || event.key === "ArrowUp") {
              if (suggestions.length === 0) return
              event.preventDefault()
              setOpen(true)
              setActive(event.key === "ArrowDown" ? 0 : suggestions.length - 1)
            }
            return
          }
          if (event.key === "ArrowDown") {
            event.preventDefault()
            setActive((index) => (index + 1) % suggestions.length)
            return
          }
          if (event.key === "ArrowUp") {
            event.preventDefault()
            setActive((index) => (index - 1 + suggestions.length) % suggestions.length)
            return
          }
          if (event.key === "Enter") {
            event.preventDefault()
            commit(suggestions[activeIndex] ?? suggestions[0])
            return
          }
          if (event.key === "Tab") {
            setOpen(false)
            setActive(0)
            return
          }
          if (event.key === "Escape") {
            event.preventDefault()
            setOpen(false)
          }
        }}
        className={cn(
          "h-9 min-w-0 flex-none rounded-md border border-border/50 bg-muted/70 px-2 shadow-none focus-visible:ring-1 focus-visible:ring-brand/20 sm:flex-1",
          className
        )}
      />
      {expanded && (
        <div
          id={listboxId}
          role="listbox"
          aria-label={uiText("联系人")}
          className="absolute inset-x-0 top-full z-50 mt-1 max-h-56 overflow-y-auto rounded-md border border-border/60 bg-popover p-1 shadow-sm"
        >
          {suggestions.map((contact, index) => (
            <Button
              key={contact.id}
              id={optionId(index)}
              type="button"
              variant="ghost"
              role="option"
              aria-selected={index === activeIndex}
              onMouseDown={(event) => {
                event.preventDefault()
              }}
              onMouseEnter={() => setActive(index)}
              onClick={() => commit(contact)}
              className={cn(
                "flex h-auto w-full items-baseline justify-start gap-2 rounded-sm px-2 py-1.5 text-left font-normal",
                index === activeIndex && "bg-accent text-accent-foreground"
              )}
            >
              <span className="min-w-0 flex-1 truncate text-sm">
                {contact.name || contact.email}
              </span>
              <span className="max-w-[60%] shrink-0 truncate text-xs text-muted-foreground">
                {contact.email}
              </span>
            </Button>
          ))}
        </div>
      )}
    </div>
  )
}
