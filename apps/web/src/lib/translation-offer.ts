/**
 * 「要不要给这封邮件显示翻译按钮」的判断。
 *
 * 只看字母/汉字数量是不够的——纯文本邮件里一条追踪链接就有上千个字母：
 *   <https://c.gle/AGSJxQxHyhbP9QWg-81LooUkNYWws...>
 * Google 那封几乎全中文的通知，正文里塞了三条这种链接，latin 直接被撑到 1111、
 * 汉字才 122，于是被当成「英文邮件」推出了翻译按钮。
 *
 * 所以先把 URL、邮箱地址、base64/追踪令牌这些「不是人话的字母」去掉，再比较。
 * 判断按 Unicode script 分类而不是逐语言白名单：汉字、假名（含 ー）、韩文、
 * 拉丁字母、其他文字（西里尔/阿拉伯/泰文/希腊…）分别计数。中文界面下只要
 * 邮件不是汉字为主、且确实有成篇的外文文字就提供翻译入口；英文界面反过来看
 * 非拉丁文字是否占优。
 */

const ANGLED_URL = /<https?:\/\/[^\s<>\u2e80-\u9fff\uf900-\ufaff\ufe30-\ufe4f\uff00-\uffef]+>/gi
const NON_PROSE_PATTERNS: RegExp[] = [
  /\b[\w.+-]+@[\w.-]+\.[a-z]{2,}\b/gi, // 邮箱地址
  /\b(?=[a-z0-9+/]*\d)[a-z0-9+/]{24,}={0,2}\b/gi, // base64 片段、追踪令牌（必须含数字，避免误删超长英文单词）
  /\bcid:[^\s"'<>]+/gi, // 内嵌图片引用
]

const TRANSLATION_SAMPLE_CHARS = 6000

// 只统计假名字母；长音符在有假名字母时计入，间隔点等标点不参与。
const KANA_PATTERN = /(?=\p{L})[\p{Script=Hiragana}\p{Script=Katakana}]/gu
const KANA_LONG_SOUND = /[\u30fc\uff70]/g
const SCRIPT_HAN = /\p{Script=Han}/gu
const SCRIPT_HANGUL = /\p{Script=Hangul}/gu
const SCRIPT_LATIN = /\p{Script=Latin}/gu
const ALL_LETTERS = /\p{L}/gu

function stripBareUrls(value: string) {
  const starts = /https?:\/\/|\bwww\./gi
  const delimiters = /[\s<>()[\]{}\u2e80-\u9fff\uf900-\ufaff\ufe30-\ufe4f\uff00-\uffef]/g
  let offset = 0
  const parts: string[] = []
  for (let start = starts.exec(value); start; start = starts.exec(value)) {
    const closing: string[] = []
    let end = value.length
    delimiters.lastIndex = starts.lastIndex
    for (let delimiter = delimiters.exec(value); delimiter; delimiter = delimiters.exec(value)) {
      const character = delimiter[0]
      const opening = "([{".indexOf(character)
      if (opening >= 0) {
        closing.push(")]}"[opening])
        continue
      }
      if (closing.length && character === closing[closing.length - 1]) {
        closing.pop()
        continue
      }
      // 路径内配对括号属于网址；外层右括号及其后的正文留在样本中。
      end = delimiter.index
      break
    }
    parts.push(value.slice(offset, start.index), " ")
    offset = end
    starts.lastIndex = end
  }
  parts.push(value.slice(offset))
  return parts.join("")
}

function stripNonProse(value: string): string {
  let out = stripBareUrls(value.replace(ANGLED_URL, " "))
  for (const pattern of NON_PROSE_PATTERNS) {
    out = out.replace(pattern, " ")
  }
  return out
}

type ProseScripts = {
  han: number
  kana: number
  hangul: number
  latin: number
  other: number
  letters: number
}

function countProseLetters(value: string): ProseScripts {
  const prose = stripNonProse(value)
  const han = (prose.match(SCRIPT_HAN) || []).length
  const kanaLetters = (prose.match(KANA_PATTERN) || []).length
  const kana = kanaLetters ? kanaLetters + (prose.match(KANA_LONG_SOUND) || []).length : 0
  const hangul = (prose.match(SCRIPT_HANGUL) || []).length
  const latin = (prose.match(SCRIPT_LATIN) || []).length
  const letters = (prose.match(ALL_LETTERS) || []).length
  const other = Math.max(0, letters - han - kana - hangul - latin)
  return { han, kana, hangul, latin, other, letters }
}

/**
 * 中文界面：没有汉字且至少有 4 个字母 → 纯外文；有汉字时按文字类型判断是否「外文为主」：
 *  - 拉丁文：80 字母以上且超过汉字两倍（挡住只带英文签名的中文邮件）
 *  - 日文：假名 3 个以上且不少于汉字的 1/4（短信式正文「認証コード: 482913」也覆盖）
 *  - 韩文：谚文 10 个以上且不少于汉字的一半
 *  - 其他文字（西里尔/阿拉伯/泰文/希腊/希伯来…）：10 个以上且不少于汉字的一半
 * 英文界面：非拉丁文字（东亚 + 其他）20 个以上且超过拉丁字母的一半。
 */
export function shouldOfferTranslation(text: string, language: string): boolean {
  const trimmed = text.trim()
  if (!trimmed) return false
  // 先去掉链接和令牌再截取窗口：纯文本邮件开头可能整段都是追踪链接，
  // 先截断会让 6000 字符预算全部被 URL 吃掉，漏掉后面的正文。
  const sample = stripNonProse(trimmed).slice(0, TRANSLATION_SAMPLE_CHARS)
  const { han, kana, hangul, latin, other, letters } = countProseLetters(sample)
  if (language === "zh-CN" || language === "zh-TW") {
    if (han === 0) return letters >= 4
    const latinMail = latin >= 80 && latin > han * 2
    const japaneseMail = kana >= 3 && kana >= han * 0.25
    const hangulMail = hangul >= 10 && hangul >= han * 0.5
    const otherScriptMail = other >= 10 && other >= han * 0.5
    return latinMail || japaneseMail || hangulMail || otherScriptMail
  }
  if (language === "en") {
    const nonLatin = han + kana + hangul + other
    return nonLatin >= 20 && nonLatin > latin * 0.5
  }
  return false
}
