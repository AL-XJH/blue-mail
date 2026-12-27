export function withPrefix(subject: string, prefix: "Re:" | "Fwd:") {
  const pattern =
    prefix === "Re:"
      ? /^(?:(?:re|回复|答复|回覆)\s*[:：]\s*)+/i
      : /^(?:(?:fwd?|转发|轉寄|轉發)\s*[:：]\s*)+/i
  return prefix + " " + subject.trim().replace(pattern, "")
}

// 单行 input 在触发 change 前就会删除换行。粘贴和回填时提前展开折行，
// 同时保留用户在单行内有意输入的连续空格。
export function singleLineSubject(value: string) {
  return value.replace(/[ \t\r\n\u2028\u2029]+/g, (space) => (/[^ ]/.test(space) ? " " : space))
}
