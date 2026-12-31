import { adminApi } from "@/lib/admin-api"
import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Copy, Plus, Trash2 } from "lucide-react"
import type { PermissionGroup, RegistrationInvite } from "@/lib/api-types"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import {
  authSessionGeneration,
  credentialMutationOptions,
  useAuthSession,
} from "@/lib/auth-session"
import { refreshAfterWrite } from "@/lib/query-cache"
import { copyToClipboard } from "@/lib/clipboard"
import { formatDate } from "@/lib/utils"
import { toast } from "@/hooks/use-toast"
import { AdminRetryAlert, AdminRetryButton, Empty } from "@/components/admin-fields"
import { clientPageSize } from "@/components/admin-config"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Badge } from "@/components/ui/badge"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
  DialogTrigger,
} from "@/components/ui/dialog"
import { DirectorySelect } from "@/components/ui/directory-select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"

const inviteKey = ["admin", "registration-invites"]
type InvitePage = Awaited<ReturnType<typeof adminApi.registrationInvites>>

function usableInvite(item: RegistrationInvite) {
  return item.remainingUses > 0 && !item.unavailableGroupIds?.length
}

export default function RegistrationInvitesPanel() {
  const { generation } = useAuthSession()
  return <InviteList key={generation} generation={generation} />
}

