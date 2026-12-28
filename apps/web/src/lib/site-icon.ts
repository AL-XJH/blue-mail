// A missing upload is a successful 204. Only replace the packaged icons once
// an actual ICO has decoded, and ignore a late probe after an admin write.
let revision = 0
export function setSiteIcon(custom: boolean, source = "/api/favicon.ico?v=" + Date.now()) {
  revision++
  const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
  if (!icon) return
  for (const alternate of document.querySelectorAll<HTMLLinkElement>("link[data-default-icon]")) {
    alternate.rel = custom ? "" : "icon"
  }
  icon.href = custom ? source : "/favicon.ico"
}

export function watchSiteIcon() {
  const current = revision
  const image = new Image()
  image.onload = () => {
    if (revision === current) setSiteIcon(true, image.src)
  }
  image.src = "/api/favicon.ico"
  return () => {
    image.onload = null
  }
}
