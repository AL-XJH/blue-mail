import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Trash2 } from "lucide-react"
import type { BlockedSender, AllowedSender, Mailbox } from "@/lib/api"
import { Button } from "@/components/ui/button"
import { useSenderRules } from "@/hooks/use-sender-rules"
import { SenderRuleForm } from "@/components/profile-sender-form"
import { hasReviewedSenderRule, indexSenderRules } from "@/lib/sender-rule-change"
import { NativeSelect } from "@/components/ui/native-select"
import { Input } from "@/components/ui/input"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { EmptyState } from "@/components/profile-fields"

type ListStatus = {
  isPending: boolean
  isError: boolean
  isFetching: boolean
  refetch: () => Promise<unknown>
}

function scopeLabel(addresses: ReadonlyMap<string, string>, id: string) {
  if (!id) return uiText("全部邮箱")
  return addresses.get(id) || uiText("未知邮箱（{0}）", [id])
}

export default function BlockedSection({
  items,
  allowedItems,
  blockedStatus,
  allowedStatus,
  mailboxes,
  mailboxId,
  onMailboxChange,
  allowedMailboxId,
  onAllowedMailboxChange,
}: {
  items: BlockedSender[]
  allowedItems: AllowedSender[]
  blockedStatus: ListStatus
  allowedStatus: ListStatus
  mailboxes: Mailbox[]
  mailboxId: string
  onMailboxChange: (value: string) => void
  allowedMailboxId: string
  onAllowedMailboxChange: (value: string) => void
}) {
  useUiLanguage()
  const { pending, submit } = useSenderRules()

  const mailboxAddresses = React.useMemo(
    () => new Map(mailboxes.map(({ id, address }) => [id, address])),
    [mailboxes]
  )
  const blockedIndex = React.useMemo(() => indexSenderRules(items), [items])
  const allowedIndex = React.useMemo(() => indexSenderRules(allowedItems), [allowedItems])
  const checking = blockedStatus.isFetching || allowedStatus.isFetching
  const uncertain =
    blockedStatus.isError ||
    allowedStatus.isError ||
    blockedStatus.isPending ||
    allowedStatus.isPending
  const [removal, setRemoval] = React.useState<{
    allow: boolean
    item: BlockedSender | AllowedSender
  } | null>(null)
  const removalStatus = removal?.allow ? allowedStatus : blockedStatus
  const stale =
    removal && !hasReviewedSenderRule(removal.item, removal.allow ? allowedItems : items)
  const removalWarning = removalStatus.isError
    ? uiText("名单加载失败，请取消后重新加载。")
    : stale
      ? uiText("名单或输入内容已变更，请取消后重新核对。")
      : ""
  const removalDisabled = removalStatus.isPending || removalStatus.isFetching || !!removalWarning
  const removing = React.useRef(false)
  async function confirmRemove() {
    if (!removal || removalDisabled || pending || removing.current) return
    removing.current = true
    try {
      if (await submit(removal)) setRemoval(null)
    } finally {
      removing.current = false
    }
  }
  return (
    <div className="grid items-start gap-6 lg:grid-cols-2">
      <div className="min-w-0 space-y-6">
        <SenderRuleForm
          allow={false}
          rules={blockedIndex}
          oppositeRules={allowedIndex}
          mailboxes={mailboxes}
          mailboxId={mailboxId}
          scope={scopeLabel(mailboxAddresses, mailboxId === "all" ? "" : mailboxId)}
          onMailboxChange={onMailboxChange}
          onCreate={(plan) => submit({ allow: false, plan })}
          busy={pending}
          checking={checking}
          uncertain={uncertain}
        />
        <SenderRulesList
          title="拦截名单"
          status={blockedStatus}
          items={items}
          emptyText="暂无拦截发件人"
          mailboxAddresses={mailboxAddresses}
          pending={pending}
          removeLabel="移除规则"
          onRemove={(item) => setRemoval({ allow: false, item })}
        />
      </div>
      <div className="min-w-0 space-y-6">
        <SenderRuleForm
          allow={true}
          rules={allowedIndex}
          oppositeRules={blockedIndex}
          mailboxes={mailboxes}
          mailboxId={allowedMailboxId}
          scope={scopeLabel(mailboxAddresses, allowedMailboxId === "all" ? "" : allowedMailboxId)}
          onMailboxChange={onAllowedMailboxChange}
          onCreate={(plan) => submit({ allow: true, plan })}
          busy={pending}
          checking={checking}
          uncertain={uncertain}
        />
        <SenderRulesList
          title="白名单"
          status={allowedStatus}
          items={allowedItems}
          emptyText="暂无白名单发件人"
          mailboxAddresses={mailboxAddresses}
          pending={pending}
          removeLabel="移出白名单"
          onRemove={(item) => setRemoval({ allow: true, item })}
        />
      </div>
      <ConfirmDialog
        open={!!removal}
        title={uiText(removal?.allow ? "移出白名单？" : "移除拦截规则？")}
        description={
          removal
            ? [
                uiText("发件人：{0}", [removal.item.email]),
                uiText("适用邮箱：{0}", [scopeLabel(mailboxAddresses, removal.item.mailboxId)]),
                removal.item.reason &&
                  uiText("{0}：{1}", [
                    uiText(removal.allow ? "备注" : "原因"),
                    removal.item.reason,
                  ]),
                removalWarning,
              ]
                .filter(Boolean)
                .join("\n")
            : undefined
        }
        confirmText={uiText(removal?.allow ? "移出白名单" : "移除规则")}
        destructive
        pending={pending}
        confirmDisabled={removalDisabled}
        onOpenChange={(open) => {
          if (!open) setRemoval(null)
        }}
        onConfirm={() => void confirmRemove()}
      />
    </div>
  )
}

