import { dnsStatusLabel } from "@/lib/diagnostic-messages"
import { searchCaseFold } from "@/lib/text-matcher"
import * as React from "react"
import type { Alias, Domain, Mailbox as MailboxType } from "@/lib/api"
import { paginateSlice } from "@/components/admin-config"

export type AddressListRequest = {
  isPending: boolean
  isError: boolean
  isFetching: boolean
  refetch: () => void
}

export function useAddressList<T extends MailboxType | Alias | Domain>(
  items: T[],
  domainNames?: Map<string, string>,
  request?: AddressListRequest
) {
  const [keyword, setKeyword] = React.useState("")
  const [status, setStatus] = React.useState("all")
  const [page, setPage] = React.useState(1)
  // 搜索框只接受单行。保留字段边界，切换状态或细化关键词时复用标准化文本。
  const searching = !!keyword
  const searchText = React.useMemo(() => {
    if (!searching) return undefined
    return items.map((item) => {
      const fields =
        "address" in item
          ? [item.address, item.displayName, item.userEmail, item.userId]
          : "source" in item
            ? [item.source, item.destination, domainNames?.get(item.domainId) || item.domainId]
            : [item.name, item.dkimSelector, item.dnsStatus, dnsStatusLabel(item.dnsStatus)]
      return searchCaseFold(fields.join("\n"))
    })
  }, [items, searching, domainNames])
  const filtered = React.useMemo(() => {
    if (!searchText && status === "all") return items
    return items.filter((item, index) => {
      if (status !== "all") {
        const enabled = "enabled" in item ? item.enabled : item.status === "active"
        if (enabled !== (status === "active")) return false
      }
      return !searchText || searchText[index].includes(keyword)
    })
  }, [items, keyword, status, searchText])
  const onSearch = React.useCallback((next: string) => {
    setKeyword(next)
    setPage(1)
  }, [])
  const slice = paginateSlice(filtered, page)
  // 末页消失时记住实际展示页，避免数据回升后跳回旧页。请求期间的占位数据不改页码。
  if (page !== slice.page && !request?.isPending && !request?.isError && !request?.isFetching) {
    setPage(slice.page)
  }
  return {
    slice,
    setPage,
    filters: {
      onSearch,
      status,
      onStatusChange: (next: string) => {
        setStatus(next)
        setPage(1)
      },
      count: filtered.length,
      total: items.length,
    },
  }
}
