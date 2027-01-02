let currentTimeZone: string | undefined

// 同一轮同步格式化共用时区快照，避免邮件列表逐行创建时区解析器。
export function localTimeZone() {
  if (currentTimeZone === undefined) {
    currentTimeZone = new Intl.DateTimeFormat().resolvedOptions().timeZone
    queueMicrotask(() => {
      currentTimeZone = undefined
    })
  }
  return currentTimeZone
}

export function dateFormat(options: Intl.DateTimeFormatOptions) {
  const formatters = new Map<string, Intl.DateTimeFormat>()
  let cachedTimeZone: string | undefined
  return (date: Date, language: string) => {
    const timeZone = options.timeZone ?? localTimeZone()
    if (timeZone !== cachedTimeZone) {
      formatters.clear()
      cachedTimeZone = timeZone
    }
    let formatter = formatters.get(language)
    if (!formatter) {
      formatter = new Intl.DateTimeFormat(language, { ...options, timeZone })
      formatters.set(language, formatter)
    }
    return formatter.format(date)
  }
}
