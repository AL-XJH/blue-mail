import { getInitialLanguage, uiText } from "@/lib/language"

export function folderLabel(folder: string) {
  const labels: Record<string, string> = {
    Inbox: "收件箱",
    Sent: "已发送",
    Drafts: "草稿箱",
    Archive: "归档",
    Spam: "垃圾邮件",
    Trash: "回收站",
  }
  return labels[folder] ? uiText(labels[folder]) : folder
}

export function formatDateTime(value: string) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString(getInitialLanguage())
}
