import * as React from "react"

export type DisplayMode = "detailed" | "compact"

const DISPLAY_MODE_KEY = "blue-mail:display-mode"
const DISPLAY_MODE_EVENT = "blue-mail:display-mode"

function getInitialDisplayMode(): DisplayMode {
  if (typeof window === "undefined") return "detailed"
  try {
    return window.localStorage.getItem(DISPLAY_MODE_KEY) === "compact" ? "compact" : "detailed"
  } catch {
    /* Storage may be unavailable. */
    return "detailed"
  }
}

function setStoredDisplayMode(mode: DisplayMode) {
  if (typeof window === "undefined") return
  try {
    window.localStorage.setItem(DISPLAY_MODE_KEY, mode)
  } catch {
    /* Storage may be unavailable. */
  }
  try {
    window.dispatchEvent(new CustomEvent(DISPLAY_MODE_EVENT, { detail: mode }))
  } catch {
    /* Event dispatch may be unavailable. */
  }
}

export function useDisplayMode() {
  const [displayMode, setDisplayModeState] = React.useState<DisplayMode>(getInitialDisplayMode)
  React.useEffect(() => {
    function sync() {
      setDisplayModeState(getInitialDisplayMode())
    }
    window.addEventListener("storage", sync)
    window.addEventListener(DISPLAY_MODE_EVENT, sync)
    return () => {
      window.removeEventListener("storage", sync)
      window.removeEventListener(DISPLAY_MODE_EVENT, sync)
    }
  }, [])
  const setDisplayMode = React.useCallback((mode: DisplayMode) => {
    setStoredDisplayMode(mode)
    setDisplayModeState(mode)
  }, [])
  return [displayMode, setDisplayMode] as const
}
