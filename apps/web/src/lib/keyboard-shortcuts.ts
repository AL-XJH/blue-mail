export function isComposing(event: KeyboardEvent) {
  return event.isComposing || event.keyCode === 229
}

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

const singleKeysPreference = "blue-mail:command-single-keys"

export function readSingleKeys() {
  try {
    return window.localStorage.getItem(singleKeysPreference) !== "off"
  } catch {
    return true
  }
}

export function saveSingleKeys(enabled: boolean) {
  try {
    if (enabled) window.localStorage.removeItem(singleKeysPreference)
    else window.localStorage.setItem(singleKeysPreference, "off")
  } catch {
    // The in-memory setting still works when browser storage is unavailable.
  }
}

// Inspect the path as well as the target for nested and shadow-DOM editors.
export function shortcutBlocked(event: KeyboardEvent) {
  const editor =
    'input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="textbox"], [role="searchbox"], [role="combobox"], [role="listbox"]'
  if (event.composedPath().some((node) => node instanceof Element && node.matches(editor))) {
    return true
  }
  return !!document.querySelector(
    'dialog[open], [role="dialog"], [role="alertdialog"], [role="menu"], [data-radix-popper-content-wrapper] [role="listbox"]'
  )
}
