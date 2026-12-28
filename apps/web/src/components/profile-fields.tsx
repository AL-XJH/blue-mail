import { type UiText, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Inbox } from "lucide-react"
import type { Mailbox } from "@/lib/api"
import { Label } from "@/components/ui/label"
import { DirectorySelect } from "@/components/ui/directory-select"

export type PendingConfirm = {
  title: UiText
  description?: UiText
  confirmText: string
  destructive?: boolean
  onConfirm: () => void
}

export function MailboxSelect({
  id,
  disabled,
  value,
  mailboxes,
  onChange,
}: {
  id?: string
  disabled?: boolean
  value: string
  mailboxes: Mailbox[]
  onChange: (value: string) => void
}) {
  useUiLanguage()

  const options = React.useMemo(
    () => [{ id: "all", address: uiText("全部邮箱") }, ...mailboxes],
    [mailboxes]
  )
  return (
    <DirectorySelect
      id={id}
      value={value}
      onValueChange={onChange}
      disabled={disabled}
      items={options}
      itemLabel={(item) => item.address}
    />
  )
}
export function Field({ label, children }: { label: string; children: React.ReactNode }) {
  useUiLanguage()
  const generatedId = React.useId()
  // 把 id 注入唯一的子输入框，让 <Label htmlFor> 建立可访问名称；子元素自带 id 时沿用。
  const child = React.isValidElement<{ id?: string }>(children) ? children : null
  const id = child?.props.id || generatedId

  return (
    <div className="space-y-2">
      <Label htmlFor={child ? id : undefined}>{uiText(label)}</Label>
      {child ? React.cloneElement(child, { id }) : children}
    </div>
  )
}
export function EmptyState({ text }: { text: string }) {
  useUiLanguage()

  return (
    <div className="flex flex-col items-center gap-3 rounded-lg border border-dashed border-border bg-muted/20 px-4 py-7 text-center text-sm leading-6 text-muted-foreground">
      <span
        aria-hidden="true"
        className="grid size-10 place-items-center rounded-lg border border-border/80 bg-card shadow-[var(--control-shadow)]"
      >
        <Inbox className="size-5" />
      </span>
      <span className="max-w-sm text-pretty wrap-anywhere">{uiText(text)}</span>
    </div>
  )
}
