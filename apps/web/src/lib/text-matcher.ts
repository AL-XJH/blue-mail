// 每个关键词都须命中，允许分别出现在不同字段中。
export function createTextMatcher(query: string) {
  const terms = query.toLowerCase().match(/\S+/g) ?? []
  return (...fields: string[]) => {
    if (!terms.length) return true
    const text = fields.join("\n").toLowerCase()
    return terms.every((term) => text.includes(term))
  }
}
