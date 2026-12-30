import { createDisplayPreference } from "@/lib/display-preference"
import { isComposing } from "@/lib/utils"

export function keyboardShortcut(event: KeyboardEvent) {
  if (event.defaultPrevented || isComposing(event) || event.altKey) return
  if (event.ctrlKey || event.metaKey) {
    if (!event.shiftKey && event.ctrlKey !== event.metaKey && event.key.toLowerCase() === "k")
      return "palette"
    return
  }
  if (event.key === "?" || (event.shiftKey && event.key === "/")) return "help"
  if (event.shiftKey) return
  if (event.key === "/") return "search"
  if (event.key.toLowerCase() === "c") return "compose"
}

// 保留原有存储格式，关闭写 off，开启删除该键。列表和面板共享同一份快照。
const singleKeys = createDisplayPreference(
  "blue-mail:command-single-keys",
  "blue-mail:command-single-keys",
  (raw) => (raw === "off" ? "off" : "on"),
  "on"
)

export function useSingleKeys() {
  return singleKeys.useValue() === "on"
}

export function saveSingleKeys(enabled: boolean) {
  singleKeys.set(enabled ? "on" : "off")
}

export function focusMailSearch(event: KeyboardEvent, input?: HTMLInputElement | null) {
  if (
    !input ||
    event.repeat ||
    document.activeElement !== event.target ||
    input.closest('[inert], [hidden], [aria-hidden="true"], [data-composing]')
  )
    return
  input.focus({ preventScroll: true })
  if (document.activeElement !== input) return
  event.preventDefault()
  input.select()
}

// Inspect the path as well as the target for nested and shadow-DOM editors.
export function shortcutBlocked(event: KeyboardEvent) {
  const editor =
    'input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="textbox"], [role="searchbox"], [role="combobox"], [role="listbox"]'
  if (event.composedPath().some((node) => node instanceof Element && node.matches(editor))) {
    return true
  }
  return !!document.querySelector(
    'dialog[open], [role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"]'
  )
}
