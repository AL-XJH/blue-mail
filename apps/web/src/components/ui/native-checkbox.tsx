import type { ChangeEventHandler } from "react"

// The recovery screen must work even if the form or Radix chunks failed to load.
export function NativeCheckbox({ onChange }: { onChange: ChangeEventHandler<HTMLInputElement> }) {
  return (
    <input
      type="checkbox"
      autoComplete="off"
      className="size-4 shrink-0 accent-brand focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
      onChange={onChange}
    />
  )
}
