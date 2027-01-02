import { adminApi } from "@/lib/admin-api"
import { memo, useMemo, useRef, useState, type RefObject } from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Inbox, Save } from "lucide-react"
import { uiText, useLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { authSessionGeneration } from "@/lib/auth-session"
import { refreshAfterWrite } from "@/lib/query-cache"
import { usePageVisible } from "@/hooks/use-page-visible"
import { cn, isComposing } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import {
  AdminRetryAlert,
  AdminRetryButton,
  adminActionIconClassName,
} from "@/components/admin-fields"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { Badge } from "@/components/ui/badge"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
  DialogFooter,
} from "@/components/ui/dialog"
import { DirectorySelect } from "@/components/ui/directory-select"

type Collection = Awaited<ReturnType<typeof adminApi.domainCollection>>
type Target = { id: string; address: string }

function sameCollection(a: Collection | undefined, b: Collection) {
  return a?.enabled === b.enabled && a.targetMailboxId === b.targetMailboxId
}

function deliveryJobStatusLabel(status: string) {
  switch (status) {
    case "queued":
      return uiText("等待投递")
    case "sending":
      return uiText("投递中")
    case "failed":
      return uiText("投递失败")
    case "delivered":
      return uiText("已投递")
    default:
      return uiText("未知状态")
  }
}

function deliveryJobErrorLabel(code: string) {
  switch (code) {
    case "mailbox_quota_exceeded":
      return uiText("目标邮箱容量不足")
    case "local_delivery_failed":
      return uiText("本地投递处理失败")
    default:
      return uiText("错误代码：{0}", [code])
  }
}

