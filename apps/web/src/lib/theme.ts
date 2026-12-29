const THEME_TRANSITION_MS = 180
const THEME_KEY = "blue-mail:theme"
let themeTimer: number | undefined

// 部分浏览器仍能读到旧值，但拒绝写入。此时切换路由也要保留本页的选择。
type Pending = { value: string; base: string | null | undefined }
const unsaved = new Map<string, Pending>()
function readStorage(key: string) {
  try {
    return window.localStorage.getItem(key)
  } catch {
    return undefined
  }
}

// 外观选项合存在一个键中。另一标签页只改了部分字段时，
// 保留本页其余改动；同一字段冲突以较新的存储值为准。
function mergePending(key: string, pending: Pending, raw: string | null) {
  if (pending.base === undefined || raw === pending.base) return pending.value
  if (key !== APPEARANCE_KEY || raw === null) return raw
  const base = parseAppearance(pending.base)
  const local = parseAppearance(pending.value)
  const latest = parseAppearance(raw)
  // 深色下关闭分色会把深色值提升为共用色。若另一页已更新深色，
  // 这次合并操作整体失效，不能只把旧深色写进仍独立的浅色栏。
  const supersededMerge =
    base.darkPalette && !local.darkPalette && latest.darkPalette !== base.darkPalette
  return serializeAppearance({
    palette: !supersededMerge && latest.palette === base.palette ? local.palette : latest.palette,
    darkPalette: latest.darkPalette === base.darkPalette ? local.darkPalette : latest.darkPalette,
    shape: latest.shape === base.shape ? local.shape : latest.shape,
    contrast: latest.contrast === base.contrast ? local.contrast : latest.contrast,
    motion: latest.motion === base.motion ? local.motion : latest.motion,
  })
}

// 渲染时只读快照。挂载、历史恢复和跨标签页通知时，再确认已落盘或被覆盖的字段，
// 避免远端值改回原值后，之前已解决的冲突再次出现。
type Sync = { changedKey?: string | null }
let lastAppearance: string | null | undefined
let lastTheme: string | null | undefined
function readPreference(key: string, sync?: Sync) {
  const pending = unsaved.get(key)
  const raw = readStorage(key)
  if (sync && key === APPEARANCE_KEY && raw !== undefined) lastAppearance = raw
  if (sync && key === THEME_KEY && raw !== undefined) lastTheme = raw
  if (!pending || raw === undefined) return pending?.value ?? raw
  // clear 通知也可能晚于本页编辑。有基准时按实际存储变化合并，只有无基准时才依赖通知。
  const reset =
    pending.base === undefined && (sync?.changedKey === null || sync?.changedKey === key)
  const value = reset ? raw : mergePending(key, pending, raw)
  if (sync) {
    if (value === raw || value === null) unsaved.delete(key)
    else if (pending.base !== undefined) unsaved.set(key, { value, base: raw })
  }
  return value
}

function savePreference(key: string, value: string, base?: string | null) {
  try {
    window.localStorage.setItem(key, value)
    if (key === APPEARANCE_KEY) lastAppearance = value
    if (key === THEME_KEY) lastTheme = value
    unsaved.delete(key)
    return true
  } catch {
    const raw = base === undefined ? readStorage(key) : base
    // 同时失去读写权限时保留最近确认的基准，避免延迟通知撤销本地修改。
    const previous = key === THEME_KEY ? lastTheme : lastAppearance
    unsaved.set(key, {
      value,
      base: raw !== undefined ? raw : unsaved.has(key) ? unsaved.get(key)?.base : previous,
    })
    return false
  }
}

// 只重试仍未写入的项，以免把另一标签页刚修改的其他偏好覆盖掉。
export function retryThemePreferences() {
  for (const [key, pending] of unsaved) {
    const raw = readStorage(key)
    // 读取失败时既不能盲写旧值，也不能丢掉上次可读时的合并基准。
    if (raw === undefined) continue
    const value = mergePending(key, pending, raw)
    if (value === null || value === raw) unsaved.delete(key)
    else savePreference(key, value, raw)
  }
  return unsaved.size === 0
}

export function getInitialTheme() {
  return parseTheme(readPreference(THEME_KEY))
}

function parseTheme(saved: string | null | undefined) {
  // 删掉偏好后恢复首帧默认值。只有读取失败才沿用当前页面的模式。
  return saved === undefined
    ? document.documentElement.classList.contains("dark")
    : saved === "dark"
}

