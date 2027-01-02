import * as React from "react"
import { UserRound, UserRoundCheck } from "lucide-react"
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
  id?: string
  name?: string
  value: string
  onChange: (value: string) => void
  onEdited?: () => void
  onSearchChange?: (active: boolean) => void
  placeholder?: string
  ariaLabel?: string
  className?: string
  contacts: Contact[]
}

// 收件人输入框：联系人联想只在「当前这一段」里匹配，回车/点击选中后把这一段
// 换成「姓名 <地址>」并保留其他收件人。输入法组合期间的 Enter 归输入法，
// 不能拿来选中建议（中文/日文姓名几乎都会碰到）。
export function RecipientInput({
  id,
  name,
  value,
  onChange,
  onEdited,
  onSearchChange,
  placeholder,
  ariaLabel,
  className,
  contacts,
}: RecipientInputProps) {
  const [open, setOpen] = React.useState(false)
  const [selection, setSelection] = React.useState<{ start: number; end: number }>()
  const pendingCaret = React.useRef<{ value: string; caret: number } | null>(null)
  const [active, setActive] = React.useState<{ value: string; start?: number; email: string }>()
  const composingRef = React.useRef(false)
  const inputRef = React.useRef<HTMLInputElement>(null)
  const activeOption = React.useRef<HTMLButtonElement>(null)
  const hoveredOption = React.useRef<HTMLButtonElement | null>(null)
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
  // 只在列表可见且存在查询词时订阅通讯录。收起后仍可用方向键从缓存重新打开。
  const contactQuery = open ? segment?.text.trim() : undefined
  const searching = !!contactQuery
  React.useEffect(() => {
    if (!contactQuery || !onSearchChange) return
    onSearchChange(true)
    return () => onSearchChange(false)
  }, [contactQuery, onSearchChange])
  const suggestions = React.useMemo(
    () =>
      searching && segment && contacts.length
        ? contactSuggestions(contacts, value, undefined, segment)
        : [],
    [contacts, searching, segment, value]
  )
  React.useLayoutEffect(() => {
    const next = pendingCaret.current
    pendingCaret.current = null
    if (next && value === next.value) inputRef.current?.setSelectionRange(next.caret, next.caret)
  }, [value, open])

  // 通讯录重取后顺序可能改变。按地址保留当前选项，地址消失时关闭列表，
  // 不把同一行的新联系人当成用户刚选中的人。
  const activeIndex =
    active?.value === value && active.start === segment?.start
      ? suggestions.findIndex((contact) => contact.email === active.email)
      : 0
  const expanded = open && suggestions.length > 0 && activeIndex >= 0
  const activate = (index: number) =>
    setActive({ value, start: segment?.start, email: suggestions[index].email })
  React.useLayoutEffect(() => {
    // 焦点留在输入框，只滚动候选列表。鼠标移到半露出的行时不要挪动点击目标。
    const row = activeOption.current
    const list = row?.parentElement
    const hovered = hoveredOption.current
    hoveredOption.current = null
    if (!row || !list || row === hovered) return
    const top = row.offsetTop
    const bottom = top + row.offsetHeight
    if (top < list.scrollTop) list.scrollTop = top
    else if (bottom > list.scrollTop + list.clientHeight)
      list.scrollTop = bottom - list.clientHeight
  }, [activeIndex, expanded, suggestions])

  React.useEffect(() => {
    if (activeIndex < 0) setOpen(false)
    if (!open || activeIndex < 0) setActive(undefined)
    else if (suggestions.length && (active?.value !== value || active.start !== segment?.start))
      setActive({ value, start: segment?.start, email: suggestions[0].email })
  }, [activeIndex, active?.value, active?.start, segment?.start, open, suggestions, value])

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
    setActive(undefined)
    inputRef.current?.focus()
  }
  const suggestionActions = React.useRef({ activate, commit })
  React.useLayoutEffect(() => {
    suggestionActions.current = { activate, commit }
  })

  return (
    <div
      className="relative min-w-0 flex-1"
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setOpen(false)
      }}
    >
      <Input
        ref={inputRef}
        id={id}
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
          setOpen(
            !composingRef.current &&
              event.currentTarget.ownerDocument.activeElement === event.currentTarget
          )
        }}
        onSelect={(event) => trackSelection(event.currentTarget)}
        onKeyUp={(event) => trackSelection(event.currentTarget)}
        onMouseUp={(event) => trackSelection(event.currentTarget)}
        onFocus={(event) => {
          trackSelection(event.currentTarget)
          setOpen(!composingRef.current)
        }}
        onCompositionStart={() => {
          composingRef.current = true
          // 拼音等组词中间值仍回写输入框，提交后再订阅通讯录并匹配候选。
          setOpen(false)
        }}
        onCompositionEnd={(event) => {
          composingRef.current = false
          trackSelection(event.currentTarget)
          // 最终输入可能只在 compositionend 到达。与普通输入一样，先标记
          // 用户编辑，再更新收件人，否则草稿会把新地址当作初始值。
          if (event.currentTarget.value !== value) {
            onEdited?.()
            onChange(event.currentTarget.value)
          }
          // 失焦后仍须接收最终输入，但不能重新打开旧字段的候选列表。
          setOpen(event.currentTarget.ownerDocument.activeElement === event.currentTarget)
        }}
        onKeyDown={(event) => {
          if (
            event.nativeEvent.isComposing ||
            event.nativeEvent.keyCode === 229 ||
            composingRef.current
          ) {
            // 组合结束前的 Enter 也不能交给父表单的发送快捷键。
            event.stopPropagation()
            return
          }
          if (!expanded) {
            if (event.key === "Escape") {
              setOpen(false)
              return
            }
            if (event.key === "ArrowDown" || event.key === "ArrowUp") {
              if (!segment || !contacts.length) return
              // 收起时不随通讯录刷新重复匹配，方向键按需读取最新缓存。
              const choices = open
                ? suggestions
                : contactSuggestions(contacts, value, undefined, segment)
              if (!choices.length) return
              event.preventDefault()
              setOpen(true)
              const choice = choices[event.key === "ArrowDown" ? 0 : choices.length - 1]
              setActive({ value, start: segment?.start, email: choice.email })
            }
            return
          }
          if (event.key === "ArrowDown") {
            event.preventDefault()
            activate((activeIndex + 1) % suggestions.length)
            return
          }
          if (event.key === "ArrowUp") {
            event.preventDefault()
            activate((activeIndex - 1 + suggestions.length) % suggestions.length)
            return
          }
          if (event.key === "Enter") {
            // 组合键交给表单的发送快捷键，不能用联想覆盖已输入的地址。
            if (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return
            event.preventDefault()
            commit(suggestions[activeIndex])
            return
          }
          if (event.key === "Tab") {
            setOpen(false)
            setActive(undefined)
            return
          }
          if (event.key === "Escape") {
            event.preventDefault()
            setOpen(false)
          }
        }}
        className={cn(
          "min-w-0 bg-background px-2.5 shadow-none hover:border-brand/40 focus-visible:bg-card",
          className
        )}
      />
      {expanded && (
        <div
          id={listboxId}
          role="listbox"
          aria-label={uiText("联系人")}
          className="ui-popover-enter absolute inset-x-0 top-full z-50 mt-1.5 max-h-64 overflow-y-auto overscroll-contain rounded-xl border bg-popover p-1 text-popover-foreground shadow-[var(--overlay-shadow)]"
        >
          {/* 按下后通讯录可能刷新。地址变了就卸载旧按钮，避免 click 选中新地址。 */}
          {suggestions.map((contact, index) => (
            <RecipientOption
              key={JSON.stringify([contact.id, contact.email])}
              id={optionId(index)}
              contact={contact}
              index={index}
              active={index === activeIndex}
              activeOption={activeOption}
              hoveredOption={hoveredOption}
              actions={suggestionActions}
            />
          ))}
        </div>
      )}
    </div>
  )
}

