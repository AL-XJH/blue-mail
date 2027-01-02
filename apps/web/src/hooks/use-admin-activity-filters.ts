import * as React from "react"

// 文本和日期编辑共用防抖窗口。选择邮箱、文件夹或事件时立即一起提交，
// 避免先发送上一次的搜索条件，再用当前内容请求一遍。
export function useAdminActivityFilters<T extends string | object>(
  draft: T,
  initial?: { filters: T; mailboxId: string; category: string }
) {
  const [filters, setFilters] = React.useState(initial?.filters ?? draft)
  const [mailboxId, setMailboxId] = React.useState(initial?.mailboxId ?? "all")
  const [category, setCategory] = React.useState(initial?.category ?? "all")
  React.useEffect(() => {
    if (filters === draft) return
    const timer = window.setTimeout(() => setFilters(draft), 300)
    return () => window.clearTimeout(timer)
  }, [draft, filters])
  // 保持邮箱选择器的回调稳定，输入时不重新查找或渲染邮箱目录。
  const latest = React.useRef(draft)
  React.useLayoutEffect(() => {
    latest.current = draft
  }, [draft])
  const selectMailbox = React.useCallback((id: string) => {
    setMailboxId(id)
    setFilters(latest.current)
  }, [])
  function selectCategory(value: string) {
    setCategory(value)
    setFilters(draft)
  }
  return { filters, pending: filters !== draft, mailboxId, selectMailbox, category, selectCategory }
}
