export const SIDEBAR_MIN_WIDTH = 231
export const SIDEBAR_MAX_WIDTH = 367
const SIDEBAR_DEFAULT_WIDTH = 255

const STORAGE_KEY = "blue-mail:sidebar-width"
let currentWidth = SIDEBAR_DEFAULT_WIDTH
let lastStored: string | null | undefined
let unsaved = false

function readWidth() {
  try {
    return window.localStorage.getItem(STORAGE_KEY)
  } catch {
    return undefined
  }
}

export function getSidebarWidth(): number {
  const raw = readWidth()
  if (raw === undefined) return currentWidth
  // 写入失败时跨路由沿用拖动结果。其他标签页改写或清除宽度后再采用新值。
  if (unsaved && (lastStored === undefined || raw === lastStored)) {
    lastStored = raw
    return currentWidth
  }
  unsaved = false
  lastStored = raw
  const value = Number(raw)
  currentWidth =
    value >= SIDEBAR_MIN_WIDTH && value <= SIDEBAR_MAX_WIDTH
      ? Math.round(value)
      : SIDEBAR_DEFAULT_WIDTH
  return currentWidth
}

export function saveSidebarWidth(width: number): void {
  // 面板按百分比换算回像素时，边界处可能出现小数误差。
  const pixels = Math.round(width)
  if (!Number.isFinite(pixels) || pixels < SIDEBAR_MIN_WIDTH || pixels > SIDEBAR_MAX_WIDTH) return
  currentWidth = pixels
  try {
    window.localStorage.setItem(STORAGE_KEY, String(pixels))
    lastStored = String(pixels)
    unsaved = false
  } catch {
    const raw = readWidth()
    if (raw !== undefined) lastStored = raw
    unsaved = true
  }
}
