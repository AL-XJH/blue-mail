import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import { searchCaseFold } from "@/lib/text-matcher"
import * as React from "react"
import { RotateCcw, Search } from "lucide-react"
import type { Domain } from "@/lib/api"
import { cn } from "@/lib/utils"
import { adminActionIconClassName } from "@/components/admin-fields"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import type { useAddressList, AddressListRequest } from "@/hooks/use-admin-address-list"

export function AddressListFilters({
  placeholder,
  request,
  onSearch,
  status,
  onStatusChange,
  count,
  total,
}: ReturnType<typeof useAddressList>["filters"] & {
  placeholder: string
  request: AddressListRequest
}) {
  // 输入过程留在工具栏内，避免每个按键都重绘整页行操作菜单。
  const [query, setQuery] = React.useState("")
  const keyword = useDebouncedValue(searchCaseFold(query.trim()), 200)
  React.useEffect(() => onSearch(keyword), [keyword, onSearch])
  return (
    <div className="@container space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <div className="group/search relative w-full min-w-0 @min-[36rem]:max-w-md @min-[36rem]:flex-1">
          <Search
            aria-hidden="true"
            className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-icon-muted transition-colors group-hover/search:text-icon-hover group-focus-within/search:text-icon-hover"
          />
          <Input
            type="search"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={placeholder}
            aria-label={placeholder}
            className="h-10 pl-9 @min-[36rem]:h-9"
          />
        </div>
        <Select value={status} onValueChange={onStatusChange}>
          <SelectTrigger className="w-24 px-2 @sm:w-28 @sm:px-3" aria-label={uiText("筛选状态")}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">{uiText("全部状态")}</SelectItem>
            <SelectItem value="active">{uiText("启用")}</SelectItem>
            <SelectItem value="disabled">{uiText("停用")}</SelectItem>
          </SelectContent>
        </Select>
        {!request.isPending && (!request.isError || total > 0) && (
          <span
            role="status"
            className="text-xs whitespace-nowrap tabular-nums text-muted-foreground"
          >
            {uiText("显示 {0} / {1} 条", [count, total])}
          </span>
        )}
        <Button
          type="button"
          className={cn("ml-auto min-w-0 max-w-full px-2 @sm:px-3", adminActionIconClassName)}
          variant="outline"
          disabled={request.isFetching}
          onClick={() => request.refetch()}
        >
          <RefreshIcon active={request.isFetching} icon={request.isError ? RotateCcw : undefined} />
          <span className="truncate">{request.isError ? uiText("重试") : uiText("刷新")}</span>
        </Button>
      </div>
      {request.isError && (
        <p
          role="alert"
          className="rounded-lg border border-destructive/25 bg-destructive/5 px-3 py-2 text-sm leading-6 text-destructive"
        >
          {uiText(total ? "刷新失败，当前显示上次加载的数据。" : "列表加载失败，请重试。")}
        </p>
      )}
    </div>
  )
}

export function DomainSelect({
  domains,
  value,
  onChange,
}: {
  domains: Domain[]
  value: string
  onChange: (value: string) => void
}) {
  useUiLanguage()
  const domainId = React.useId()

  return (
    <div className="space-y-2">
      <Label htmlFor={domainId}>{uiText("域名")}</Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={domainId}>
          <SelectValue placeholder={uiText("选择域名")} />
        </SelectTrigger>
        <SelectContent>
          {domains.map((d) => (
            <SelectItem key={d.id} value={d.id}>
              {d.name}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}
