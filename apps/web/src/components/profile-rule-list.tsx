import * as React from "react"
import { ChevronDown, Plus, Trash2 } from "lucide-react"
import { uiText } from "@/lib/language"
import type { Mailbox, MailRule } from "@/lib/api"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { actionSummary, conditionSummary } from "@/components/mail-rule-utils"
import { EmptyState } from "@/components/profile-fields"
import { StatusBadge } from "@/components/status-badge"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { NativeSelect } from "@/components/ui/native-select"

type RuleDeleteProps = {
  onDelete: (id: string) => Promise<unknown>
  deleting: boolean
}

function summarizeRule(item: MailRule, addresses: ReadonlyMap<string, string>) {
  const mailbox = item.mailboxId
    ? addresses.get(item.mailboxId) || uiText("指定邮箱（地址不可用）")
    : uiText("全部邮箱")
  const conditions = [
    mailbox,
    item.matchMode === "any" ? uiText("任一条件") : uiText("所有条件"),
    conditionSummary(item.conditions ?? [], item.fromContains, item.subjectContains),
  ].join(" · ")
  const actions = item.actions?.length
    ? item.actions.map(actionSummary).join(uiText("、"))
    : item.action
      ? actionSummary({ type: item.action })
      : uiText("无动作")
  return { conditions, actions }
}

const rulesPerPage = 50

export function ProfileRuleList({
  items,
  mailboxes,
  loading,
  failed,
  retrying,
  onRetry,
  onNew,
  onDelete,
  deleting,
}: RuleDeleteProps & {
  items: MailRule[]
  mailboxes: Mailbox[]
  loading: boolean
  failed: boolean
  retrying: boolean
  onRetry: () => void
  onNew: () => void
}) {
  const [query, setQuery] = React.useState("")
  const [status, setStatus] = React.useState("")
  const [mailboxId, setMailboxId] = React.useState("")
  const [page, setPage] = React.useState(1)
  const addresses = React.useMemo(
    () => new Map(mailboxes.map((m) => [m.id, m.address])),
    [mailboxes]
  )
  // 查询结果使用不可变行。目录变化时丢弃摘要，翻页和搜索共用同一份条件与动作文本。
  const summaryFor = React.useMemo(() => {
    const cache = new WeakMap<MailRule, ReturnType<typeof summarizeRule>>()
    return (item: MailRule) => {
      let summary = cache.get(item)
      if (!summary) {
        summary = summarizeRule(item, addresses)
        cache.set(item, summary)
      }
      return summary
    }
  }, [addresses])
  const mailboxOptions = React.useMemo(
    () =>
      mailboxes.map((m) => (
        <option key={m.id} value={m.id}>
          {m.address}
        </option>
      )),
    [mailboxes]
  )
  const scope = addresses.has(mailboxId) ? mailboxId : ""
  const searching = Boolean(query.trim())
  // 普通浏览只展开当前页的嵌套条件。首次搜索再为全部规则建索引，细化关键词时复用。
  const searchText = React.useMemo(() => {
    if (!searching) return undefined
    return items.map((item) => {
      const { conditions, actions } = summaryFor(item)
      return [item.name, conditions, actions].join("\n").toLowerCase()
    })
  }, [items, summaryFor, searching])
  const filtering = Boolean(query || status || scope)
  const filtered = React.useMemo(() => {
    if (!filtering) return undefined
    const terms = query.toLowerCase().match(/\S+/g) ?? []
    const indices: number[] = []
    items.forEach((item, index) => {
      // 全局规则也会作用于选中的邮箱。保留原序号，避免筛选后误读执行顺序。
      if (scope && item.mailboxId && item.mailboxId !== scope) return
      if (status === "enabled" && !item.enabled) return
      if (status === "disabled" && item.enabled) return
      if (status === "stop" && !item.stopProcessing) return
      if (!searchText || terms.every((term) => searchText[index].includes(term)))
        indices.push(index)
    })
    return indices
  }, [filtering, items, query, scope, status, searchText])
  const count = filtered?.length ?? items.length
  const pages = Math.max(1, Math.ceil(count / rulesPerPage))
  const currentPage = Math.min(page, pages)
  const start = (currentPage - 1) * rulesPerPage
  const visible =
    filtered?.slice(start, start + rulesPerPage) ??
    Array.from({ length: Math.min(rulesPerPage, count - start) }, (_, i) => start + i)
  React.useEffect(() => setPage((value) => Math.min(value, pages)), [pages])
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <CardTitle className="flex items-center gap-2">
            {uiText("规则列表")}
            {((!failed && !loading) || items.length > 0) && (
              <Badge variant="secondary">{items.length}</Badge>
            )}
          </CardTitle>
          <Button type="button" onClick={onNew}>
            <Plus />
            {uiText("新建规则")}
          </Button>
        </div>
      </CardHeader>
      <CardContent className="space-y-3">
        {failed && (
          <div role="alert" className="flex items-center justify-between gap-2 text-sm">
            {items.length ? uiText("刷新失败，以下为上次加载的规则。") : uiText("无法加载收件规则")}
            <Button type="button" variant="outline" size="sm" disabled={retrying} onClick={onRetry}>
              {uiText("重试")}
            </Button>
          </div>
        )}
        {loading && (
          <p role="status" className="text-sm text-muted-foreground">
            {uiText("正在加载收件规则...")}
          </p>
        )}
        {!loading && !failed && !items.length && <EmptyState text={uiText("暂无收件规则")} />}
        {items.length > 0 && (
          <>
            <p className="text-xs leading-5 text-muted-foreground">
              {uiText(
                "启用的规则按编号顺序匹配。命中终止规则后，跳过后续规则。按邮箱筛选时包含全局规则。"
              )}
            </p>
            <div className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,0.8fr)_8rem]">
              <Input
                type="search"
                aria-label={uiText("搜索收件规则")}
                placeholder={uiText("搜索名称、邮箱、条件或动作")}
                value={query}
                onChange={(e) => {
                  setQuery(e.target.value)
                  setPage(1)
                }}
              />
              <NativeSelect
                aria-label={uiText("适用邮箱")}
                value={scope}
                onChange={(e) => {
                  setMailboxId(e.target.value)
                  setPage(1)
                }}
              >
                <option value="">{uiText("不限邮箱")}</option>
                {mailboxOptions}
              </NativeSelect>
              <NativeSelect
                aria-label={uiText("筛选规则")}
                value={status}
                onChange={(e) => {
                  setStatus(e.target.value)
                  setPage(1)
                }}
              >
                <option value="">{uiText("全部规则")}</option>
                <option value="enabled">{uiText("已启用")}</option>
                <option value="disabled">{uiText("已停用")}</option>
                <option value="stop">{uiText("终止规则")}</option>
              </NativeSelect>
            </div>
            {filtering && (
              <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
                <span role="status">{uiText("显示 {0} / {1} 条规则", [count, items.length])}</span>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => {
                    setQuery("")
                    setStatus("")
                    setMailboxId("")
                    setPage(1)
                  }}
                >
                  {uiText("清除筛选")}
                </Button>
              </div>
            )}
            {!count && <EmptyState text={uiText("没有符合筛选条件的规则")} />}
            {pages > 1 && (
              <nav
                aria-label={uiText("收件规则分页")}
                className="flex items-center justify-between gap-2"
              >
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={currentPage === 1}
                  onClick={() => setPage(currentPage - 1)}
                >
                  {uiText("上一页")}
                </Button>
                <span role="status" className="text-xs tabular-nums text-muted-foreground">
                  {uiText("第 {0}/{1} 页", [currentPage, pages])}
                </span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={currentPage === pages}
                  onClick={() => setPage(currentPage + 1)}
                >
                  {uiText("下一页")}
                </Button>
              </nav>
            )}
            {visible.map((index) => (
              <RuleListItem
                key={items[index].id}
                item={items[index]}
                position={index + 1}
                summaryFor={summaryFor}
                onDelete={onDelete}
                deleting={deleting}
              />
            ))}
          </>
        )}
      </CardContent>
    </Card>
  )
}

