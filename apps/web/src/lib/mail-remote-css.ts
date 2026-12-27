// CSS 允许反斜杠转义（u\72l(...)），只按字面量匹配会被绕过。这里先解码
// 一份副本做判定；实际清理只移除确实指向远程地址的引用，转义写法的请求由
// 阅读器的 CSP 兜底，但至少要让「显示远程图片」按钮出现。
const decodeCSSEscapes = (css: string) =>
  css
    .replace(/\\([0-9a-fA-F]{1,6})\s?/g, (_, hex: string) => {
      const code = parseInt(hex, 16)
      return code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : ""
    })
    .replace(/\\(.)/g, "$1")
// data:/cid:/#... 都是本地引用，不能因为出现了 url(...) 就一并删掉。
const isLocalCssReference = (value: string) => {
  const unquoted = value
    .trim()
    .replace(/^(["'])([\s\S]*)\1$/, "$2")
    .trim()
  return unquoted === "" || unquoted.startsWith("#") || /^(?:data|cid):/i.test(unquoted)
}
const findCssFunctionEnd = (css: string, open: number) => {
  let depth = 0
  let quote = ""
  for (let index = open; index < css.length; index++) {
    const char = css[index]
    if (quote) {
      if (char === "\\") index++
      else if (char === quote) quote = ""
      continue
    }
    if (char === "'" || char === '"') {
      quote = char
      continue
    }
    if (char === "\\") {
      index++
      continue
    }
    if (char === "(") depth++
    else if (char === ")") {
      depth--
      if (depth === 0) return index
    }
  }
  return -1
}
const cssImportFetchesRemote = (target: string) => {
  const trimmed = target.trim()
  if (/^url\s*\(/i.test(trimmed)) {
    const open = trimmed.indexOf("(")
    const close = findCssFunctionEnd(trimmed, open)
    if (close < 0) return true
    return !isLocalCssReference(trimmed.slice(open + 1, close))
  }
  const quoted = /^(["'])([\s\S]*?)\1/.exec(trimmed)
  return quoted ? !isLocalCssReference(quoted[2]) : true
}
// image-set 的候选可以是 url(...)，也可以是 "a.png" 1x 这样的裸字符串，
// 需要按顶层逗号分开逐个判定，否则 data URI 内部的引号会被误当成地址。
const splitCssList = (value: string) => {
  const parts: string[] = []
  let start = 0
  let depth = 0
  let quote = ""
  for (let index = 0; index < value.length; index++) {
    const char = value[index]
    if (quote) {
      if (char === "\\") index++
      else if (char === quote) quote = ""
      continue
    }
    if (char === "'" || char === '"') {
      quote = char
      continue
    }
    if (char === "(") depth++
    else if (char === ")") depth--
    else if (char === "," && depth === 0) {
      parts.push(value.slice(start, index))
      start = index + 1
    }
  }
  parts.push(value.slice(start))
  return parts
}
// 每层都会扫描一遍候选列表。异常深的嵌套按未知来源处理，避免正文渲染时
// 反复扫描同一段样式或耗尽调用栈。
const imageSetFetchesRemote = (body: string, depth = 0): boolean => {
  if (depth >= 16) return true
  return splitCssList(body).some((candidate) => {
    const trimmed = candidate.trim()
    if (!trimmed) return false
    if (/^url\s*\(/i.test(trimmed)) {
      const open = trimmed.indexOf("(")
      const close = findCssFunctionEnd(trimmed, open)
      return close < 0 || !isLocalCssReference(trimmed.slice(open + 1, close))
    }
    if (/^(?:-webkit-)?image-set\s*\(/i.test(trimmed)) {
      const open = trimmed.indexOf("(")
      const close = findCssFunctionEnd(trimmed, open)
      return close < 0 || imageSetFetchesRemote(trimmed.slice(open + 1, close), depth + 1)
    }
    const quoted = /^(["'])([\s\S]*?)\1/.exec(trimmed)
    return quoted ? !isLocalCssReference(quoted[2]) : true
  })
}
const scanCss = (css: string) => {
  let removed = false
  const next = css.replace(/@import\s+([^;]+);/gi, (match, target: string) => {
    if (!cssImportFetchesRemote(target)) return match
    removed = true
    return ""
  })
  const pattern = /(?:url|(?:-webkit-)?image-set)\s*\(/gi
  let result = ""
  let last = 0
  let match: RegExpExecArray | null
  while ((match = pattern.exec(next))) {
    const open = match.index + match[0].length - 1
    const close = findCssFunctionEnd(next, open)
    if (close < 0) break
    const body = next.slice(open + 1, close)
    const remote = /^url/i.test(match[0].trim())
      ? !isLocalCssReference(body)
      : imageSetFetchesRemote(body)
    if (remote) {
      result += next.slice(last, match.index)
      last = close + 1
      // 删掉整段函数后别把逗号留在声明里，否则同一属性剩下的本地引用也会失效。
      const separator = /^[ \t\r\n]*,/.exec(next.slice(last))
      if (separator) last += separator[0].length
      else result = result.replace(/,[ \t\r\n]*$/, "")
      removed = true
    }
    pattern.lastIndex = close + 1
  }
  result += next.slice(last)
  return { css: result, removed }
}

// null 表示没有发现远程引用。空字符串表示整段被移除，仍需替换原样式。
export function stripRemoteCss(css: string): string | null {
  // 普通行内样式没有函数、@import 或转义，直接跳过。转义可能连括号也会编码。
  const escaped = css.includes("\\")
  if (!escaped && !css.includes("(") && !css.includes("@")) return null
  const stripped = scanCss(css)
  if (stripped.removed) return stripped.css
  // 转义只用来判定是否显示提示，不能将解码结果写回。实际请求仍由 CSP 拦截。
  return escaped && scanCss(decodeCSSEscapes(css)).removed ? css : null
}