function InviteList({ generation }: { generation: number }) {
  useUiLanguage()

  const qc = useQueryClient()
  // 用上一页末行作为边界。并发新增或删除邀请码时，按偏移量翻页会重复或漏掉记录。
  const [cursors, setCursors] = React.useState<string[]>([])
  const cursor = cursors.at(-1) || ""
  const invitePage = cursors.length + 1
  const pageKey = [...inviteKey, cursor]
  const invites = useQuery({
    queryKey: pageKey,
    queryFn: ({ signal }) => adminApi.registrationInvites(cursor, clientPageSize, signal),
    // 注册会在列表外消耗次数。切回标签页或返回已缓存的游标页时都要重新核对余量。
    staleTime: 0,
    refetchOnWindowFocus: true,
  })
  const nextCursor = invites.data?.nextCursor
  // 刷新被拒绝时 React Query 仍保留旧页数据，不能继续显示或复制邀请码。
  const items = invites.isSuccess ? invites.data.items : []
  React.useEffect(() => {
    // 删除末页最后一项后回到上一页。加载中和请求失败时保留页码以便重试。
    if (
      invitePage > 1 &&
      invites.isSuccess &&
      invites.fetchStatus === "idle" &&
      items.length === 0
    ) {
      setCursors(cursors.slice(0, -1))
    }
  }, [cursors, invitePage, invites.fetchStatus, invites.isSuccess, items.length])
  const [removeItem, setRemoveItem] = React.useState<RegistrationInvite | null>(null)
  React.useEffect(() => {
    if (invites.isError) setRemoveItem(null)
  }, [invites.isError])
  // 旧实例尚在提交时，切走再返回也不能重复创建或删除。
  const busy = useIsMutating({ mutationKey: inviteKey }) > 0
  const reading = invites.fetchStatus !== "idle"
  const staleRemoval = !!removeItem && !items.includes(removeItem)
  // 缓存更新先于组件渲染。只接受仍在当前页、且计数和授权均未变化的原记录。
  function stillReviewed(item: RegistrationInvite) {
    const page = qc.getQueryState<InvitePage>(pageKey)
    return (
      generation === authSessionGeneration() &&
      page?.status === "success" &&
      page.fetchStatus === "idle" &&
      !page.isInvalidated &&
      page.data?.items.includes(item) &&
      !qc.isMutating({ mutationKey: inviteKey })
    )
  }
  async function copyInvite(item: RegistrationInvite) {
    if (!usableInvite(item) || !stillReviewed(item)) return
    const ok = await copyToClipboard(item.code)
    if (generation === authSessionGeneration())
      toast({ title: uiText(ok ? "邀请码已复制" : "复制失败，请手动选择") })
  }
  function reportFailure(error: Error, title: string) {
    const uncertain =
      !(error instanceof ApiError) || [0, 408].includes(error.status) || error.status >= 500
    if (uncertain) void refreshAfterWrite(qc, inviteKey)
    toast({
      title: uiText(uncertain ? "无法确认邀请码操作结果，请核对最新列表" : title),
      description: errorMessage(error),
      variant: "destructive",
    })
  }
  const remove = useMutation({
    mutationKey: inviteKey,
    ...credentialMutationOptions,
    // mutation 只需持有 ID 与版本，不保存邀请码明文。
    mutationFn: ({ id, revision, cursor }: { id: string; revision: string; cursor: string }) => {
      if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      const page = qc.getQueryState<InvitePage>([...inviteKey, cursor])
      if (
        page?.status !== "success" ||
        page.fetchStatus !== "idle" ||
        page.isInvalidated ||
        !page.data?.items.some((row) => row.id === id && row.revision === revision)
      )
        throw new ApiError(409, "邀请码已变更或删除，请取消后重新核对。")
      return adminApi.deleteRegistrationInvite(id)
    },
    onSettled: (_, error, { id }) => {
      if (generation !== authSessionGeneration()) return
      if (error && !(error instanceof ApiError && error.status === 404)) {
        setRemoveItem(null)
        reportFailure(error, "删除失败")
        return
      }
      // 回查失败也不能继续展示已删除的邀请码。先取消旧读取，避免取消时回滚本地补丁。
      void qc.cancelQueries({ queryKey: inviteKey })
      qc.setQueriesData<InvitePage>({ queryKey: inviteKey }, (current) =>
        current?.items.some((item) => item.id === id)
          ? { ...current, items: current.items.filter((item) => item.id !== id) }
          : undefined
      )
      void qc.invalidateQueries({ queryKey: inviteKey })
      setRemoveItem(null)
      toast({ title: uiText("邀请码已删除") })
    },
  })
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="font-medium">{uiText("邀请码")}</div>
        </div>
        <CreateInviteDialog
          busy={busy}
          onCreated={() => {
            // 创建完成后只读取首页。历史页保留失效标记，下次打开时再按游标读取。
            void qc.cancelQueries({ queryKey: inviteKey })
            void qc.invalidateQueries({ queryKey: inviteKey, refetchType: "none" })
            setCursors([])
            // 若首页本来就有观察者，切换游标不会触发请求。
            void qc.refetchQueries({ queryKey: [...inviteKey, ""], exact: true, type: "active" })
          }}
          reportFailure={reportFailure}
        />
      </div>
      <div className="overflow-x-auto rounded-lg border border-border/70">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{uiText("邀请码")}</TableHead>
              <TableHead>{uiText("用户组")}</TableHead>
              <TableHead>{uiText("使用情况")}</TableHead>
              <TableHead>{uiText("创建人")}</TableHead>
              <TableHead>{uiText("创建时间")}</TableHead>
              <TableHead className="w-14" />
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((item) => (
              <TableRow key={item.id}>
                <TableCell>
                  <div className="flex min-w-48 items-center gap-2">
                    <span className="font-mono text-sm">{item.code}</span>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="size-8"
                      title={uiText("复制邀请码")}
                      aria-label={uiText("复制邀请码")}
                      disabled={busy || reading || !usableInvite(item)}
                      onClick={() => void copyInvite(item)}
                    >
                      <Copy className="h-4 w-4" />
                    </Button>
                  </div>
                </TableCell>
                <TableCell className="whitespace-nowrap">
                  {(item.permissionGroups || []).length === 0 ? (
                    <span className="text-sm text-muted-foreground">{uiText("默认用户组")}</span>
                  ) : (
                    <div className="flex flex-wrap gap-1">
                      {item.permissionGroups.map((group) => (
                        <Badge
                          key={group.id}
                          variant={
                            item.unavailableGroupIds?.includes(group.id)
                              ? "destructive"
                              : "secondary"
                          }
                          className="font-normal"
                        >
                          {group.id === "pg_super_admin" || group.id === "pg_regular_user"
                            ? uiText(group.name)
                            : group.name}
                        </Badge>
                      ))}
                    </div>
                  )}
                </TableCell>
                <TableCell className="whitespace-nowrap">
                  {uiText("{0}", [item.usedCount])} / {uiText("{0}", [item.maxUses])}{" "}
                  <span className="text-muted-foreground">
                    {uiText("（剩余 {0}）", [item.remainingUses])}
                  </span>
                </TableCell>
                <TableCell className="whitespace-nowrap text-muted-foreground">
                  {item.createdByEmail || "-"}
                </TableCell>
                <TableCell className="whitespace-nowrap text-muted-foreground">
                  {formatDate(item.createdAt)}
                </TableCell>
                <TableCell>
                  <Button
                    type="button"
                    variant="destructive"
                    size="icon"
                    className="size-8"
                    disabled={busy || reading}
                    title={uiText("删除邀请码")}
                    aria-label={uiText("删除邀请码")}
                    onClick={() => setRemoveItem(item)}
                  >
                    <Trash2 className="h-4 w-4" />
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {invites.isLoading && <Empty state="loading" text={uiText("正在加载邀请码...")} />}
      {invites.isError && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-center gap-3 rounded-lg border border-destructive/25 bg-destructive/5 p-3 text-sm wrap-anywhere text-destructive"
        >
          {uiText("无法加载邀请码")}
          <AdminRetryButton disabled={invites.isFetching} onClick={() => void invites.refetch()} />
        </div>
      )}
      {invites.isSuccess && invitePage === 1 && items.length === 0 && (
        <Empty text={uiText("暂无邀请码")} />
      )}
      {(invitePage > 1 || nextCursor) && (
        <div className="@container flex flex-wrap items-center justify-end gap-2">
          <span className="min-w-0 text-right text-xs wrap-anywhere tabular-nums text-muted-foreground @max-[14rem]:w-full">
            {uiText("第 {0} 页", [invitePage])}
          </span>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={invitePage <= 1}
            onClick={() => setCursors(cursors.slice(0, -1))}
          >
            {uiText("上一页")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={
              invites.fetchStatus !== "idle" ||
              !invites.isSuccess ||
              !nextCursor ||
              cursors.includes(nextCursor)
            }
            onClick={() => {
              if (nextCursor && qc.getQueryData(pageKey) === invites.data)
                setCursors([...cursors, nextCursor])
            }}
          >
            {uiText("下一页")}
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={!!removeItem && !invites.isError}
        title={uiText("删除邀请码")}
        description={
          staleRemoval
            ? uiText("邀请码已变更或删除，请取消后重新核对。")
            : removeItem
              ? uiText("邀请码 {0} 删除后将立即失效。", [removeItem.code])
              : ""
        }
        confirmText={uiText("删除")}
        destructive
        pending={remove.isPending}
        confirmDisabled={busy || reading || staleRemoval}
        onOpenChange={(open) => {
          if (!open) setRemoveItem(null)
        }}
        onConfirm={() => {
          if (removeItem && stillReviewed(removeItem))
            remove.mutate({ id: removeItem.id, revision: removeItem.revision, cursor })
        }}
      />
    </div>
  )
}

const groupKey = ["admin", "permission-groups"]
type GroupDirectory = Awaited<ReturnType<typeof adminApi.permissionGroups>>

// 不因其他成员加入而丢掉选择，但同一 ID 的授权与限额也可能变化。
function sameGrant(reviewed: PermissionGroup, current?: PermissionGroup) {
  if (reviewed === current) return true
  if (
    !current ||
    reviewed.id !== current.id ||
    reviewed.name !== current.name ||
    reviewed.system !== current.system ||
    reviewed.description !== current.description
  )
    return false
  const permissions = new Set(current.permissions)
  if (
    reviewed.permissions.length !== permissions.size ||
    !reviewed.permissions.every((key) => permissions.has(key))
  )
    return false
  const limits = reviewed.limits
  if (!limits || !current.limits) return limits === current.limits
  return (Object.keys(limits) as (keyof typeof limits)[]).every(
    (key) => limits[key] === current.limits[key]
  )
}

// 创建草稿只影响弹窗，输入邀请码和次数时无需重绘已加载的整页记录。
function CreateInviteDialog({
  busy,
  onCreated,
  reportFailure,
}: {
  busy: boolean
  onCreated: () => void
  reportFailure: (error: Error, title: string) => void
}) {
  const qc = useQueryClient()
  const [createOpen, setCreateOpen] = React.useState(false)
  const [code, setCode] = React.useState("")
  // 存字符串：受控 number 输入框清空时 Number("") 会回填为 0。
  const [maxUses, setMaxUses] = React.useState("1")
  const generation = authSessionGeneration()
  const [selected, setSelected] = React.useState<PermissionGroup>()
  const groups = useQuery({
    queryKey: groupKey,
    queryFn: ({ signal }) => adminApi.permissionGroups(signal),
    enabled: createOpen,
  })
  // pg_super_admin and pg_regular_user are not assignable: the former would let a
  // code hand out super administrator rights, the latter is inherited by everyone.
  const assignableGroups = React.useMemo(
    () => [
      { id: "none", name: uiText("默认用户组") },
      ...(groups.data?.items || []).filter(
        (item) => item.id !== "pg_super_admin" && item.id !== "pg_regular_user"
      ),
    ],
    [groups.data?.items]
  )
  const staleGroup =
    !!selected &&
    !sameGrant(
      selected,
      groups.data?.items.find((group) => group.id === selected.id)
    )
  const unavailable =
    !!selected && (staleGroup || !groups.isSuccess || groups.fetchStatus !== "idle")
  const submitting = React.useRef(false)
  const create = useMutation({
    mutationKey: inviteKey,
    ...credentialMutationOptions,
    mutationFn: ({
      code,
      maxUses,
      group,
    }: {
      code?: string
      maxUses: number
      group?: PermissionGroup
    }) => {
      if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      if (group) {
        const current = qc.getQueryState<GroupDirectory>(groupKey)
        if (
          current?.status !== "success" ||
          current.fetchStatus !== "idle" ||
          current.isInvalidated ||
          !sameGrant(
            group,
            current.data?.items.find((item) => item.id === group.id)
          )
        )
          throw new ApiError(409, "用户组已变化，请重新核对。")
      }
      return adminApi.createRegistrationInvite({
        code,
        maxUses,
        permissionGroupIds: group ? [group.id] : [],
      })
    },
    onSettled: () => {
      submitting.current = false
      create.reset()
    },
    onSuccess: () => {
      if (generation !== authSessionGeneration()) return
      onCreated()
      setCreateOpen(false)
      setCode("")
      setMaxUses("1")
      setSelected(undefined)
      // 全局通知在退出管理页后仍会显示，明文只在受限列表中提供。
      toast({ title: uiText("邀请码已创建") })
    },
    onError: (error) => {
      if (generation === authSessionGeneration()) reportFailure(error, "创建失败")
    },
  })
  const submitCreate = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    event.stopPropagation()
    if (busy || submitting.current || qc.isMutating({ mutationKey: inviteKey })) return
    if (unavailable) {
      toast({ title: uiText("请重新选择用户组"), variant: "destructive" })
      return
    }
    if (code.trim() && !/^[a-zA-Z0-9_-]{4,64}$/.test(code.trim())) {
      toast({ title: uiText("邀请码须为 4 到 64 位字母、数字、短横线或下划线") })
      return
    }
    const parsedMaxUses = maxUses.trim() === "" ? Number.NaN : Number(maxUses)
    if (!Number.isInteger(parsedMaxUses) || parsedMaxUses < 1 || parsedMaxUses > 1_000_000) {
      toast({ title: uiText("可用次数必须在 1 到 1000000 之间") })
      return
    }
    submitting.current = true
    create.mutate({
      code: code.trim() || undefined,
      maxUses: parsedMaxUses,
      group: selected,
    })
  }
  return (
    <Dialog
      open={createOpen}
      onOpenChange={(open) => {
        if (!submitting.current) setCreateOpen(open)
      }}
    >
      <DialogTrigger asChild>
        <Button type="button" size="sm" className="min-w-0 max-w-full" disabled={busy}>
          <ActionLabel icon={Plus}>{uiText("创建邀请码")}</ActionLabel>
        </Button>
      </DialogTrigger>
      <DialogContent closeDisabled={create.isPending} aria-busy={create.isPending}>
        <DialogHeader>
          <DialogTitle>{uiText("创建邀请码")}</DialogTitle>
        </DialogHeader>
        <form className="space-y-4" onSubmit={submitCreate}>
          <div className="space-y-2">
            <Label htmlFor="registrationInviteCode">{uiText("邀请码")}</Label>
            <Input
              id="registrationInviteCode"
              disabled={busy}
              value={code}
              onChange={(event) => setCode(event.target.value)}
              maxLength={64}
              autoComplete="off"
              className="font-mono uppercase"
              placeholder={uiText("留空自动生成")}
            />
          </div>
          <div className="space-y-2">
            <Label htmlFor="registrationInviteMaxUses">{uiText("可用次数")}</Label>
            <Input
              id="registrationInviteMaxUses"
              disabled={busy}
              type="number"
              min={1}
              max={1_000_000}
              value={maxUses}
              onChange={(event) => setMaxUses(event.target.value)}
            />
          </div>
          <div className="space-y-2">
            <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
              <Label htmlFor="registrationInviteGroup">{uiText("注册后加入的用户组")}</Label>
              <span className="text-xs text-muted-foreground">{uiText("留空则仅普通用户")}</span>
            </div>
            <DirectorySelect
              id="registrationInviteGroup"
              disabled={busy}
              value={staleGroup ? "" : selected?.id || "none"}
              placeholder={uiText("请重新选择用户组")}
              onValueChange={(value) => {
                if (value === "none") setSelected(undefined)
                else {
                  const group = groups.data?.items.find((item) => item.id === value)
                  if (group && assignableGroups.includes(group)) setSelected(group)
                }
              }}
              items={assignableGroups}
              itemLabel={(group) => group.name}
            />
            {groups.isError ? (
              <AdminRetryAlert
                disabled={groups.isFetching || busy}
                onClick={() => void groups.refetch()}
              >
                {uiText("用户组加载失败")}
              </AdminRetryAlert>
            ) : staleGroup ? (
              <p role="alert" className="text-sm text-destructive">
                {uiText("用户组已变化，请重新选择用户组。")}
              </p>
            ) : null}
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => setCreateOpen(false)}
              disabled={create.isPending}
            >
              <span className="truncate">{uiText("取消")}</span>
            </Button>
            <Button type="submit" className="min-w-0 max-w-full" disabled={busy || unavailable}>
              <ActionLabel
                icon={Plus}
                pendingText={create.isPending ? uiText("创建中...") : undefined}
              >
                {uiText("创建")}
              </ActionLabel>
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