function finishThemeTransition() {
  if (themeTimer === undefined) return
  window.clearTimeout(themeTimer)
  const root = document.documentElement
  root.classList.remove("theme-transition")
  root.style.removeProperty("--theme-fade-bg")
  themeTimer = undefined
}

export function prefersReducedMotion() {
  return (
    document.documentElement.dataset.motion === "reduce" ||
    window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true
  )
}

function renderTheme(dark: boolean, animated = false, preserveTransition = false) {
  const root = document.documentElement
  const scheme = dark ? "dark" : "light"
  const unchanged = root.classList.contains("dark") === dark && root.style.colorScheme === scheme
  if (unchanged && preserveTransition) return
  finishThemeTransition()

  if (unchanged) return
  if (animated && !prefersReducedMotion()) {
    // 先读取旧背景触发样式计算。只延迟清理动画，路由切换和刷新立即可见新主题。
    root.style.setProperty("--theme-fade-bg", getComputedStyle(document.body).backgroundColor)
    root.classList.add("theme-transition")
    themeTimer = window.setTimeout(finishThemeTransition, THEME_TRANSITION_MS)
  }
  root.classList.toggle("dark", dark)
  root.style.colorScheme = scheme
  // 邮箱页的明暗开关只调用 applyTheme，也要同时切换到对应配色。
  const palette = dark ? root.dataset.darkPalette : root.dataset.lightPalette
  if (palette && palette !== root.dataset.palette) root.dataset.palette = palette
}

export function applyTheme(dark: boolean, animated = false) {
  renderTheme(dark, animated)
  return savePreference(THEME_KEY, dark ? "dark" : "light")
}

// 与 public/theme-boot.js 的首帧白名单保持一致。
const APPEARANCE_KEY = "blue-mail:appearance"
export const palettes = [
  "blue",
  "jade",
  "violet",
  "clay",
  "amber",
  "rose",
  "lagoon",
  "graphite",
  "pine",
  "cyan",
  "plum",
  "vermilion",
] as const
export const shapes = ["classic", "soft", "raised", "flat"] as const
export type Appearance = {
  palette: (typeof palettes)[number]
  darkPalette?: (typeof palettes)[number]
  shape: (typeof shapes)[number]
  contrast?: "more"
  motion?: "reduce"
}
export const defaultAppearance: Appearance = { palette: "blue", shape: "classic" }

export function getAppearance(): Appearance {
  return parseAppearance(readPreference(APPEARANCE_KEY))
}

function parseAppearance(raw: string | null | undefined): Appearance {
  // 读取临时被拒时保留首帧或上次成功应用的样式。null 则表示偏好已被删除。
  const { dataset } = document.documentElement
  const [palette, shape, contrast, motion, dark] =
    raw === undefined
      ? [
          dataset.lightPalette ?? dataset.palette,
          dataset.shape,
          dataset.contrast,
          dataset.motion,
          dataset.darkPalette,
        ]
      : (raw ?? "").split(":")
  const darkPalette = palettes.find((name) => name === dark)
  return {
    palette: palettes.find((name) => name === palette) ?? defaultAppearance.palette,
    ...(darkPalette && { darkPalette }),
    ...(contrast === "more" && { contrast }),
    ...(motion === "reduce" && { motion }),
    shape: shapes.find((name) => name === shape) ?? defaultAppearance.shape,
  }
}

export function activePalette({ palette, darkPalette }: Appearance, dark: boolean) {
  return dark && darkPalette ? darkPalette : palette
}

function renderAppearance(
  next: Appearance,
  dark = document.documentElement.classList.contains("dark")
) {
  const { darkPalette, shape, contrast, motion } = next
  const { dataset } = document.documentElement
  const palette = activePalette(next, dark)
  if (darkPalette) {
    if (dataset.lightPalette !== next.palette) dataset.lightPalette = next.palette
    if (dataset.darkPalette !== darkPalette) dataset.darkPalette = darkPalette
  } else if (dataset.darkPalette) {
    delete dataset.lightPalette
    delete dataset.darkPalette
  }
  if (dataset.palette !== palette) dataset.palette = palette
  if (dataset.shape !== shape) dataset.shape = shape
  if (motion) finishThemeTransition()
  if (dataset.motion !== motion) {
    if (motion) dataset.motion = motion
    else delete dataset.motion
  }
  if (dataset.contrast !== contrast) {
    if (contrast) dataset.contrast = contrast
    else delete dataset.contrast
  }
}

