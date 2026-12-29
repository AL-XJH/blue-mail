import type { TelegramSettings } from "./api-types"

// 投递时间和错误会独立刷新，不改变用户核对过的通知目标。
export function telegramBinding(item?: TelegramSettings) {
  return item
    ? JSON.stringify([
        item.available,
        item.configured,
        item.tokenSet,
        item.botUsername,
        item.chatId,
        item.enabled,
      ])
    : ""
}
