import * as React from "react"
import { X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { NativeSelect } from "@/components/ui/native-select"
import { PaginationBar } from "@/components/ui/pagination-bar"
import {
  analyzeStorage,
  rankStorage,
  type StorageGroup,
  type StorageMetric,
  type StoragePeriod,
  type StorageRow,
  type StorageTotals,
} from "@/lib/mail-storage-analysis"
import { folderLabel } from "@/lib/profile-helpers"
import { cn, formatBytes } from "@/lib/utils"

const percent = new Intl.NumberFormat("zh-CN", { style: "percent", maximumFractionDigits: 1 })
const date = new Intl.DateTimeFormat("zh-CN", { year: "numeric", month: "short", day: "numeric" })
const month = new Intl.DateTimeFormat("zh-CN", { year: "numeric", month: "short" })
const count = (value: number) => value.toLocaleString("zh-CN") + " 封"
const summary = (item: StorageTotals) => count(item.count) + " · " + formatBytes(item.bytes)
const pageSize = 6

type Dimension = "folder" | "sender"
function label(dimension: Dimension, value: string) {
  if (dimension === "sender") return value || "未知发件人"
  // Custom names can also be keys inherited from Object.prototype.
  const translated = folderLabel(value)
  return typeof translated === "string" ? translated : value
}

function comparison(current: number, previous: number, metric: StorageMetric) {
  if (current === previous) return "持平"
  const delta = Math.abs(current - previous)
  const amount = metric === "bytes" ? formatBytes(delta) : count(delta)
  const rate = previous ? "（" + percent.format(delta / previous) + "）" : ""
  return (current > previous ? "增加 " : "减少 ") + amount + rate
}

export function MailStorageReport({
  rows,
  period,
  complete,
}: {
  rows: readonly StorageRow[]
  period: StoragePeriod
  complete: boolean
}) {
  const [metric, setMetric] = React.useState<StorageMetric>("bytes")
  const [dimension, setDimension] = React.useState<Dimension>("sender")
  const [filter, setFilter] = React.useState<Partial<Record<Dimension, string>>>({})
  const result = React.useMemo(() => analyzeStorage(rows, period, filter), [rows, period, filter])
  const { total, previous, earlier, trend } = result
  const monthly = period.days === "all"
  const range = monthly
    ? "全部时间"
    : date.format(period.start) + " – " + date.format(period.end - 1)
  return (
    <div className="min-w-0 space-y-4 border-t pt-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="space-y-1">
          <div className="text-xs text-muted-foreground">{range}</div>
          <div className="text-lg font-semibold tabular-nums">{summary(total)}</div>
        </div>
        <div className="flex gap-1" role="group" aria-label="趋势与排名指标">
          {(["bytes", "count"] as const).map((key) => (
            <Button
              type="button"
              key={key}
              size="sm"
              variant={metric === key ? "secondary" : "ghost"}
              aria-pressed={metric === key}
              onClick={() => setMetric(key)}
            >
              {key === "bytes" ? "按用量" : "按封数"}
            </Button>
          ))}
        </div>
      </div>
      {(filter.folder !== undefined || filter.sender !== undefined) && (
        <div className="flex flex-wrap gap-2">
          {(["folder", "sender"] as const).map((key) => {
            const value = filter[key]
            if (value === undefined) return null
            return (
              <Button
                key={key}
                className="max-w-full"
                size="sm"
                type="button"
                variant="outline"
                aria-label={"移除筛选 " + label(key, value)}
                onClick={() => {
                  setFilter({ ...filter, [key]: undefined })
                  setDimension(key)
                }}
              >
                <bdi className="truncate">{label(key, value)}</bdi>
                <X aria-hidden />
              </Button>
            )
          })}
        </div>
      )}
      {complete && !monthly && (
        <p className="text-sm text-muted-foreground">
          前 {period.days} 天共 {summary(previous)}，{metric === "bytes" ? "用量" : "封数"}
          {comparison(total[metric], previous[metric], metric)}
        </p>
      )}
      {!total.count ? (
        <p className="py-4 text-center text-sm text-muted-foreground">
          {complete ? "所选时段暂无邮件" : "已分析部分暂无本期邮件"}
        </p>
      ) : (
        <>
          <StorageTrend trend={trend} metric={metric} monthly={monthly} />
          {earlier.count > 0 && (
            <p className="text-xs text-muted-foreground">
              更早的邮件已计入排名，共 {summary(earlier)}
            </p>
          )}
          <div className="flex flex-wrap gap-1" role="group" aria-label="排名维度">
            {(["sender", "folder"] as const).map((key) => (
              <Button
                key={key}
                size="sm"
                type="button"
                variant={dimension === key ? "secondary" : "ghost"}
                aria-pressed={dimension === key}
                onClick={() => setDimension(key)}
              >
                {key === "sender" ? "发件人排名" : "文件夹排名"}
              </Button>
            ))}
          </div>
          <StorageRanking
            key={JSON.stringify([dimension, metric, filter.sender, filter.folder])}
            dimension={dimension}
            metric={metric}
            total={total[metric]}
            groups={dimension === "sender" ? result.senders : result.folders}
            onSelect={(value) => {
              setFilter({ ...filter, [dimension]: filter[dimension] === value ? undefined : value })
              setDimension(dimension === "sender" ? "folder" : "sender")
            }}
            selected={filter[dimension]}
          />
        </>
      )}
    </div>
  )
}

function StorageTrend({
  trend,
  metric,
  monthly,
}: {
  trend: (StorageTotals & { start: number })[]
  metric: StorageMetric
  monthly: boolean
}) {
  const [picked, setPicked] = React.useState<number>()
  const formatter = monthly ? month : date
  const peak = trend.reduce((best, next) => (next[metric] >= best[metric] ? next : best))
  const selected = picked ?? peak.start
  const describe = (item: typeof peak) => formatter.format(item.start) + " · " + summary(item)
  return (
    <section className="space-y-2 rounded-lg bg-muted/30 p-3">
      <h4 className="text-sm font-medium">
        {monthly ? "近 12 个月" : "每日"}收件{metric === "bytes" ? "用量" : "封数"}
      </h4>
      <div className="flex h-28 items-end gap-0.5 border-b sm:gap-1">
        {trend.map((item) => (
          <Button
            key={item.start}
            type="button"
            variant="ghost"
            tabIndex={-1}
            className="h-full min-w-0 flex-1 items-end rounded-none p-0"
            title={describe(item)}
            aria-label={describe(item)}
            aria-pressed={selected === item.start}
            onClick={() => setPicked(item.start)}
          >
            <span
              aria-hidden
              data-stats-fill
              className={cn(
                "w-full max-w-12 rounded-t-sm bg-stats/80",
                selected === item.start && "bg-stats",
                item[metric] && "min-h-0.5"
              )}
              style={{ height: (peak[metric] ? (item[metric] / peak[metric]) * 100 : 0) + "%" }}
            />
          </Button>
        ))}
      </div>
      <div className="flex justify-between text-xs text-muted-foreground">
        <span>{formatter.format(trend[0].start)}</span>
        <span>{formatter.format(trend[trend.length - 1].start)}</span>
      </div>
      <NativeSelect
        aria-label="查看各期明细"
        value={selected}
        onChange={(event) => setPicked(Number(event.target.value))}
        className="text-sm tabular-nums"
      >
        {trend.map((item) => (
          <option key={item.start} value={item.start}>
            {describe(item)}
            {item === peak && peak[metric] > 0 ? "（峰值）" : ""}
          </option>
        ))}
      </NativeSelect>
    </section>
  )
}

function StorageRanking({
  groups,
  dimension,
  metric,
  total,
  selected,
  onSelect,
}: {
  groups: StorageGroup[]
  dimension: Dimension
  metric: StorageMetric
  total: number
  selected?: string
  onSelect: (key: string) => void
}) {
  const [search, setSearch] = React.useState("")
  const [page, setPage] = React.useState(1)
  const ranked = React.useMemo(() => rankStorage(groups, metric), [groups, metric])
  const query = search.trim().toLowerCase()
  const matches = query
    ? ranked.filter((g) => label(dimension, g.key).toLowerCase().includes(query))
    : ranked
  const start = (page - 1) * pageSize
  return (
    <div className="space-y-2">
      {ranked.length > pageSize && (
        <Input
          type="search"
          autoComplete="off"
          aria-label="筛选排名"
          placeholder={dimension === "sender" ? "搜索发件地址" : "搜索文件夹"}
          value={search}
          onChange={(event) => {
            setSearch(event.target.value)
            setPage(1)
          }}
        />
      )}
      {matches.length === 0 && (
        <p role="status" className="py-4 text-center text-sm text-muted-foreground">
          没有匹配项
        </p>
      )}
      {matches.slice(start, start + pageSize).map((group) => {
        const name = label(dimension, group.key)
        const ratio = total ? group[metric] / total : 0
        return (
          <Button
            type="button"
            key={group.key}
            variant="ghost"
            onClick={() => onSelect(group.key)}
            aria-pressed={selected === group.key}
            className="h-auto w-full flex-col items-stretch gap-1.5 px-2 py-2 text-left font-normal"
          >
            <span className="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-1">
              <bdi className="min-w-0 whitespace-normal break-all font-medium">{name}</bdi>
              <span className="text-xs tabular-nums text-muted-foreground">
                {summary(group)} · {total ? percent.format(ratio) : "—"}
              </span>
            </span>
            <span aria-hidden className="h-1.5 overflow-hidden rounded-full bg-foreground/10">
              <span
                data-stats-fill
                className="block h-full rounded-full bg-stats"
                style={{ width: ratio * 100 + "%" }}
              />
            </span>
          </Button>
        )
      })}
      <PaginationBar
        page={page}
        totalPages={Math.ceil(matches.length / pageSize)}
        totalItems={matches.length}
        onPageChange={setPage}
      />
    </div>
  )
}