// 高亮移动时只更新旧、新两行；事件从最近一次提交读取选择和插入逻辑。
const RecipientOption = React.memo(function RecipientOption({
  id,
  contact,
  index,
  active,
  activeOption,
  hoveredOption,
  actions,
}: {
  id: string
  contact: Contact
  index: number
  active: boolean
  activeOption: React.RefObject<HTMLButtonElement | null>
  hoveredOption: React.RefObject<HTMLButtonElement | null>
  actions: React.RefObject<{
    activate: (index: number) => void
    commit: (contact: Contact) => void
  }>
}) {
  return (
    <Button
      ref={active ? activeOption : undefined}
      id={id}
      type="button"
      variant="ghost"
      role="option"
      aria-selected={active}
      onMouseDown={(event) => event.preventDefault()}
      onMouseMove={(event) => {
        if (active) return
        hoveredOption.current = event.currentTarget
        actions.current.activate(index)
      }}
      onClick={() => actions.current.commit(contact)}
      className={cn(
        "h-auto min-h-11 w-full justify-start gap-2.5 px-2 py-1.5 text-left font-normal",
        active &&
          "border-brand/25 bg-brand-soft text-brand-strong hover:bg-brand-soft hover:text-brand-strong"
      )}
    >
      <span
        aria-hidden="true"
        className={cn(
          "grid size-7 shrink-0 place-items-center rounded-lg transition-colors",
          active
            ? "bg-card text-brand-strong shadow-[var(--control-shadow)]"
            : "bg-muted text-muted-foreground"
        )}
      >
        {active ? <UserRoundCheck /> : <UserRound />}
      </span>
      <span className="flex min-w-0 flex-1 flex-col gap-0.5 lg:flex-row lg:items-baseline lg:gap-2">
        {contact.name && <bdi className="truncate font-medium lg:max-w-[40%]">{contact.name}</bdi>}
        <bdi className={cn("truncate", contact.name && "text-[13px] text-muted-foreground")}>
          {contact.email}
        </bdi>
      </span>
    </Button>
  )
})
