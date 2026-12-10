import { uiText } from "./language"

/** Translate known diagnostic shapes; domain names remain literal parameters. */
export function dnsCheckMessage(message: string, ok: boolean): string {
  const match = message.match(
    /^(未找到)?(域名 SPF|HELO 主机 (.+) 的 SPF)(记录|存在多条记录，会导致 SPF 校验错误|记录有效，已授权本机发信|记录存在，但无法解析发信主机 (.+) 的地址，无法确认是否授权本机)$/
  )
  if (match) {
    const label = match[3] ? uiText("HELO 主机 {0} 的 SPF", [match[3]]) : uiText("域名 SPF")
    if (match[1]) return uiText("未找到 {0} 记录", [label])
    if (match[4] === "记录有效，已授权本机发信")
      return uiText("{0} 记录有效，已授权本机发信", [label])
    if (match[4].startsWith("记录存在，"))
      return uiText("{0} 记录存在，但无法解析发信主机 {1} 的地址，无法确认是否授权本机", [
        label,
        match[5],
      ])
    return uiText("{0} 存在多条记录，会导致 SPF 校验错误", [label])
  }
  // 后端新文案（SPF 是否授权本机、DMARC 策略级别）还没有翻译词条，
  // 直接显示原话，别再退回笼统的「DNS 检测通过/未通过」把原因吞掉。
  return message || uiText(ok ? "DNS 检测通过" : "DNS 检测未通过")
}

export function dnsStatusLabel(status: string): string {
  if (status === "ok") return uiText("DNS 正常")
  if (status === "unknown") return uiText("DNS 检测未能判定")
  if (status === "error") return uiText("DNS 检测未通过")
  return uiText("未检测")
}
