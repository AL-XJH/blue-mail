export const DEFAULT_SITE_TITLE = "LapisMail"

// 兼容旧版服务端和本地缓存的默认标题，保留站点自定义名称。
export function displaySiteTitle(title?: string) {
  return !title?.trim() || /^blue[ -]?mail(?: email| 邮箱)?$/i.test(title.trim())
    ? DEFAULT_SITE_TITLE
    : title
}