const RuleListItem = React.memo(function RuleListItem({
  item,
  position,
  summaryFor,
  onDelete,
  deleting,
}: {
  item: MailRule
  position: number
  summaryFor: (item: MailRule) => ReturnType<typeof summarizeRule>
} & RuleDeleteProps) {
  const { conditions, actions } = summaryFor(item)
  const [confirmOpen, setConfirmOpen] = React.useState(false)
  const [expanded, setExpanded] = React.useState(false)
  const detailClass = expanded ? "min-w-0 wrap-anywhere whitespace-pre-wrap" : "truncate"
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-1 rounded-lg bg-muted/40 px-3 py-2.5">
      <div className="min-w-0 space-y-1">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-xs tabular-nums text-muted-foreground">#{position}</span>
          <StatusBadge tone={item.enabled ? "success" : "muted"}>
            {item.enabled ? uiText("启用") : uiText("停用")}
          </StatusBadge>
          {item.stopProcessing && <Badge variant="outline">{uiText("终止规则")}</Badge>}
          <span className={detailClass + " text-sm font-medium"}>{item.name}</span>
        </div>
        {[
          [uiText("条件"), conditions],
          [uiText("动作"), actions],
        ].map(([label, value]) => (
          <div
            key={label}
            className="flex min-w-0 items-baseline gap-1.5 text-xs leading-5"
            title={value}
          >
            <span className="shrink-0 text-muted-foreground">{label}</span>
            <span className={detailClass}>{value}</span>
          </div>
        ))}
      </div>
      <Button
        type="button"
        variant="ghost"
        size="icon"
        aria-expanded={expanded}
        aria-label={uiText(expanded ? "收起规则：{0}" : "展开规则：{0}", [item.name])}
        onClick={() => setExpanded(!expanded)}
      >
        <ChevronDown className={expanded ? "rotate-180" : ""} />
      </Button>
      <Button
        variant="ghost"
        size="icon"
        className="size-8 shrink-0 text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
        aria-label={uiText("删除规则：{0}", [item.name])}
        title={uiText("删除规则")}
        disabled={deleting}
        onClick={() => setConfirmOpen(true)}
      >
        <Trash2 className="h-4 w-4" />
      </Button>
      <ConfirmDialog
        open={confirmOpen}
        title={uiText("删除收件规则？")}
        description={uiText("规则“{0}”将不再处理后续邮件。", [item.name])}
        confirmText={uiText("删除规则")}
        destructive
        pending={deleting}
        onOpenChange={setConfirmOpen}
        onConfirm={() => {
          if (deleting) return
          onDelete(item.id)
            .then(() => setConfirmOpen(false))
            .catch(() => undefined)
        }}
      />
    </div>
  )
})
