// 验证码识别。
//
// 旧实现是「含关键词的那一行里找第一个 4-8 位数字」。遇到营销邮件就完蛋：
// NVIDIA 的新闻邮件整封正文是一行 2600 字的段落，里面有 "promo code PERPLEXITYRTX"，
// 也有 "GeForce 8800 GTX"，于是 8800 被当成验证码。
//
// 改成「关键词后面一小段窗口内」取值：真验证码永远紧跟在关键词后面
// （验证码：857149 / code is 638204 / passcode 5521），而营销文里的数字离关键词很远。
const VERIFICATION_KEYWORD =
  /(验证码|校验码|动态码|安全码|确认码|绑定确认|输入以下数字|填写以下数字|输入此数字|一次性(?:代码|密码|验证码|口令)|临时(?:代码|密码|验证码|口令)|登录(?:代码|密码|码)|认证代码|verification\s*code|verify\s*code|confirmation\s*code|single[\s-]?use\s*code|security\s*code|login\s*code|sign[\s-]?in\s*code|authentication\s*code|passcode|認証コード|確認コード|セキュリティコード|ログインコード|サインインコード|ワンタイム(?:パスワード|コード)|一時(?:パスワード|コード|認証コード|確認コード|ログインコード)|コード|one[\s-]?time\s*(?:code|password)|\botp\b|\bcode\b)/gi

// 有些服务把说明写成一句话，验证码放在句末：
// "Please enter the code to verify your account. 264248"
// 通用窗口只有 24 字，够不到句末数字；只在明确的
// enter ... code ... verify/account 结构里放宽窗口，避免营销邮件误判。
const VERIFICATION_INSTRUCTION =
  /\b(?:enter|input|type|use|submit)\b[^\n]{0,40}?\bcode\b[^\n]{0,80}?\b(?:verify|verification|confirm|account|login|sign[\s-]?in)\b[^\n]{0,40}?\b(\d{3,4}\s*[-–—]\s*\d{3,4}|\d{4,8})(?=[A-Za-z]|\b)/i

// 验证码在关键词前面：「128419 is your Altare confirmation code」。
const VERIFICATION_CODE_FIRST =
  /\b(\d{3,4}\s*[-–—]\s*\d{3,4}|\d{4,8})\b[^\n]{0,48}?\b(?:confirmation|verification|security|login|sign[\s-]?in|authentication|access|one[\s-]?time|validation)\s+code\b/i

// 保留通用的「Your code is …」，排除优惠码、邮编、错误码等业务编号。
const NON_VERIFICATION_CODE =
  /(?:promo(?:tional|tion)?|coupon|discount|\bzip|\bpostal|\berror|\bqr)\s+code\s*[:：]?\s*$|(?:クーポン|プロモ(?:ーション)?|割引|紹介|招待|キャンペーン|ポイント|ギフト|特典|商品|シリアル|郵便|エラー|二次元)\s*コード\s*[:：]?\s*$/i

function hasVerificationKeyword(line: string): boolean {
  VERIFICATION_KEYWORD.lastIndex = 0
  let keyword: RegExpExecArray | null
  while ((keyword = VERIFICATION_KEYWORD.exec(line))) {
    if (!NON_VERIFICATION_CODE.test(line.slice(0, keyword.index + keyword[0].length))) {
      VERIFICATION_KEYWORD.lastIndex = 0
      return true
    }
  }
  return false
}

// 关键词之后最多看这么多个字符
const VERIFICATION_WINDOW = 24

// 独立成行的验证码：Spaceship 这类模板把码单独放一行、与「临时验证码」那句
// 隔了上百字符，24 字窗口够不到（实测 e24df7）。关键词之后最多再看 8 行。
const VERIFICATION_STANDALONE_LINES = 8
const STANDALONE_CODE = /^[0-9A-Za-z]{4,8}$|^[0-9A-Za-z]{3,4}[-–—][0-9A-Za-z]{3,4}$/

// URL 参数里的数字不算验证码（?code=8800 / /8800.html）。只有紧挨着分隔符、
// 且确实处在 URL 上下文里时才跳过，避免漏掉 "验证码=857149"、"code-1234"。
const GLUE_CHARS = "/=-_.%&?"

