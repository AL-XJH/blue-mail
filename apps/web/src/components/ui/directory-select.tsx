import * as React from "react"
import { flushSync } from "react-dom"
import { Check, Search } from "lucide-react"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { uiText } from "@/lib/language"
import { createNormalizedTextMatcher, normalizeSearchText } from "@/lib/text-matcher"
import { cn } from "@/lib/utils"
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
  const [finding, setFinding] = React.useState(false)
  const searchable = items.length >= 10 || finding
  const [search, setSearch] = React.useState<{ start?: string; initials: string }>()
  const trigger = React.useRef<HTMLButtonElement>(null)
  const searchTrigger = React.useRef<HTMLButtonElement>(null)
  const [pick, setPick] = React.useState<DirectoryOption>()
  const pickedOption = React.useRef<HTMLDivElement>(null)
  // 保存操作可能禁用整组字段。Radix 会同步禁用触发器和选项，但不会关闭
  // 已打开的受控弹层，解锁后不应继续展示上次打开的目录。
  React.useLayoutEffect(() => {
    const button = trigger.current
    if (!button || (!open && !search && !finding)) return
    const closeIfDisabled = () => {
      if (button.matches(":disabled")) {
        setOpen(false)
        setFinding(false)
        setSearch(undefined)
      }
    }
    closeIfDisabled()
    const observer = new MutationObserver(closeIfDisabled)
    observer.observe(button, { attributeFilter: ["disabled"] })
    return () => observer.disconnect()
  }, [open, search, finding])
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
  const dropdown = React.useMemo(() => {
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
          className={searchable ? "min-w-0 flex-1" : triggerClassName}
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
          {pick && (
            <SelectItem ref={pickedOption} value={pick.id} onClick={guardSelection}>
              {pick.label}
            </SelectItem>
          )}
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
    searchable,
    placeholder,
    options,
    pick,
    guardSelection,
  ])
  return (
    <div
      className={
        searchable ? cn("flex min-w-0 items-center gap-1.5", triggerClassName) : "contents"
      }
    >
      {dropdown}
      {searchable && (
        <Dialog open={finding} onOpenChange={setFinding}>
          <DialogTrigger asChild>
            <Button
              ref={searchTrigger}
              type="button"
              size="icon"
              variant="outline"
              className="shrink-0"
              aria-label={uiText("搜索选项")}
              title={uiText("搜索选项")}
              disabled={disabled}
            >
              <Search aria-hidden="true" />
            </Button>
          </DialogTrigger>
          <DialogContent
            className="h-[min(28rem,85dvh)] max-w-md grid-rows-[auto_auto_minmax(0,1fr)] gap-3 bg-card p-4 sm:p-5"
            aria-describedby={undefined}
            onCloseAutoFocus={(event) => {
              // 搜索期间目录缩小后，关闭弹框会同时卸载搜索按钮。
              if (searchTrigger.current) return
              event.preventDefault()
              if (document.activeElement === document.body) trigger.current?.focus()
            }}
            onEscapeKeyDown={(event) => {
              if (event.isComposing || event.keyCode === 229) event.preventDefault()
            }}
          >
            <DialogHeader>
              <DialogTitle>{uiText("搜索选项")}</DialogTitle>
            </DialogHeader>
            <DirectoryResults
              items={items}
              itemLabel={itemLabel}
              selectedId={selectedId}
              choose={(option) => {
                // 退出动画结束前 Radix 仍保留结果按钮，不能接受第二次确认。
                if (!finding || !trigger.current || trigger.current.matches(":disabled")) return
                if (option.id !== selectedId) {
                  if (trigger.current.form) {
                    // 直接调用回调会被 Radix 当成外部赋值，表单收不到 change。
                    // 只临时挂载命中项，沿用下拉菜单的用户选择路径。
                    flushSync(() => setPick(option))
                    pickedOption.current?.click()
                    setPick(undefined)
                  } else onValueChange(option.id)
                }
                setFinding(false)
              }}
            />
          </DialogContent>
        </Dialog>
      )}
    </div>
  )
}

