import * as React from "react"
import { flushSync } from "react-dom"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

type DirectoryOption = { id: string; label: string }

const DirectoryOptions = React.memo(
  function DirectoryOptions({
    options,
    guardSelection,
  }: {
    options: readonly DirectoryOption[]
    guardSelection: (event: React.SyntheticEvent) => void
  }) {
    return options.map(({ id, label }) => (
      <SelectItem
        // Radix 将首次挂载的文本作为键盘检索值。目录刷新改名时只重建对应项。
        key={JSON.stringify([id, label])}
        value={id}
        textValue={label.trim()}
        onClick={guardSelection}
        onPointerUp={guardSelection}
        onKeyDown={guardSelection}
      >
        {label}
      </SelectItem>
    ))
  },
  (previous, next) => {
    // 调用方可以内联标签函数。即使重新计算了标签，实际选项不变时仍复用列表。
    if (previous.guardSelection !== next.guardSelection) return false
    return (
      previous.options === next.options ||
      (previous.options.length === next.options.length &&
        previous.options.every(
          ({ id, label }, index) =>
            id === next.options[index].id && label === next.options[index].label
        ))
    )
  }
)

// Radix 在关闭时也会为每个选项挂载隐藏节点。大型目录平时只需要当前项，
// 展开时恢复列表，Tab 经过或关闭弹层归还焦点时不展开目录。
export function DirectorySelect<T extends { id: string }>({
  id,
  triggerClassName,
  "aria-label": ariaLabel,
  value,
  onValueChange,
  items,
  itemLabel,
  disabled,
  placeholder,
}: {
  id?: string
  triggerClassName?: string
  "aria-label"?: string
  value: string
  onValueChange: (value: string) => void
  items: readonly T[]
  itemLabel: (item: T) => string
  disabled?: boolean
  placeholder?: string
}) {
  const [open, setOpen] = React.useState(false)
  const [search, setSearch] = React.useState<{ start?: string; initials: string }>()
  const trigger = React.useRef<HTMLButtonElement>(null)
  // 保存操作可能禁用整组字段。Radix 会同步禁用触发器和选项，但不会关闭
  // 已打开的受控弹层，解锁后不应继续展示上次打开的目录。
  React.useLayoutEffect(() => {
    const button = trigger.current
    if (!button || (!open && !search)) return
    const closeIfDisabled = () => {
      if (button.matches(":disabled")) {
        setOpen(false)
        setSearch(undefined)
      }
    }
    closeIfDisabled()
    const observer = new MutationObserver(closeIfDisabled)
    observer.observe(button, { attributeFilter: ["disabled"] })
    // 禁用状态也可由任一层 fieldset 继承，首个 legend 的例外仍交给 :disabled 判断。
    for (let ancestor = button.parentElement; ancestor; ancestor = ancestor.parentElement) {
      if (ancestor.tagName === "FIELDSET") {
        observer.observe(ancestor, { attributeFilter: ["disabled"] })
      }
    }
    return () => observer.disconnect()
  }, [open, search])
  const selected = React.useMemo(() => items.find((item) => item.id === value), [items, value])
  // 调用方经常内联 itemLabel。只按实际显示的值缓存关闭时的选项，避免
  // 表单每输入一个字符都重新渲染 Radix 子树。展开和检索仍使用最新目录。
  const selectedId = selected?.id
  const selectedLabel = selected && !open && !search ? itemLabel(selected) : undefined
  const closed = React.useMemo(
    () =>
      selectedId === undefined || selectedLabel === undefined
        ? []
        : [{ id: selectedId, label: selectedLabel }],
    [selectedId, selectedLabel]
  )
  const options = React.useMemo(() => {
    if (!open && !search) return closed
    // 保留已输入的首字母组和原选项，避免受控值更新时重建隐藏的 select 导致表单漏收 change。
    const matches: DirectoryOption[] = []
    for (const item of items) {
      const label = itemLabel(item)
      if (
        open ||
        item === selected ||
        item.id === search?.start ||
        search?.initials.includes(label.trim().toLowerCase()[0])
      ) {
        matches.push({ id: item.id, label })
      }
    }
    return matches
  }, [closed, open, search, items, selected, itemLabel])
  // 弹层在 fieldset 外，同一事件中锁定时 MutationObserver 尚未执行。
  // 在 Radix 记录选择前拦截，避免隐藏的 select 触发 change。
  const guardSelection = React.useCallback((event: React.SyntheticEvent) => {
    if (trigger.current?.matches(":disabled")) event.preventDefault()
  }, [])
  return React.useMemo(() => {
    return (
      <Select
        open={open}
        onOpenChange={(next) => {
          setSearch(undefined)
          setOpen(next)
        }}
        value={selectedId ?? ""}
        onValueChange={onValueChange}
        disabled={disabled}
      >
        <SelectTrigger
          ref={trigger}
          id={id}
          aria-label={ariaLabel}
          className={triggerClassName}
          onKeyDown={(event) => {
            guardSelection(event)
            if (event.defaultPrevented) return
            if (open || event.ctrlKey || event.altKey || event.metaKey) return
            if (event.key.length !== 1 || event.key === " ") return
            const initial = event.key.toLowerCase()[0]
            if (search?.initials.includes(initial)) return
            // Radix 在本次按键的后续处理中同步读取选项，首字符也必须能命中。
            flushSync(() =>
              setSearch({
                start: search ? search.start : selectedId,
                initials: (search?.initials ?? "") + initial,
              })
            )
          }}
          onBlur={() => setSearch(undefined)}
        >
          <SelectValue placeholder={placeholder} />
        </SelectTrigger>
        <SelectContent data-blue-mail-i18n-ignore>
          <DirectoryOptions options={options} guardSelection={guardSelection} />
        </SelectContent>
      </Select>
    )
  }, [
    open,
    search,
    selectedId,
    onValueChange,
    disabled,
    id,
    ariaLabel,
    triggerClassName,
    placeholder,
    options,
    guardSelection,
  ])
}
