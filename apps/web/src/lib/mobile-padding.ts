// Keep each declaration in place so the sender's cascade, media queries and
// !important still decide which padding applies. The limit is set on narrow frames.
const declaration =
  /^(?:\s|\/\*[^*]*\*+(?:[^/*][^*]*\*+)*\/)*padding(-left|-right|-inline(?:-start|-end)?)?(?:\s|\/\*[^*]*\*+(?:[^/*][^*]*\*+)*\/)*:/i
const length = /^(?:0|(?:\d+\.?\d*|\.\d+)(?:px|pt|pc|in|cm|mm|q|em|rem|%))$/i
const absoluteLength = /(?:px|pt|pc|in|cm|mm|q)$/i

function cap(token: string) {
  if (!absoluteLength.test(token)) return token
  if (token.toLowerCase().endsWith("px") && parseFloat(token) <= 24) return token
  return "min(" + token + ", var(--lq-reader-padding-limit, " + token + "))"
}

function constrainDeclaration(css: string) {
  const property = declaration.exec(css)
  if (!property) return css
  const value = css.slice(property[0].length)
  const parts = Array.from(value.matchAll(/\/\*[\s\S]*?\*\/|[!/]|[^\s!/]+/g)).filter(
    ([token]) => !token.startsWith("/*")
  )
  if (parts.at(-2)?.[0] === "!" && /^important$/i.test(parts.at(-1)?.[0] || "")) parts.length -= 2
  const side = property[1]?.toLowerCase()
  if (!parts.length || parts.length > (side === "-inline" ? 2 : side ? 1 : 4)) return css
  if (!parts.every(([token]) => length.test(token))) return css
  let result = ""
  let start = 0
  for (const [i, part] of parts.entries()) {
    if (!side && parts.length > 1 && i % 2 === 0) continue
    const [token] = part
    const next = cap(token)
    if (next === token) continue
    result +=
      value.slice(start, part.index) + (!side && parts.length === 1 ? token + " " : "") + next
    start = part.index + token.length
  }
  return start ? property[0] + result + value.slice(start) : css
}

export function constrainMobilePadding(css: string, inline = false) {
  const padding = inline ? /padding/i : /padding(?!-(?:top|bottom))/i
  if (!padding.test(css)) return css
  // 只处理可能改写的长样式表；其他属性或注释中的疑似长度仍交给原解析。
  if (!inline && css.length >= 1024 && !/[.\d](?:px|pt|pc|in|cm|mm|q)/i.test(css)) return css
  const boundary =
    /\/\*[\s\S]*?(?:\*\/|$)|"(?:\\[\s\S]|[^"\\\r\n\f])*"?|'(?:\\[\s\S]|[^'\\\r\n\f])*'?|\\[\s\S]|[{};()[\]]/g
  let depth = inline ? 1 : 0
  let brackets = 0
  let customBlock = 0
  let start = 0
  let lastChange = 0
  let result = ""
  let lastDeclaration = ""
  let lastRewrite = ""
  const rewrite = (end: number) => {
    if (!depth) return
    if (inline && start < end) {
      const first = css.charCodeAt(start) | 32
      // 属性名前允许空白或注释；直接以其他 ASCII 字母开头的声明不可能是 padding。
      if (first >= 97 && first <= 122 && first !== 112) return
    }
    const raw = css.slice(start, end)
    const reusable = !inline && raw.length <= 256
    const next = reusable && raw === lastDeclaration ? lastRewrite : constrainDeclaration(raw)
    if (next === raw) return
    if (reusable) {
      lastDeclaration = raw
      lastRewrite = next
    }
    result += css.slice(lastChange, start) + next
    lastChange = end
  }
  for (const match of css.matchAll(boundary)) {
    const [token] = match
    const index = match.index
    if (token === "(" || token === "[") brackets++
    else if (token === ")" || token === "]") brackets = Math.max(brackets - 1, 0)
    if (brackets || token.length !== 1) continue
    if (token === "{" && (customBlock || /^\s*--[^:]+:/.test(css.slice(start, index)))) {
      customBlock++
    } else if (customBlock) {
      if (token === "}") customBlock--
    } else if (token === "{") {
      depth++
      start = index + 1
    } else if (token === ";" || token === "}") {
      rewrite(index)
      if (token === "}") depth = Math.max(depth - 1, 0)
      start = index + 1
    }
  }
  if (!brackets && !customBlock) rewrite(css.length)
  return result + css.slice(lastChange)
}
