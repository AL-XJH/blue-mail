const THEME_TRANSITION_MS = 180
let themeTimer: number | undefined
let themeFrame: number | undefined

export function getInitialTheme() {
  try {
    return (
      localStorage.getItem("blue-mail:theme") === "dark" ||
      document.documentElement.classList.contains("dark")
    )
  } catch {
    // 存储被禁用（如 Safari 隐私模式）时按当前 DOM 状态判断，别让渲染期抛错白屏。
    return document.documentElement.classList.contains("dark")
  }
}

export function applyTheme(dark: boolean, animated = false) {
  const root = document.documentElement
  const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches
  const updateTheme = () => {
    root.classList.toggle("dark", dark)
    root.style.colorScheme = dark ? "dark" : "light"
    try {
      localStorage.setItem("blue-mail:theme", dark ? "dark" : "light")
    } catch {
      /* 存储被禁用时只保留当前会话内的主题 */
    }
  }

  // 先取消上一轮尚未执行的帧和定时器，避免同一帧内重复调用互相覆盖引用。
  if (themeFrame !== undefined) {
    window.cancelAnimationFrame(themeFrame)
    themeFrame = undefined
  }
  if (themeTimer !== undefined) {
    window.clearTimeout(themeTimer)
    themeTimer = undefined
  }

  if (!animated || reduceMotion) {
    root.classList.remove("theme-transition")
    root.style.removeProperty("--theme-fade-bg")
    updateTheme()
    return
  }

  root.style.setProperty("--theme-fade-bg", getComputedStyle(document.body).backgroundColor)
  root.classList.add("theme-transition")
  themeFrame = requestAnimationFrame(() => {
    themeFrame = undefined
    updateTheme()
    themeTimer = window.setTimeout(() => {
      root.classList.remove("theme-transition")
      root.style.removeProperty("--theme-fade-bg")
      themeTimer = undefined
    }, THEME_TRANSITION_MS)
  })
}
