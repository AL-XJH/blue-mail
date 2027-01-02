// The HTML requests the configured icon first. A 204 cannot decode as an
// image, so enable the packaged fallback only after the probe fails.
let revision = 0
export function setSiteIcon(custom: boolean, source = "/api/favicon.ico?v=" + Date.now()) {
  revision++
  const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
  if (!icon) return
  for (const alternate of document.querySelectorAll<HTMLLinkElement>("link[data-default-icon]")) {
    alternate.rel = custom ? "" : "icon"
  }
  const href = custom ? source : "/favicon.ico"
  if (icon.getAttribute("href") !== href) icon.href = href
}

export function watchSiteIcon() {
  let current = revision
  let image: HTMLImageElement | undefined
  let retryable = false
  function clearProbe() {
    if (image) image.onload = image.onerror = null
  }
  function probe(source: string) {
    clearProbe()
    retryable = false
    image = new Image()
    image.onload = () => {
      if (revision !== current) return
      setSiteIcon(true, source)
      current = revision
    }
    image.onerror = () => {
      if (revision !== current) return
      setSiteIcon(false)
      current = revision
      retryable = true
    }
    image.src = source
  }
  function retry() {
    // 自己切换回退图标可以重试；管理员的后续修改始终优先。
    if (retryable && revision === current) probe("/api/favicon.ico?v=" + Date.now())
  }
  probe("/api/favicon.ico")
  window.addEventListener("online", retry)
  return () => {
    clearProbe()
    window.removeEventListener("online", retry)
  }
}