function serializeAppearance(next: Appearance) {
  // 保留中间的空位，末尾未启用的字段不写入，兼容旧版的两至四段格式。
  const parts = [next.palette, next.shape, next.contrast, next.motion, next.darkPalette]
  while (parts.length > 2 && parts.at(-1) === undefined) parts.pop()
  return parts.join(":")
}

// 只改一个字段时必须先读到完整偏好。读取被拒时仅预览，并沿用首次编辑前的
// 基准，避免直接写入或稍后重试时覆盖其他标签页对不同字段的修改。
export function patchAppearance(
  patch: Partial<Appearance> | ((current: Appearance) => Partial<Appearance>)
) {
  const raw = readStorage(APPEARANCE_KEY)
  const pending = unsaved.get(APPEARANCE_KEY)
  const snapshot =
    pending && raw !== undefined
      ? mergePending(APPEARANCE_KEY, pending, raw)
      : (pending?.value ?? raw)
  const current = parseAppearance(snapshot)
  const next = { ...current, ...(typeof patch === "function" ? patch(current) : patch) }
  const value = serializeAppearance(next)
  renderAppearance(next)
  if (raw !== undefined) return savePreference(APPEARANCE_KEY, value, raw)
  // 脚本首帧之后存储就不可读时，只能以当时的根元素为基准。
  let base = lastAppearance
  if (pending) base = pending.base
  else if (base === undefined) {
    const initial = serializeAppearance(current)
    base = initial === serializeAppearance(defaultAppearance) ? null : initial
  }
  unsaved.set(APPEARANCE_KEY, { value, base })
  return false
}

export function applyAppearance(next: Appearance) {
  renderAppearance(next)
  return savePreference(APPEARANCE_KEY, serializeAppearance(next))
}

export function getThemePreferences() {
  return readThemePreferences()
}

function readThemePreferences(sync?: Sync) {
  return {
    appearance: parseAppearance(readPreference(APPEARANCE_KEY, sync)),
    dark: parseTheme(readPreference(THEME_KEY, sync)),
    saved: !unsaved.size,
  }
}

// 另一项偏好可能已由其他标签页改写，但 storage 事件尚未到达。控件和页面
// 使用同一份快照，重复通知也不应提前结束刚启动的模式过渡。
export function syncThemePreferences(sync: Sync = {}) {
  const next = readThemePreferences(sync)
  renderAppearance(next.appearance, next.dark)
  renderTheme(next.dark, false, true)
  return next
}

type AppearanceListener = (next: ReturnType<typeof getThemePreferences>) => void
const watchers = new Set<{ onChange?: AppearanceListener }>()

// 全局效果与个人中心选择器共用一次存储读取与根元素更新。邮件页自行管理深色开关，
// 只有同步完整偏好的订阅者存在时才跟随其他标签页的深色设置。
function syncAppearance(sync: Sync) {
  let next: ReturnType<typeof getThemePreferences> | undefined
  for (const { onChange } of watchers) {
    if (onChange) onChange((next ??= syncThemePreferences(sync)))
  }
  if (!next) renderAppearance(parseAppearance(readPreference(APPEARANCE_KEY, sync)))
}

function onPageShow() {
  syncAppearance({})
}

function onStorage(event: StorageEvent) {
  const { key } = event
  if (key !== null && key !== APPEARANCE_KEY && key !== THEME_KEY) return
  if (key === THEME_KEY && !Array.from(watchers).some(({ onChange }) => onChange)) return
  try {
    const storage = window.localStorage
    if (event.storageArea && event.storageArea !== storage) return
  } catch {
    return
  }
  syncAppearance({ changedKey: key })
}

export function watchAppearance(onChange?: AppearanceListener) {
  const watcher = { onChange }
  watchers.add(watcher)
  if (watchers.size === 1) {
    window.addEventListener("storage", onStorage)
    window.addEventListener("pageshow", onPageShow)
  }
  if (onChange) onChange(syncThemePreferences())
  else if (watchers.size === 1) syncAppearance({})
  return () => {
    if (!watchers.delete(watcher) || watchers.size) return
    window.removeEventListener("storage", onStorage)
    window.removeEventListener("pageshow", onPageShow)
  }
}