const senderRulesPerPage = 50

function SenderRulesList({
  title,
  status,
  items,
  emptyText,
  mailboxAddresses,
  pending,
  removeLabel,
  onRemove,
}: {
  title: string
  status: ListStatus
  items: (BlockedSender | AllowedSender)[]
  emptyText: string
  mailboxAddresses: ReadonlyMap<string, string>
  pending: boolean
  removeLabel: string
  onRemove: (item: BlockedSender | AllowedSender) => void
}) {
  const [page, setPage] = React.useState(1)
  const [query, setQuery] = React.useState("")
  const [scope, setScope] = React.useState("all")
  const scopes = React.useMemo(() => {
    const ids = new Set(mailboxAddresses.keys())
    for (const item of items) if (item.mailboxId) ids.add(item.mailboxId)
    // 保留当前选项，即使刷新后该邮箱及其最后一条规则都已消失。
    if (scope && scope !== "all") ids.add(scope)
    return [...ids]
  }, [items, mailboxAddresses, scope])
  const scopedItems = React.useMemo(
    () => (scope === "all" ? items : items.filter((item) => item.mailboxId === scope)),
    [items, scope]
  )
  const terms = React.useMemo(() => query.toLowerCase().match(/\S+/g) ?? [], [query])
  const searching = terms.length > 0
  const searchTexts = React.useMemo(() => {
    if (!searching) return null
    const labels = new Map<string, string>()
    return scopedItems.map(({ email, reason, mailboxId }) => {
      let label = labels.get(mailboxId)
      if (label === undefined) {
        label = scopeLabel(mailboxAddresses, mailboxId)
        labels.set(mailboxId, label)
      }
      return [email, reason, label].join("\n").toLowerCase()
    })
  }, [mailboxAddresses, scopedItems, searching])
  const filtered = React.useMemo(
    () =>
      searchTexts
        ? scopedItems.filter((_, index) => terms.every((term) => searchTexts[index].includes(term)))
        : scopedItems,
    [scopedItems, searchTexts, terms]
  )
  const pages = Math.max(1, Math.ceil(filtered.length / senderRulesPerPage))
  const currentPage = Math.min(page, pages)
  const start = (currentPage - 1) * senderRulesPerPage
  React.useEffect(() => setPage((value) => Math.min(value, pages)), [pages])

  return (
    <Card>
      <CardHeader>
        <CardTitle>{uiText(title)}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-2">
        {status.isPending && (
          <div role="status" className="text-sm text-muted-foreground">
            {uiText("正在加载{0}…", [title])}
          </div>
        )}
        {status.isError && (
          <div
            role="alert"
            className="flex items-center justify-between gap-2 text-sm text-destructive"
          >
            {uiText(items.length ? "{0}刷新失败，当前显示上次结果" : "{0}加载失败", [title])}
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={status.isFetching}
              onClick={() => void status.refetch()}
            >
              {uiText(status.isFetching ? "重试中…" : "重试")}
            </Button>
          </div>
        )}
        {(items.length > 0 || query || scope !== "all") && (
          <>
            <Input
              type="search"
              aria-label={uiText("搜索{0}", [title])}
              placeholder={uiText("搜索发件人、适用邮箱、原因或备注")}
              value={query}
              onChange={(event) => {
                setQuery(event.target.value)
                setPage(1)
              }}
              onKeyDown={(event) => {
                if (event.key === "Escape" && !event.nativeEvent.isComposing && query) {
                  event.preventDefault()
                  setQuery("")
                  setPage(1)
                }
              }}
            />
            <div className="flex items-center gap-2">
              <NativeSelect
                aria-label={uiText("筛选{0}适用范围", [title])}
                value={scope}
                onChange={(event) => {
                  setScope(event.target.value)
                  setPage(1)
                }}
              >
                <option value="all">{uiText("全部规则")}</option>
                <option value="">{uiText("仅全局规则")}</option>
                {scopes.map((id) => (
                  <option key={id} value={id}>
                    {uiText("仅 {0}", [scopeLabel(mailboxAddresses, id)])}
                  </option>
                ))}
              </NativeSelect>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={!query && scope === "all"}
                onClick={() => {
                  setQuery("")
                  setScope("all")
                  setPage(1)
                }}
              >
                {uiText("重置筛选")}
              </Button>
            </div>
            <div role="status" className="text-xs tabular-nums text-muted-foreground">
              {uiText("{0}匹配 {1} 条，共 {2} 条", [title, filtered.length, items.length])}
            </div>
          </>
        )}
        {pages > 1 && (
          <nav aria-label={uiText(title)} className="flex items-center justify-between gap-2 pb-2">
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
        {filtered.length === 0 ? (
          !status.isPending &&
          (!status.isError || items.length > 0) && (
            <EmptyState text={uiText(items.length ? "没有匹配的规则" : emptyText)} />
          )
        ) : (
          <ul className="space-y-2" role="list" aria-label={uiText(title)}>
            {filtered.slice(start, start + senderRulesPerPage).map((item) => (
              <li
                key={item.id}
                className="flex items-center justify-between gap-3 rounded-lg bg-muted/40 p-3"
              >
                <div className="min-w-0">
                  <div className="wrap-anywhere text-sm font-medium">{item.email}</div>
                  <div className="wrap-anywhere text-xs text-muted-foreground">
                    {scopeLabel(mailboxAddresses, item.mailboxId)}
                    {item.reason ? " · " + item.reason : ""}
                  </div>
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="size-8 text-destructive"
                  aria-label={uiText("{0}：{1}（{2}）", [
                    removeLabel,
                    item.email,
                    scopeLabel(mailboxAddresses, item.mailboxId),
                  ])}
                  disabled={pending}
                  onClick={() => onRemove(item)}
                >
                  <Trash2 className="h-4 w-4" />
                </Button>
              </li>
            ))}
          </ul>
        )}
      </CardContent>
    </Card>
  )
}
