// 首帧之前把深色模式挂上，避免刷新时先白一下再变黑。
//
// 必须放在 <head> 里用普通 <script src> 同步加载：生产 CSP 是
// script-src 'self' ...，没有 'unsafe-inline'，内联脚本会被直接拦掉。
try {
  const root = document.documentElement
  const get = key => localStorage.getItem("blue-mail:" + key)
  if (get("theme") === "dark") {
    root.classList.add("dark")
    root.style.colorScheme = "dark"
  }
  const [saved, shape, contrast, motion] = (get("appearance") || "").split(":")
  const data = root.dataset
  // 按顺序映射旧偏好，首帧只接收内置色名。
  const colors = "matcha fuji kaki kohaku sakura kon blue graphite".split(" ")
  const palette = colors["jade violet clay amber rose lagoon".split(" ").indexOf(saved)] || saved
  // blue 是群青的持久化标识，旧默认偏好直接沿用。
  data.palette = colors.includes(palette) ? palette : "blue"
  if (["classic", "soft", "raised", "flat"].includes(shape)) data.shape = shape
  if (contrast === "more") data.contrast = contrast
  if (motion === "reduce") data.motion = motion
} catch {
  /* 保留默认配色与样式 */
}
