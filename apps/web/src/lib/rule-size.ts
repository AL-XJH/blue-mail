// 与服务端 parseRuleSizeValue 一致，后缀按 1024 进制换算，结果必须能存入 int64。
const maxBytes = (1n << 63n) - 1n

export function parseRuleSizeBytes(input: string): bigint | null {
  // 表单先调用 trim，服务端再按 Unicode White_Space 去除首尾空白。
  const match =
    /^\p{White_Space}*([+-]?)([0-9]+)(?:\p{White_Space}*([kmg]b?|b))?\p{White_Space}*$/iu.exec(
      input.trim()
    )
  if (!match) return null
  // 先限制有效位数，避免将粘贴进来的超长整数直接交给 BigInt。
  const digits = match[2].replace(/^0+/, "")
  if (!digits) return 0n
  if (match[1] === "-" || digits.length > 19) return null
  const unit = match[3]?.[0].toLowerCase()
  const multiplier =
    unit === "g" ? 1024n ** 3n : unit === "m" ? 1024n ** 2n : unit === "k" ? 1024n : 1n
  const bytes = BigInt(digits) * multiplier
  return bytes <= maxBytes ? bytes : null
}
