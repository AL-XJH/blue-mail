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
