// 跳转到后端返回的第三方授权地址前做兜底校验：只放行 https，
// 拒绝带用户名/密码的地址；可选限制主机白名单。校验失败返回 null。
export function safeExternalRedirectUrl(raw: string, allowedHosts?: readonly string[]) {
  let url: URL
  try {
    url = new URL(raw)
  } catch {
    return null
  }
  if (url.protocol !== "https:" || url.username || url.password) return null
  if (allowedHosts && !allowedHosts.includes(url.host)) return null
  return url.href
}

// Accept only same-origin absolute paths for post-login navigation. URL parsing
// also normalizes backslashes, which browsers treat as separators for HTTP URLs.
export function safeInternalRedirectPath(raw: string, origin: string) {
  if (!raw.startsWith("/") || raw.startsWith("//")) return null
  try {
    const url = new URL(raw, origin)
    // 路由会再次解析返回的路径。消解点段后也必须保留单个前导斜杠。
    if (url.origin !== new URL(origin).origin || url.pathname.startsWith("//")) return null
    return `${url.pathname}${url.search}${url.hash}`
  } catch {
    return null
  }
}
