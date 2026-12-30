export function observeResume(refresh: () => void) {
  function onVisibilityChange() {
    if (!document.hidden) refresh()
  }
  document.addEventListener("visibilitychange", onVisibilityChange)
  window.addEventListener("pageshow", refresh)
  return () => {
    document.removeEventListener("visibilitychange", onVisibilityChange)
    window.removeEventListener("pageshow", refresh)
  }
}
