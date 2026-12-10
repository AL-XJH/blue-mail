// Profile 页面与邮件页面都会读写当前选中的邮箱，共享同一个存储键避免读写方漂移。
export const SELECTED_MAILBOX_STORAGE_KEY = "blue-mail:selected-mailbox"
