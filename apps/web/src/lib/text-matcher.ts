// 希腊文 Σ 在词尾会变成 ς，前缀与完整字段需使用同一个 sigma 形态。
export function searchCaseFold(value: string) {
  return value.toLowerCase().replace(/ς/g, "σ")
}

// 仅用于本地筛选。全角键盘也能查找邮箱和权限名，不把圈号等其他符号折叠成数字。
function searchText(value: string) {
  if (/[！-～]/.test(value)) {
    value = value.replace(/[！-～]/g, (char) => String.fromCharCode(char.charCodeAt(0) - 0xfee0))
  }
  return searchCaseFold(value.normalize("NFC"))
}

// 每个关键词都须命中，允许分别出现在不同字段中。
export function createTextMatcher(query: string) {
  const terms = searchText(query).match(/\S+/g) ?? []
  return (...fields: string[]) => {
    if (!terms.length) return true
    const text = searchText(fields.join("\n"))
    return terms.every((term) => text.includes(term))
  }
}
