// 手机上把「横向留白过大」的正文元素压平。关键在取 left/right 分量：
// `padding: 32px 16px` 的纵向 32px 不该触发横向清零，否则 12–16px 的正常
// 留白也被抹掉、正文贴边。1/2/3/4 值 shorthand 按 CSS 规则取左右。
const PADDING = /(?:^|;)\s*padding(?:-(left|right))?\s*:\s*([^;]+)/gi

// 邮件里的 padding 常用 em/rem/pt 写，百分比和 calc() 无法在解析阶段换算成
// 像素；em 依赖元素自身字号、rem 依赖根字号，邮件可覆盖字体大小，同样无法
// 在解析阶段确定，这类值返回 NaN，由调用方跳过，避免拿「2rem」当「32px」误判。
const LENGTH = /^([+-]?(?:\d+\.?\d*|\.\d+))(px|pt|pc|in|cm|mm|q|em|rem)?$/i
const UNIT_TO_PX: Record<string, number> = {
  px: 1,
  pt: 96 / 72,
  pc: 16,
  in: 96,
  cm: 96 / 2.54,
  mm: 96 / 25.4,
  q: 96 / 101.6,
}

function paddingLengthToPx(token: string): number {
  const match = LENGTH.exec(token)
  if (!match) return Number.NaN
  const amount = Number.parseFloat(match[1])
  const unit = (match[2] || "").toLowerCase()
  if (!unit) return amount === 0 ? 0 : Number.NaN
  if (unit === "em" || unit === "rem") return Number.NaN
  return amount * UNIT_TO_PX[unit]
}

// 保留顶层的分隔符；函数整体算一个未知长度，字符串中的分号和括号不参与解析。
function maskCssValues(css: string) {
  // 只在语法边界切片。普通行内样式直接返回，长 URL 不逐字符复制或拆分。
  const boundary = /[\\'"()]|\/\*/g
  let result = ""
  let start = 0
  let depth = 0
  let quote = ""
  let match
  while ((match = boundary.exec(css))) {
    const ch = match[0]
    if (!quote && !depth) {
      if (ch === ")") continue
      result += css.slice(start, match.index)
    }
    if (ch === "\\") {
      if (!quote && !depth) result += "?"
      boundary.lastIndex++
    } else if (quote) {
      if (ch === quote) quote = ""
    } else if (ch === "/*") {
      const end = css.indexOf("*/", boundary.lastIndex)
      if (end < 0) return result
      if (!depth) result += " "
      boundary.lastIndex = end + 2
    } else if (ch === '"' || ch === "'") {
      quote = ch
      if (!depth) result += "?"
    } else if (ch === "(") {
      if (!depth) result += "()"
      depth++
    } else {
      depth--
    }
    start = boundary.lastIndex
  }
  return depth || quote ? result : result + css.slice(start)
}

type Side = { px: number; important: boolean }
type Padding = { left?: Side; right?: Side }

function readPadding(style: string) {
  const padding: Padding = {}
  for (const match of style.matchAll(PADDING)) {
    const side = match[1]?.toLowerCase()
    const priority = /!\s*important\s*$/i
    const important = priority.test(match[2])
    const value = match[2].replace(priority, "").trim()
    if (!value) continue
    const tokens = value.split(/\s+/)
    if (tokens.length > (side ? 1 : 4)) continue
    const values = tokens.map(paddingLengthToPx)
    if (values.some((px) => px < 0)) continue
    const right = values[1] ?? values[0]
    if (side !== "left" && (important || !padding.right?.important)) {
      padding.right = { px: right, important }
    }
    if (side !== "right" && (important || !padding.left?.important)) {
      padding.left = { px: values[3] ?? right, important }
    }
  }
  return padding
}

function needsFlush(padding: Padding, threshold: number) {
  return [padding.left, padding.right].some(
    (side) => side && Number.isFinite(side.px) && side.px > threshold
  )
}

export function paddingNeedsMobileFlush(style: string, threshold = 24): boolean {
  if (!/padding/i.test(style)) return false
  return needsFlush(readPadding(maskCssValues(style)), threshold)
}

// 只处理顶层的单个 class、id、标签名。忽略媒体查询、嵌套规则和复合选择器。
const SIMPLE_SELECTOR = /^(?:[.#][A-Za-z0-9_-]+|[a-zA-Z][A-Za-z0-9]*)$/

export function mobileFlushSelectors(css: string, threshold = 24): string[] {
  if (!/padding/i.test(css)) return []
  const rules = new Map<string, Padding>()
  const source = maskCssValues(css)
  let start = 0
  let open = 0
  let depth = 0
  let nested = false
  for (let i = 0; i < source.length; i++) {
    const ch = source[i]
    if (ch === ";" && !depth) start = i + 1
    if (ch === "{") {
      if (!depth) open = i
      nested = depth > 0
      depth++
    }
    if (ch !== "}" || !depth) continue
    depth--
    if (depth) continue
    const selectorList = source.slice(start, open).trim()
    start = i + 1
    if (nested || selectorList.startsWith("@")) continue
    const next = readPadding(source.slice(open + 1, i))
    if (!next.left && !next.right) continue
    for (const raw of selectorList.split(",")) {
      const selector = raw.trim()
      if (!SIMPLE_SELECTOR.test(selector)) continue
      const padding = rules.get(selector) ?? {}
      for (const side of ["left", "right"] as const) {
        if (next[side] && (next[side].important || !padding[side]?.important)) {
          padding[side] = next[side]
        }
      }
      rules.set(selector, padding)
    }
  }
  return Array.from(rules)
    .filter(([, padding]) => needsFlush(padding, threshold))
    .map(([selector]) => selector)
}
