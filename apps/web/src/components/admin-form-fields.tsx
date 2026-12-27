import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

export function Field({
  label,
  required = true,
  id,
  ...props
}: React.InputHTMLAttributes<HTMLInputElement> & { label: string }) {
  useUiLanguage()
  const generatedId = React.useId()
  const inputId = id || generatedId

  return (
    <div className="space-y-2">
      <div className="flex min-h-6 items-center">
        <Label htmlFor={inputId}>{uiText(label)}</Label>
      </div>
      <Input id={inputId} required={required} {...props} />
    </div>
  )
}
export function SelectField({
  label,
  value,
  onValueChange,
  items,
  disabled = false,
}: {
  label: string
  value: string
  onValueChange: (value: string) => void
  items: string[][]
  disabled?: boolean
}) {
  useUiLanguage()
  const triggerId = React.useId()

  return (
    <div className="space-y-2">
      <div className="flex min-h-6 items-center">
        <Label htmlFor={triggerId}>{uiText(label)}</Label>
      </div>
      <Select value={value} onValueChange={onValueChange} disabled={disabled}>
        <SelectTrigger id={triggerId}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {items.map(([value, label]) => (
            <SelectItem key={value} value={value}>
              {uiText(label)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}
