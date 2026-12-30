import * as React from "react"
import { isComposing } from "@/lib/utils"

type InputModality = "keyboard" | "pointer"

/**
 * Tracks whether focus came from the keyboard or a pointer.
 * Only navigation keys may switch to the keyboard modality: Chromium would
 * otherwise make the already-focused mail row match :focus-visible and paint
 * a blue ring just because the user pressed a character key or shortcut.
 */
export function InputModalitySync() {
  React.useEffect(() => {
    const root = document.documentElement
    const setModality = (value: InputModality) => {
      if (root.dataset.input !== value) root.dataset.input = value
    }
    const onPointerDown = () => setModality("pointer")
    const navigationKeys = new Set([
      "Tab",
      "ArrowUp",
      "ArrowDown",
      "ArrowLeft",
      "ArrowRight",
      "Home",
      "End",
      "PageUp",
      "PageDown",
      "F6",
      "Enter",
      " ",
      "Escape",
    ])
    const onKeyDown = (event: KeyboardEvent) => {
      if (!navigationKeys.has(event.key) || isComposing(event)) return
      setModality("keyboard")
    }

    if (!root.dataset.input) setModality("keyboard")
    window.addEventListener("pointerdown", onPointerDown, true)
    window.addEventListener("keydown", onKeyDown, true)
    return () => {
      window.removeEventListener("pointerdown", onPointerDown, true)
      window.removeEventListener("keydown", onKeyDown, true)
    }
  }, [])

  return null
}
