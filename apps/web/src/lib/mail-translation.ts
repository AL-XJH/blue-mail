import type { MailMessage, MailTranslation } from "./api-types"

type TranslationSource = Pick<MailMessage, "bodyHtml" | "bodyText" | "snippet">
type TranslationSnapshot = TranslationSource & { revision: number }

// 同一邮件刷新后正文也可能变化。只保留文本引用，避免每次渲染把大段 HTML 拼入 React key。
export function translationSnapshot(
  { bodyHtml, bodyText, snippet }: TranslationSource,
  previous?: TranslationSnapshot
): TranslationSnapshot {
  if (
    previous &&
    bodyHtml === previous.bodyHtml &&
    bodyText === previous.bodyText &&
    snippet === previous.snippet
  )
    return previous
  return { bodyHtml, bodyText, snippet, revision: (previous?.revision ?? 0) + 1 }
}

// 请求层允许空响应。先在 mutation 内校验，失败仍可重试并保留之前的有效译文。
export function requireMailTranslation(result: MailTranslation | undefined, target: string) {
  if (
    !result ||
    result.targetLanguage !== target ||
    typeof result.translatedText !== "string" ||
    !result.translatedText.trim() ||
    (result.translatedHtml !== undefined && typeof result.translatedHtml !== "string") ||
    typeof result.truncated !== "boolean" ||
    (result.provider !== undefined && result.provider !== "ai" && result.provider !== "builtin")
  )
    throw new Error("未收到有效译文，请重试。")
  return result
}
