/**
 * 「要不要给这封邮件显示翻译按钮」的判断。
 *
 * 只看字母/汉字数量是不够的——纯文本邮件里一条追踪链接就有上千个字母：
 *   <https://c.gle/AGSJxQxHyhbP9QWg-81LooUkNYWws...>
 * Google 那封几乎全中文的通知，正文里塞了三条这种链接，latin 直接被撑到 1111、
 * 汉字才 122，于是被当成「英文邮件」推出了翻译按钮。
 *
 * 所以先把 URL、邮箱地址、base64/追踪令牌这些「不是人话的字母」去掉，再比较。
 */

const NON_PROSE_PATTERNS: RegExp[] = [
  // URL 只按 ASCII 字符匹配，遇到中文或全角标点立即停止，避免吞掉紧邻链接的正文。
  /<https?:\/\/[^\s<>\u2e80-\u9fff\uf900-\ufaff\ufe30-\ufe4f\uff00-\uffef]+>/gi, // 纯文本邮件里的 <https://...>
  /https?:\/\/[^\s<>\u2e80-\u9fff\uf900-\ufaff\ufe30-\ufe4f\uff00-\uffef]+/gi, // 裸链接
  /\bwww\.[^\s<>\u2e80-\u9fff\uf900-\ufaff\ufe30-\ufe4f\uff00-\uffef]+/gi,
  /\b[\w.+-]+@[\w.-]+\.[a-z]{2,}\b/gi, // 邮箱地址
  /\b(?=[a-z0-9+/]*\d)[a-z0-9+/]{24,}={0,2}\b/gi, // base64 片段、追踪令牌（必须含数字，避免误删超长英文单词）
  /\bcid:[^\s"'<>]+/gi, // 内嵌图片引用
]

const TRANSLATION_SAMPLE_CHARS = 6000

// 日语假名：平假名、片假名、片假名扩展与半角片假名。汉字与假名在 CJK 区间重叠，
// 只数汉字会把日文邮件当成中文邮件，所以假名必须单独计数。
const KANA_PATTERN = /[\u3040-\u30ff\u31f0-\u31ff\uff66-\uff9f]/g

function stripNonProse(value: string): string {
  let out = value
  for (const pattern of NON_PROSE_PATTERNS) {
    out = out.replace(pattern, " ")
  }
  return out
}

function countProseLetters(value: string): { cjk: number; latin: number; kana: number } {
  const prose = stripNonProse(value)
  const cjk = (prose.match(/[\u4e00-\u9fff]/g) || []).length
  const kana = (prose.match(KANA_PATTERN) || []).length
  const latin = (prose.match(/[A-Za-z]/g) || []).length
  return { cjk, latin, kana }
}

/**
 * 界面语言是中文时：去掉链接后仍有 80 个以上字母且超过汉字两倍（英文等拉丁文邮件），
 * 或假名达到 6 个且不少于汉字的一半（日文邮件）才认为主要不是中文；
 * 英文界面反向判断，东亚文字（汉字 + 假名）一起计数。
 */
export function shouldOfferTranslation(text: string, language: string): boolean {
  const trimmed = text.trim()
  if (!trimmed) return false
  // 先去掉链接和令牌再截取窗口：纯文本邮件开头可能整段都是追踪链接，
  // 先截断会让 6000 字符预算全部被 URL 吃掉，漏掉后面的正文。
  const sample = stripNonProse(trimmed).slice(0, TRANSLATION_SAMPLE_CHARS)
  const { cjk, latin, kana } = countProseLetters(sample)
  if (language === "zh-CN" || language === "zh-TW") {
    const latinMail = latin >= 80 && latin > cjk * 2
    // 正常日文假名数多于或接近汉字数；短信类通知（認証コード: 482913 有効期限10分）
    // 假名偏少，给一条更低的兜底但要求假名占比不低，避免中文夹日语词误判。
    const japaneseMail = (kana >= 6 && kana >= cjk * 0.5) || (kana >= 3 && kana >= cjk * 0.25)
    return latinMail || japaneseMail
  }
  if (language === "en") {
    const eastAsian = cjk + kana
    return eastAsian >= 20 && eastAsian > latin * 0.5
  }
  return false
}