export function DomainCollectionDialog({
  domainId,
  domainName,
}: {
  domainId: string
  domainName: string
}) {
  useLanguage()
  const [open, setOpen] = useState(false)
  const saving = useRef(false)
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!saving.current) setOpen(next)
      }}
    >
      <DialogTrigger asChild>
        <Button
          size="sm"
          variant="outline"
          className={cn("min-w-0 max-w-full", adminActionIconClassName)}
        >
          <ActionLabel icon={Inbox}>{uiText("统一收件")}</ActionLabel>
        </Button>
      </DialogTrigger>
      <DialogContent
        aria-describedby={undefined}
        data-blue-mail-i18n-ignore
        className="max-h-[90dvh] overflow-y-auto"
      >
        <DialogHeader>
          <DialogTitle>{uiText("统一收件：{0}", [domainName])}</DialogTitle>
        </DialogHeader>
        {open && (
          <CollectionEditor
            key={domainId}
            domainId={domainId}
            saving={saving}
            onSaved={() => setOpen(false)}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

type EditorProps = {
  domainId: string
  saving: RefObject<boolean>
  onSaved: () => void
}

// 只为打开的弹窗订阅查询。每次打开都等本轮读取完成，再用最新目标初始化表单。
function CollectionEditor({ domainId, saving, onSaved }: EditorProps) {
  const writing = useIsMutating({ mutationKey: ["domain-collection-write", domainId] }) > 0
  const settings = useQuery({
    queryKey: ["domain-collection", domainId],
    queryFn: () => adminApi.domainCollection(domainId),
    staleTime: 0,
    refetchOnWindowFocus: false,
  })
  // 本次打开后的首次读取必须成功。回查失败时保留已核对的配置和正在编辑的表单。
  const [reviewed, setReviewed] = useState<Collection>()
  if (!reviewed && settings.isFetchedAfterMount && settings.isSuccess) setReviewed(settings.data)
  const retry = settings.isError ? (
    <CollectionRetry fetching={settings.isFetching} retry={settings.refetch} />
  ) : null
  if (!reviewed || !settings.data) {
    if (retry) return retry
    return (
      <div role="status" className="py-6 text-sm text-muted-foreground">
        {uiText("加载中...")}
      </div>
    )
  }
  return (
    <>
      {retry}
      <CollectionForm
        domainId={domainId}
        reviewed={reviewed}
        current={settings.data}
        busy={writing || !settings.isSuccess || settings.fetchStatus !== "idle"}
        saving={saving}
        onSaved={onSaved}
      />
    </>
  )
}

function CollectionRetry({ fetching, retry }: { fetching: boolean; retry: () => void }) {
  return (
    <div className="space-y-3">
      <div role="alert" className="text-sm wrap-anywhere text-destructive">
        {uiText("无法加载统一收件设置")}
      </div>
      <AdminRetryButton aria-busy={fetching} disabled={fetching} onClick={() => retry()} />
    </div>
  )
}

const targetKey = ["domain-collection-targets"]
const emptyTargets: Target[] = []

function CollectionForm({
  domainId,
  saving,
  reviewed,
  current,
  busy,
  onSaved,
}: EditorProps & {
  reviewed: Collection
  current: Collection
  busy: boolean
}) {
  useLanguage()
  const qc = useQueryClient()
  const changed = !sameCollection(reviewed, current)
  const [enabled, setEnabled] = useState(reviewed.enabled)
  const [targetMailboxId, setTargetMailboxId] = useState(reviewed.targetMailboxId)
  const [search, setSearch] = useState("")
  // 投递诊断跟随已保存配置；切换下拉但未保存时，不应提前展示另一个邮箱的任务。
  const savedTargetMailboxId = current.enabled ? current.targetMailboxId : ""
  // 停用时无需下载全站邮箱。重新开启时必须等本次读取成功，不能使用上次打开的候选。
  const directory = useQuery({
    queryKey: targetKey,
    queryFn: ({ signal }) => adminApi.domainCollectionTargets(signal),
    enabled,
    staleTime: 0,
    refetchOnWindowFocus: false,
  })
  const ready =
    enabled &&
    directory.isFetchedAfterMount &&
    directory.isSuccess &&
    directory.fetchStatus === "idle"
  const targets = ready ? directory.data.items : emptyTargets
  const selected = useMemo(
    () => targets.find((target) => target.id === targetMailboxId),
    [targets, targetMailboxId]
  )
  const keyword = search.trim().toLowerCase()
  const { filtered, hasMatches, retained } = useMemo(() => {
    if (!keyword) return { filtered: targets, hasMatches: targets.length > 0 }
    const matches = (target: Target) => target.address.toLowerCase().includes(keyword)
    const filtered = targets.filter(matches)
    const hasMatches = filtered.length > 0
    // 选择器需要保留当前项才能显示已选值，但它不一定命中搜索。
    if (selected && !matches(selected)) {
      filtered.push(selected)
      return { filtered, hasMatches, retained: selected }
    }
    return { filtered, hasMatches }
  }, [targets, selected, keyword])
  const settingsKey = ["domain-collection", domainId]
  const mutationKey = ["domain-collection-write", domainId]
  const generation = authSessionGeneration()
  const save = useMutation({
    mutationKey,
    networkMode: "always",
    retry: false,
    mutationFn: async ({
      payload,
      target,
      generation,
    }: {
      payload: Collection
      target?: Target
      generation: number
    }) => {
      function checkCurrent() {
        if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
        const state = qc.getQueryState<Collection>(settingsKey)
        if (
          state?.status !== "success" ||
          state.fetchStatus !== "idle" ||
          state.isInvalidated ||
          !sameCollection(state.data, reviewed)
        )
          throw new ApiError(409, "统一收件设置已变化，请重新打开后核对")
        if (payload.enabled) {
          const choices = qc.getQueryState<{ items: Target[] }>(targetKey)
          if (
            !target ||
            choices?.status !== "success" ||
            choices.fetchStatus !== "idle" ||
            choices.isInvalidated ||
            !choices.data?.items.some(
              (item) => item.id === payload.targetMailboxId && item.address === target.address
            )
          )
            throw new ApiError(409, "目标邮箱已变化，请重新选择")
        }
        return state
      }
      checkCurrent()
      // 接口不接受版本号。保存前重新核对服务器上的原目标，防止旧表单覆盖他人修改。
      const latest = await adminApi.domainCollection(domainId)
      const before = checkCurrent()
      if (!sameCollection(latest, reviewed))
        throw new ApiError(409, "统一收件设置已变化，请重新打开后核对")
      const result = await adminApi.setDomainCollection(domainId, payload)
      return { result, before }
    },
    onSuccess: ({ result, before }, { generation }) => {
      if (generation !== authSessionGeneration()) return
      if (qc.getQueryState(settingsKey) === before) qc.setQueryData(settingsKey, result)
      else void refreshAfterWrite(qc, settingsKey)
      onSaved()
    },
    onError: (_, { generation }) => {
      if (generation !== authSessionGeneration()) return
      void refreshAfterWrite(qc, settingsKey)
      void refreshAfterWrite(qc, targetKey)
    },
    onSettled: () => {
      saving.current = false
    },
  })
  const blocked = busy || changed || save.isPending || (enabled && !selected)
  return (
    <form
      className="space-y-5"
      onSubmit={(event) => {
        event.preventDefault()
        if (saving.current || blocked || qc.isMutating({ mutationKey })) return
        saving.current = true
        save.mutate({
          payload: { enabled, targetMailboxId: enabled ? targetMailboxId : "" },
          target: selected,
          generation,
        })
      }}
    >
      <div className="flex items-center justify-between gap-3">
        <Label htmlFor="collection-enabled">{uiText("启用统一收件")}</Label>
        <Switch
          id="collection-enabled"
          checked={enabled}
          onCheckedChange={setEnabled}
          disabled={save.isPending}
        />
      </div>
      <Badge variant="secondary">{uiText("保留原邮箱邮件")}</Badge>
      {enabled &&
        (directory.isError ? (
          <CollectionRetry fetching={directory.isFetching} retry={directory.refetch} />
        ) : !ready ? (
          <div role="status" className="text-sm text-muted-foreground">
            {uiText("加载中...")}
          </div>
        ) : (
          <div className="space-y-2">
            <Label htmlFor="collection-search">{uiText("搜索站内邮箱")}</Label>
            <Input
              id="collection-search"
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              onKeyDown={(event) => {
                // 搜索框里的回车不应保存尚待核对的目标。
                if (event.key === "Enter" && !isComposing(event.nativeEvent)) event.preventDefault()
              }}
              disabled={save.isPending}
            />
            <Label htmlFor="collection-target">{uiText("统一收件目标")}</Label>
            <DirectorySelect
              id="collection-target"
              value={targetMailboxId}
              onValueChange={setTargetMailboxId}
              disabled={save.isPending}
              placeholder={uiText("选择站内邮箱")}
              items={filtered}
              itemLabel={(target) =>
                target === retained
                  ? uiText("{0}（已选，未匹配）", [target.address])
                  : target.address
              }
            />
            {!hasMatches && (
              <div role="status" className="text-sm text-muted-foreground">
                {uiText(targets.length === 0 ? "没有可用的站内邮箱" : "没有匹配的站内邮箱")}
              </div>
            )}
            {targetMailboxId && !selected && (
              <div role="alert" className="text-sm text-destructive">
                {uiText("原目标不可用，请重新选择或关闭统一收件")}
              </div>
            )}
          </div>
        ))}
      {changed && (
        <div role="alert" className="text-sm text-destructive">
          {uiText("统一收件设置已变化，请重新打开后核对")}
        </div>
      )}
      {!changed && save.isError && (
        <div role="alert" className="text-sm text-destructive">
          {uiText(errorMessage(save.error))}
        </div>
      )}
      {savedTargetMailboxId && <DeliveryJobs mailboxId={savedTargetMailboxId} />}
      <DialogFooter>
        <Button
          type="submit"
          className="min-w-0 max-w-full"
          disabled={blocked}
          aria-busy={save.isPending}
        >
          <ActionLabel icon={Save} pendingText={save.isPending ? uiText("保存中...") : undefined}>
            {uiText("保存")}
          </ActionLabel>
        </Button>
      </DialogFooter>
    </form>
  )
}

// 先由后端按目标和状态筛选。全站最近 100 条可能都是其他邮箱或已完成的投递。
const DeliveryJobs = memo(function DeliveryJobs({ mailboxId }: { mailboxId: string }) {
  useLanguage()
  const visible = usePageVisible()
  const status = useQuery({
    queryKey: ["local-delivery-jobs", mailboxId, "snapshot"],
    queryFn: async ({ signal }) => {
      // 待处理先读，失败后读，任务转为失败时至少出现在其中一份结果中。
      const pending = await adminApi.localDeliveryJobs(mailboxId, "pending", signal)
      const failed = await adminApi.localDeliveryJobs(mailboxId, "failed", signal)
      return { pending, failed }
    },
    staleTime: 0,
    refetchOnWindowFocus: true,
    refetchInterval: (query) =>
      visible && (query.state.data?.pending.items.length || query.state.data?.pending.hasMore)
        ? 5000
        : false,
  })
  if (status.isError)
    return (
      <AdminRetryAlert
        aria-busy={status.isFetching}
        disabled={status.isFetching}
        onClick={() => {
          void status.refetch()
        }}
      >
        {uiText("无法加载本地投递状态")}
      </AdminRetryAlert>
    )
  if (!status.data) return null
  const { failed, pending } = status.data
  // 两次读取之间任务可能从投递中转为失败，优先显示终态。
  const failedIds = new Set(failed.items.map((job) => job.id))
  const jobs = [...failed.items, ...pending.items.filter((job) => !failedIds.has(job.id))]
  if (!jobs.length) return null
  return (
    <section className="space-y-2 rounded-lg border border-border/70 bg-muted/40 p-3">
      <h3 className="text-sm font-medium">{uiText("本地投递任务")}</h3>
      {(failed.hasMore || pending.hasMore) && (
        <p className="text-xs text-muted-foreground">{uiText("失败和待处理任务各显示最近 5 条")}</p>
      )}
      {jobs.map((job) => (
        <div key={job.id} className="space-y-1 text-sm">
          <div className="flex flex-wrap justify-between gap-2">
            <span>{deliveryJobStatusLabel(job.status)}</span>
            <span>{uiText("已尝试 {0} 次", [job.attempts])}</span>
          </div>
          {job.lastError && (
            <div className="break-words text-destructive">
              {uiText("原因：{0}", [deliveryJobErrorLabel(job.lastError)])}
            </div>
          )}
        </div>
      ))}
    </section>
  )
})
