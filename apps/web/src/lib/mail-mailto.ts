import { readerAddressInput } from "./compose-address"

type MailtoFields = { subject?: string; text?: string }
export type ComposeToAddress = (to: string, fields?: MailtoFields) => void

// 只接管能够完整回填的单地址链接，其他保留浏览器原有行为。按 RFC 6068
// 先分隔再解码一次；URLSearchParams 的表单解码会把邮箱和正文中的 + 变成空格。
export function readerMailto(href: string) {
  if (
    !/^mailto:/i.test(href) ||
    href.length > 16_384 ||
    /[#\p{Cc}\p{Cs}]/u.test(href) ||
    href.startsWith("//", 7)
  )
    return
  const split = href.indexOf("?")
  try {
    const address = decodeURIComponent(href.slice(7, split < 0 ? undefined : split))
    if (address !== address.trim() || /[\p{Bidi_Control}\p{Cc}]/u.test(address)) return
    const to = readerAddressInput([address])
    if (!to) return
    const fields: MailtoFields = {}
    if (split >= 0 && split < href.length - 1) {
      for (const pair of href.slice(split + 1).split("&")) {
        const equals = pair.indexOf("=")
        if (equals <= 0) return
        const name = decodeURIComponent(pair.slice(0, equals)).toLowerCase()
        const value = decodeURIComponent(pair.slice(equals + 1))
        if (name === "subject" && fields.subject === undefined) {
          if (/[\p{Cc}\p{Bidi_Control}\u2028\u2029]/u.test(value)) return
          fields.subject = value
        } else if (name === "body" && fields.text === undefined) {
          if (/\p{Cc}/u.test(value.replace(/[\r\n\t]/g, ""))) return
          fields.text = value.replace(/\r\n?/g, "\n")
        } else return
      }
    }
    return { to, fields }
  } catch {
    // 百分号转义无效时不要用残缺地址打开写信窗口。
    return
  }
}

export function openReaderMailto(
  event: Pick<
    MouseEvent,
    | "button"
    | "altKey"
    | "ctrlKey"
    | "metaKey"
    | "shiftKey"
    | "defaultPrevented"
    | "preventDefault"
    | "stopPropagation"
  >,
  href: string,
  compose?: ComposeToAddress
) {
  if (
    !compose ||
    event.defaultPrevented ||
    event.button !== 0 ||
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    event.shiftKey
  )
    return
  const draft = readerMailto(href)
  if (!draft) return
  event.preventDefault()
  // SVG 链接还绑定了单独的外部打开处理器，不能同时打开两个窗口。
  event.stopPropagation()
  compose(draft.to, draft.fields)
}
