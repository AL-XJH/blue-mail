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
  const current = revision
  const image = new Image()
  const source = "/api/favicon.ico"
  image.onload = () => {
    if (revision === current) setSiteIcon(true, source)
  }
  image.onerror = () => {
    if (revision === current) setSiteIcon(false)
  }
  image.src = source
  return () => {
    image.onload = image.onerror = null
  }
}
