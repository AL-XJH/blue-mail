export const DEFAULT_SITE_TITLE = "LapisMail"

// 首屏可能读到旧快照，先校验标题类型，再兼容旧版默认名称。
export function displaySiteTitle(title?: unknown) {
  const name = typeof title === "string" ? title.trim() : ""
  return !name || /^(?:email|blue[ -]?mail(?: email| 邮箱)?)$/i.test(name)
    ? DEFAULT_SITE_TITLE
    : name
}
