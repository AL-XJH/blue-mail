// With no saved theme, follow the system on both kinds of offline page.
if (typeof matchMedia === "function") {
  const offlineDark = matchMedia("(prefers-color-scheme: dark)")
  function updateOfflineScheme() {
    let saved
    try {
      saved = localStorage.getItem("blue-mail:theme")
    } catch {
      // Storage may be unavailable for the recovery document.
    }
    const dark = saved === "dark" || (saved !== "light" && offlineDark.matches)
    const root = document.documentElement
    root.classList.toggle("dark", dark)
    root.style.colorScheme = dark ? "dark" : "light"
  }
  updateOfflineScheme()
  offlineDark.addEventListener?.("change", updateOfflineScheme)
}
