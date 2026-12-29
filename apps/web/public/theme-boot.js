// 首帧之前把深色模式挂上，避免刷新时先白一下再变黑。
//
// 必须放在 <head> 里用普通 <script src> 同步加载：生产 CSP 是
// script-src 'self' ...，没有 'unsafe-inline'，内联脚本会被直接拦掉。
try {
  if (localStorage.getItem("blue-mail:theme") === "dark") {
    document.documentElement.classList.add("dark")
    document.documentElement.style.colorScheme = "dark"
  }
} catch (error) {
  /* localStorage 被禁用时忽略，跟随后续 React 初始化 */
}

// 只允许内置配色与样式名，不把存储内容当成 CSS。
try {
  const [palette, shape, contrast, motion, darkPalette] = (localStorage.getItem("blue-mail:appearance") || "").split(":")
  const { dataset } = document.documentElement
  const palettes = [
    "blue", "jade", "violet", "clay", "amber", "rose", "lagoon", "graphite",
    "pine", "cyan", "plum", "vermilion",
  ]
  if (palettes.includes(palette)) dataset.palette = palette
  if (palettes.includes(darkPalette)) {
    dataset.lightPalette = palettes.includes(palette) ? palette : "blue"
    dataset.darkPalette = darkPalette
    dataset.palette = document.documentElement.classList.contains("dark") ? darkPalette : dataset.lightPalette
  }
  if (["classic", "soft", "raised", "flat"].includes(shape)) dataset.shape = shape
  if (contrast === "more") dataset.contrast = contrast
  if (motion === "reduce") dataset.motion = motion
} catch {
  /* 保留默认配色与样式 */
}
