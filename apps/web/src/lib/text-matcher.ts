// 仅用于本地筛选。全角键盘也能查找邮箱和权限名，不把圈号等其他符号折叠成数字。
export function normalizeSearchText(value: string) {
  if (/[！-～]/.test(value)) {
    value = value.replace(/[！-～]/g, (char) => String.fromCharCode(char.charCodeAt(0) - 0xfee0))
  }
  return value.normalize("NFC").toLowerCase()
}

function searchTerms(query: string) {
  return normalizeSearchText(query).match(/\S+/g) ?? []
}

// 重复筛选同一批条目时，调用方可先用 normalizeSearchText 准备字段。
export function createNormalizedTextMatcher(query: string) {
  const terms = searchTerms(query)
  return (text: string) => terms.every((term) => text.includes(term))
}

// 每个关键词都须命中，允许分别出现在不同字段中。
export function createTextMatcher(query: string) {
  const terms = searchTerms(query)
  return (...fields: string[]) => {
    if (!terms.length) return true
    const text = normalizeSearchText(fields.join("\n"))
    return terms.every((term) => text.includes(term))
  }
}
