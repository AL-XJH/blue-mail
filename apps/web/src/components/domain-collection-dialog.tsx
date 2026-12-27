import { useMemo, useRef, useState, type RefObject } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { api } from "@/lib/api"
import { uiText, useLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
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

type Collection = { enabled: boolean; targetMailboxId: string }
type Target = { id: string; address: string }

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
        <Button size="sm" variant="outline">
          {uiText("统一收件")}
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
          <CollectionEditor domainId={domainId} saving={saving} onSaved={() => setOpen(false)} />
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
  const settings = useQuery({
    queryKey: ["domain-collection", domainId],
    queryFn: () => api.domainCollection(domainId),
    staleTime: 0,
    refetchOnWindowFocus: false,
  })
  const targets = useQuery({
    queryKey: ["domain-collection-targets"],
    queryFn: api.domainCollectionTargets,
    staleTime: 0,
    refetchOnWindowFocus: false,
  })
  return settings.isError || targets.isError ? (
    <div className="space-y-3">
      <div role="alert" className="text-sm text-destructive">
        {uiText("无法加载统一收件设置")}
      </div>
      <Button
        variant="outline"
        disabled={settings.isFetching || targets.isFetching}
        onClick={() => {
          void settings.refetch()
          void targets.refetch()
        }}
      >
        {uiText("重试")}
      </Button>
    </div>
  ) : !settings.isFetchedAfterMount ||
    !targets.isFetchedAfterMount ||
    !settings.data ||
    !targets.data ? (
    <div role="status" className="py-6 text-sm text-muted-foreground">
      {uiText("加载中...")}
    </div>
  ) : (
    <CollectionForm
      key={domainId}
      domainId={domainId}
      initial={settings.data}
      targets={targets.data.items}
      saving={saving}
      onSaved={onSaved}
    />
  )
}

function CollectionForm({
  domainId,
  saving,
  initial,
  targets,
  onSaved,
}: EditorProps & {
  initial: Collection
  targets: Target[]
}) {
  useLanguage()
  const qc = useQueryClient()
  const [enabled, setEnabled] = useState(initial.enabled)
  const [targetMailboxId, setTargetMailboxId] = useState(initial.targetMailboxId)
  const [search, setSearch] = useState("")
  // 投递诊断跟随已保存配置；切换下拉但未保存时，不应提前展示另一个邮箱的任务。
  const savedTargetMailboxId = initial.enabled ? initial.targetMailboxId : ""
  const selected = targets.find((target) => target.id === targetMailboxId)
  const keyword = search.trim().toLowerCase()
  const filtered = useMemo(() => {
    if (!keyword) return targets
    return targets.filter(
      (target) => target.id === targetMailboxId || target.address.toLowerCase().includes(keyword)
    )
  }, [targets, targetMailboxId, keyword])
  const save = useMutation({
    mutationFn: () =>
      api.setDomainCollection(domainId, {
        enabled,
        targetMailboxId: enabled ? targetMailboxId : "",
      }),
    onSuccess: (data) => {
      qc.setQueryData(["domain-collection", domainId], data)
      onSaved()
    },
    onSettled: () => {
      saving.current = false
    },
  })
  const jobs = useQuery({
    queryKey: ["local-delivery-jobs"],
    queryFn: api.localDeliveryJobs,
    enabled: !!savedTargetMailboxId,
  })
  const deliveryJobs = savedTargetMailboxId
    ? (jobs.data?.items || []).filter(
        (job) =>
          job.targetMailboxId === savedTargetMailboxId &&
          (job.status === "failed" || job.status === "queued" || job.status === "sending")
      )
    : []
  return (
    <form
      className="space-y-5"
      onSubmit={(event) => {
        event.preventDefault()
        if (saving.current || (enabled && !selected)) return
        saving.current = true
        save.mutate()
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
      <div className="space-y-2">
        <Label htmlFor="collection-search">{uiText("搜索站内邮箱")}</Label>
        <Input
          id="collection-search"
          value={search}
          onChange={(event) => setSearch(event.target.value)}
          disabled={!enabled || save.isPending}
        />
        <Label htmlFor="collection-target">{uiText("统一收件目标")}</Label>
        <DirectorySelect
          id="collection-target"
          value={targetMailboxId}
          onValueChange={setTargetMailboxId}
          disabled={!enabled || save.isPending}
          placeholder={uiText("选择站内邮箱")}
          items={filtered}
          itemLabel={(target) => target.address}
        />
        {filtered.length === 0 && (
          <div role="status" className="text-sm text-muted-foreground">
            {uiText(targets.length === 0 ? "没有可用的站内邮箱" : "没有匹配的站内邮箱")}
          </div>
        )}
        {enabled && targetMailboxId && !selected && (
          <div role="alert" className="text-sm text-destructive">
            {uiText("原目标不可用，请重新选择或关闭统一收件")}
          </div>
        )}
      </div>
      {save.isError && (
        <div role="alert" className="text-sm text-destructive">
          {uiText(errorMessage(save.error))}
        </div>
      )}
      {savedTargetMailboxId && jobs.isError && (
        <div role="alert" className="text-sm text-destructive">
          {uiText("无法加载本地投递状态")}
        </div>
      )}
      {deliveryJobs.length > 0 && (
        <section className="space-y-2 rounded-lg border border-border/70 bg-muted/40 p-3">
          <h3 className="text-sm font-medium">{uiText("本地投递任务")}</h3>
          {deliveryJobs.slice(0, 5).map((job) => (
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
      )}
      <DialogFooter>
        <Button type="submit" disabled={save.isPending || (enabled && !selected)}>
          {save.isPending ? uiText("保存中...") : uiText("保存")}
        </Button>
      </DialogFooter>
    </form>
  )
}
