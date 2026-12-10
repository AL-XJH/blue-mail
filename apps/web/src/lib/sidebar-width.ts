export const SIDEBAR_MIN_WIDTH = 231
export const SIDEBAR_MAX_WIDTH = 367
const SIDEBAR_DEFAULT_WIDTH = 255

const STORAGE_KEY = "blue-mail:sidebar-width"

export function getSidebarWidth(): number {
  try {
    const value = Number(window.localStorage.getItem(STORAGE_KEY))
    if (Number.isFinite(value) && value >= SIDEBAR_MIN_WIDTH && value <= SIDEBAR_MAX_WIDTH) {
      return Math.round(value)
    }
  } catch {
    // Private mode / blocked storage: fall back to the product default.
  }
  return SIDEBAR_DEFAULT_WIDTH
}

export function saveSidebarWidth(width: number): void {
  if (!Number.isFinite(width) || width < SIDEBAR_MIN_WIDTH || width > SIDEBAR_MAX_WIDTH) return
  try {
    window.localStorage.setItem(STORAGE_KEY, String(Math.round(width)))
  } catch {
    // Resizing still works for this session if storage is unavailable.
  }
}