// 搜索只使用当前已获授权的目录。分批显示，避免几千个邮箱同时挂载到弹框。
const batchSize = 40
function DirectoryResults<T extends { id: string }>({
  items,
  itemLabel,
  selectedId,
  choose,
}: {
  items: readonly T[]
  itemLabel: (item: T) => string
  selectedId?: string
  choose: (option: DirectoryOption) => void
}) {
  const [query, setQuery] = React.useState<string>()
  const [limit, setLimit] = React.useState(batchSize)
  const list = React.useRef<HTMLDivElement>(null)
  const input = React.useRef<HTMLInputElement>(null)
  const labels = React.useMemo(
    () => items.map((item) => ({ id: item.id, label: itemLabel(item) })),
    [items, itemLabel]
  )
  // 第一次输入时准备索引。后续输入和清空搜索框都复用这批规范化标签。
  const searchStarted = query !== undefined
  const normalizedLabels = React.useMemo(
    () => (searchStarted ? labels.map(({ label }) => normalizeSearchText(label)) : undefined),
    [labels, searchStarted]
  )
  const matches = React.useMemo(() => {
    if (!normalizedLabels || !query?.trim()) return labels
    const match = createNormalizedTextMatcher(query)
    return labels.filter((_, index) => match(normalizedLabels[index]))
  }, [labels, normalizedLabels, query])

  function navigate(event: React.KeyboardEvent) {
    if (
      event.nativeEvent.isComposing ||
      event.nativeEvent.keyCode === 229 ||
      event.altKey ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey
    )
      return
    if (event.key === "Enter" && event.target === input.current) {
      event.preventDefault()
      event.stopPropagation()
      if (matches.length === 1) choose(matches[0])
      else list.current?.querySelector("button")?.focus()
      return
    }
    if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return
    event.preventDefault()
    event.stopPropagation()
    const buttons = Array.from(list.current?.querySelectorAll("button") ?? [])
    const index = buttons.findIndex((button) => button === event.target)
    const next = event.key === "ArrowDown" ? index + 1 : index < 0 ? buttons.length - 1 : index - 1
    const target = buttons[next] ?? input.current
    target?.focus()
  }
  return (
    <>
      <div className="grid min-w-0 gap-2">
        <Input
          ref={input}
          type="search"
          autoComplete="off"
          spellCheck={false}
          value={query ?? ""}
          aria-label={uiText("筛选选项")}
          placeholder={uiText("输入关键词，用空格分隔")}
          onChange={(event) => {
            event.stopPropagation()
            setQuery(event.currentTarget.value)
            setLimit(batchSize)
            if (list.current) list.current.scrollTop = 0
          }}
          onKeyDown={navigate}
        />
        <p role="status" className="text-xs text-muted-foreground">
          {matches.length ? uiText("共 {0} 个选项", [matches.length]) : uiText("未找到匹配的选项")}
        </p>
      </div>
      <div
        ref={list}
        className="grid min-w-0 content-start gap-1 overflow-y-auto overscroll-contain p-1"
        onKeyDown={navigate}
      >
        {matches.slice(0, limit).map(({ id, label }) => (
          <Button
            type="button"
            key={id}
            variant="ghost"
            aria-pressed={id === selectedId}
            className="h-auto min-h-10 min-w-0 justify-start px-2 text-left whitespace-normal wrap-anywhere aria-pressed:bg-brand-soft aria-pressed:text-brand-strong"
            onClick={() => choose({ id, label })}
          >
            <span className="min-w-0 flex-1">{label}</span>
            {id === selectedId && <Check aria-hidden="true" />}
          </Button>
        ))}
        {limit < matches.length && (
          <Button
            type="button"
            variant="outline"
            onClick={() => {
              // 加载后从第一条新增结果继续，即使最后一批移除了“显示更多”按钮。
              flushSync(() => setLimit(limit + batchSize))
              list.current?.querySelectorAll("button")[limit]?.focus()
            }}
          >
            {uiText("显示更多")}
          </Button>
        )}
      </div>
    </>
  )
}