function inAddressOrUrl(line: string, index: number): boolean {
  // 用户名、加号别名和域名都可能含有独立的数字段。仅检查当前地址，
  // 避免后面的联系邮箱让前面真正的验证码失效。
  if (/^[a-z0-9._%+-]+@/i.test(line.slice(index)) || /@[a-z0-9.-]*$/i.test(line.slice(0, index))) {
    return true
  }
  if (index <= 0 || !GLUE_CHARS.includes(line[index - 1])) return false
  const tokenPrefix = line.slice(0, index).match(/[^\s<>"'()]+$/)?.[0] ?? ""
  if (
    /(?:[a-z][a-z0-9+.-]*:\/\/|www\.|[?&]|%[0-9a-f]{2}|^\/)/i.test(tokenPrefix) ||
    /^[^\s/]+\.[a-z]{2,}\//i.test(tokenPrefix)
  ) {
    return true
  }
  return line[index - 1] === "/" && /\.(?:html?|php|aspx?|jsp)(?:[/?#]|$)/i.test(line.slice(index))
}

function codeInWindow(line: string, start: number): string {
  const rest = line.slice(start)
  let match: RegExpExecArray | null
  // "Grok sign-in code: 501-126" 这类用连字符分组、每组 3~4 位的验证码，
  // 必须先于裸数字匹配，否则 1234-5678 会被截成 1234。
  const grouped = /\b(\d{3,4}\s*[-–—]\s*\d{3,4})(?=[A-Za-z]|\b)/g
  while ((match = grouped.exec(rest))) {
    if (Array.from(rest.slice(0, match.index)).length > VERIFICATION_WINDOW) break
    if (!inAddressOrUrl(line, start + match.index)) return match[1].replace(/\s*[-–—]\s*/g, "-")
  }
  const numeric = /\b(\d{4,8})(?=[A-Za-z]|\b)/g
  while ((match = numeric.exec(rest))) {
    if (Array.from(rest.slice(0, match.index)).length > VERIFICATION_WINDOW) break
    if (
      /(?:^|[^0-9])$/.test(rest.slice(0, match.index)) &&
      rest[match.index + match[0].length] === "-"
    ) {
      continue
    }
    if (!inAddressOrUrl(line, start + match.index)) return match[1]
  }
  // 常见的字母+数字分组码，如 ABC-123 / A1B-2C3。
  const groupedMixed = /\b(?=[A-Za-z0-9-]*\d)([A-Za-z0-9]{3,4}[-–—][A-Za-z0-9]{3,4})\b/g
  while ((match = groupedMixed.exec(rest))) {
    if (Array.from(rest.slice(0, match.index)).length > VERIFICATION_WINDOW) break
    if (!inAddressOrUrl(line, start + match.index)) return match[1]
  }
  const mixed = /\b(?=[A-Za-z]*\d)([0-9A-Za-z]{5,8})\b/g
  while ((match = mixed.exec(rest))) {
    if (Array.from(rest.slice(0, match.index)).length > VERIFICATION_WINDOW) break
    if (!inAddressOrUrl(line, start + match.index)) return match[1]
  }
  return ""
}

function standaloneCode(line: string): string {
  const trimmed = line.trim().replace(/^[*·•\-—|]+|[*·•\-—|]+$/g, "")
  if (!STANDALONE_CODE.test(trimmed)) return ""
  const digits = (trimmed.match(/\d/g) || []).length
  if (digits === 0) return ""
  const letters = (trimmed.match(/[A-Za-z]/g) || []).length
  if (letters === 0 && trimmed.length < 5) return ""
  return trimmed
}

// 正文优先、主题兜底：主题里常出现日期、期号这类数字，
// 真正的验证码基本都在正文那句「验证码：xxxx」里。
export function extractVerificationCode(subject: string, text: string): string {
  const body = `${text || ""}\n${subject || ""}`.trim()
  if (!body) return ""
  let keywordLine = -1
  const lines = body.split(/\r?\n/)
  for (let index = 0; index < lines.length; index += 1) {
    const line = lines[index]
    if (hasVerificationKeyword(line)) keywordLine = index
    if (!/\d/.test(line)) continue
    const instruction = line.match(VERIFICATION_INSTRUCTION)
    if (instruction) {
      const codeIndex = (instruction.index ?? 0) + instruction[0].length - instruction[1].length
      if (
        !inAddressOrUrl(line, codeIndex) &&
        !NON_VERIFICATION_CODE.test(line.slice(0, codeIndex))
      ) {
        return instruction[1]
      }
    }
    const codeFirst = line.match(VERIFICATION_CODE_FIRST)
    if (
      codeFirst &&
      !inAddressOrUrl(line, codeFirst.index ?? 0) &&
      !NON_VERIFICATION_CODE.test(line.slice(0, codeFirst.index))
    ) {
      return codeFirst[1]
    }
    VERIFICATION_KEYWORD.lastIndex = 0
    let keyword: RegExpExecArray | null
    while ((keyword = VERIFICATION_KEYWORD.exec(line))) {
      if (NON_VERIFICATION_CODE.test(line.slice(0, keyword.index + keyword[0].length))) continue
      const start = keyword.index + keyword[0].length
      const code = codeInWindow(line, start)
      if (code) return code
    }
    if (
      keywordLine >= 0 &&
      index > keywordLine &&
      index - keywordLine <= VERIFICATION_STANDALONE_LINES
    ) {
      const code = standaloneCode(line)
      if (code) return code
    }
  }
  return ""
}
