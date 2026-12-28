import * as React from "react"
import type { MailSelection } from "./mail-selection"

export function useMailListPage(debouncedQuery: string) {
  const [messagePageIndex, setMessagePageIndex] = React.useState(0)
  const [selection, setSelection] = React.useState<MailSelection>({ ids: [] })
  // 取消输入法候选或在防抖结束前改回原词，保留当前页和勾选。真正发起新搜索
  // 时同步归零，避免缓存命中时用旧页码判断详情是否仍在第一页。
  const [pageQuery, setPageQuery] = React.useState(debouncedQuery)
  if (pageQuery !== debouncedQuery) {
    setPageQuery(debouncedQuery)
    setMessagePageIndex(0)
    setSelection({ ids: [] })
  }
  return { messagePageIndex, setMessagePageIndex, selection, setSelection }
}
