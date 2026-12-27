import { MAX_SEARCH_QUERY_LENGTH } from "./mail-pagination"
import { extractAddress, readerAddressInput } from "./mail-format"

// q 是当前视图内的普通关键词。只用真实 From 地址，避免把姓名、Reply-To
// 或截断后的地址作为另一个人的搜索词。
export function senderSearchQuery(from: string) {
  const address = extractAddress(from)
  return address.length <= MAX_SEARCH_QUERY_LENGTH && readerAddressInput([address])
    ? address
    : undefined
}

// 本地列表和外部 IMAP 的 q 都经过 Go strings.TrimSpace。保持输入框和导航
// 的原文，只对请求和分页快照去掉首尾 Unicode 空白（不含 BOM）。
function searchTerm(value: string) {
  return value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")
}

// 每个邮件页持有自己的搜索框。输入框订阅完整文本，列表只需要知道请求词和
// 是否还在输入。切换布局或打开紧凑阅读器时输入框会卸载，防抖仍由页面持有。
export function createMailSearch(initial: string) {
  let input = initial.slice(0, MAX_SEARCH_QUERY_LENGTH)
  let term = searchTerm(input)
  let request = term
  // 未确认的候选词只显示在输入框，不写导航记录，也不发给服务器。
  let composition: string | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  const listeners = new Set<() => void>()
  const notify = () => listeners.forEach((listener) => listener())
  function schedule() {
    clearTimeout(timer)
    timer = undefined
    if (composition !== undefined || term === request || !listeners.size) return
    timer = setTimeout(() => {
      timer = undefined
      request = term
      notify()
    }, 300)
  }
  return {
    subscribe(listener: () => void) {
      listeners.add(listener)
      if (listeners.size === 1) schedule()
      return () => {
        listeners.delete(listener)
        if (!listeners.size) clearTimeout(timer)
      }
    },
    setComposition(value: string) {
      composition = value.slice(0, MAX_SEARCH_QUERY_LENGTH)
      clearTimeout(timer)
      notify()
    },
    cancelComposition() {
      if (composition === undefined) return
      composition = undefined
      schedule()
      notify()
    },
    setInput(value: string, immediate = false) {
      const next = value.slice(0, MAX_SEARCH_QUERY_LENGTH)
      if (composition === undefined && input === next && (!immediate || request === term)) return
      composition = undefined
      input = next
      term = searchTerm(input)
      if (immediate) request = term
      schedule()
      notify()
    },
    isComposing: () => composition !== undefined,
    getEditingInput: () => composition ?? input,
    getInput: () => input,
    getRequest: () => request,
    // undefined 与空搜索词不同，防抖期间不得操作旧列表的分页、勾选或整箱计数。
    getListInput: () => (composition === undefined && term === request ? term : undefined),
  }
}
