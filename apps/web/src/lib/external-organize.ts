import {
  EXTERNAL_MIRROR_PREFIX,
  isArchiveFolder,
  isSpamFolder,
  isTrashFolder,
  mailFolderParts,
} from "./mail-format"

// 外部导入件只能留在该账号的镜像文件夹里（后端 handleMove 会拒绝其它目标，
// 否则外部视图按 folder_id 过滤后邮件直接“消失”）。前端能提供的移动目标是本地
// 系统文件夹，后端按角色名解析成镜像；账号没有对应角色时（Gmail / QQ 都没有
// \Archive），点了必然 400。这里统一按“该账号远端文件夹里真实存在的角色”判断，
// 避免在菜单里摆一排必失败的动作。
const externalMoveRoles = ["inbox", "archive", "spam", "trash"] as const
const EXTERNAL_ACCOUNT_FALLBACK_NAME = "外部邮箱"

export function externalRoleSet(items: { role?: string }[] | undefined): Set<string> {
  const roles = new Set<string>()
  for (const item of items || []) {
    const role = (item.role || "").trim().toLowerCase()
    if (role) roles.add(role)
  }
  return roles
}

export function externalMoveTargetAllowed(
  folderRole: string | undefined,
  roles: ReadonlySet<string>,
  currentRole = ""
): boolean {
  const role = (folderRole || "").trim().toLowerCase()
  if (!role || !roles.has(role)) return false
  // 目标角色就是邮件当前所在的角色时，后端按角色解析回同一个镜像文件夹，
  // 整条移动是 no-op（旧版还会返回 200 弹「已移动」）。菜单里不该提供它。
  if (currentRole && role === currentRole.trim().toLowerCase()) return false
  return (externalMoveRoles as readonly string[]).includes(role)
}

// externalMirrorRole 识别「外部 · Gmail · 收件箱」这类镜像文件夹的名字对应的
// 系统角色。只认规范镜像名（含 .134 之前的旧格式），普通本地文件夹交给名称比较处理。
export function externalMirrorRole(folderName: string): string {
  const { mirrored, leaf } = mailFolderParts(folderName)
  if (!mirrored) return ""
  if (isTrashFolder(folderName)) return "trash"
  if (isSpamFolder(folderName)) return "spam"
  if (isArchiveFolder(folderName)) return "archive"
  if (leaf === "inbox" || leaf === "收件箱") return "inbox"
  return ""
}

export function externalActionAllowed(
  action: "archive" | "trash" | "spam",
  folderName: string,
  roles: ReadonlySet<string>
): boolean {
  // 取消归档 / 移出回收站 / 移出垃圾邮件都是移回收件箱，需要 Inbox 镜像。
  const target =
    action === "archive"
      ? isArchiveFolder(folderName)
      : action === "trash"
        ? isTrashFolder(folderName)
        : isSpamFolder(folderName)
  if (target) return roles.has("inbox")
  return roles.has(action)
}

// 外部视图的 currentFolder 是远端原名（[Gmail]/已删除邮件、Deleted Messages…），
// 而 isTrashFolder/isSpamFolder/isArchiveFolder 只把「外部 · 账号 · 名字」这种
// 镜像名当系统文件夹。批量动作若直接拿远端原名判断，回收站里的「删除」会被
// 当成「移入回收站」（后端实际永久删除），批量菜单也会显示错方向。
// 这里按角色/后端翻译过的 displayName 合成等价镜像名，让前后端口径一致。
export function externalBulkFolderName(
  accountName: string,
  folder: { role?: string; name?: string; displayName?: string } | undefined
): string {
  const roleLeaf: Record<string, string> = {
    inbox: "收件箱",
    archive: "归档",
    spam: "垃圾邮件",
    trash: "已删除邮件",
  }
  const role = (folder?.role || "").trim().toLowerCase()
  const leaf =
    (Object.hasOwn(roleLeaf, role) ? roleLeaf[role] : "") ||
    (folder?.displayName || folder?.name || "").split("/").filter(Boolean).pop() ||
    ""
  const account = accountName.trim() || EXTERNAL_ACCOUNT_FALLBACK_NAME
  return `${EXTERNAL_MIRROR_PREFIX}${account} · ${leaf}`
}
