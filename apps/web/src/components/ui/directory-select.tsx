import * as React from "react"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

// Radix 在关闭时也会为每个选项挂载隐藏节点。大型目录平时只需要当前项，
// 触发器获得焦点时恢复完整列表，以保留未展开时的键盘前缀匹配。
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
  const [focused, setFocused] = React.useState(false)
  const selected = React.useMemo(() => items.find((item) => item.id === value), [items, value])
  const options = open || focused ? items : selected ? [selected] : []
  return (
    <Select
      open={open}
      onOpenChange={setOpen}
      value={value}
      onValueChange={onValueChange}
      disabled={disabled}
    >
      <SelectTrigger
        id={id}
        aria-label={ariaLabel}
        className={triggerClassName}
        onFocus={() => setFocused(true)}
        onBlur={() => setFocused(false)}
      >
        <SelectValue placeholder={placeholder} />
      </SelectTrigger>
      <SelectContent data-blue-mail-i18n-ignore>
        {options.map((item) => (
          <SelectItem key={item.id} value={item.id}>
            {itemLabel(item)}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
