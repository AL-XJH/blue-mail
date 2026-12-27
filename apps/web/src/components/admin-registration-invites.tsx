import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Copy, Plus, Trash2 } from "lucide-react"
import { api, type RegistrationInvite } from "@/lib/api"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { authSessionGeneration, credentialMutationOptions } from "@/lib/auth-session"
import { refreshAfterWrite } from "@/lib/query-cache"
import { copyToClipboard } from "@/lib/clipboard"
import { formatDate } from "@/lib/utils"
import { toast } from "@/hooks/use-toast"
import { Empty } from "@/components/admin-fields"
import { clientPageSize } from "@/components/admin-config"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Badge } from "@/components/ui/badge"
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"

const inviteKey = ["admin", "registration-invites"]

export default function RegistrationInvitesPanel() {
  useUiLanguage()

  const qc = useQueryClient()
  const [invitePage, setInvitePage] = React.useState(1)
  // 接口只返回当前窗口，默认上限 200。多取一条判断是否还有下一页。
  const invites = useQuery({
    queryKey: [...inviteKey, invitePage],
    queryFn: ({ signal }) =>
      api.registrationInvites((invitePage - 1) * clientPageSize, clientPageSize + 1, signal),
  })
  // 刷新被拒绝时 React Query 仍保留旧页数据，不能继续显示或复制邀请码。
  const items = invites.isSuccess ? invites.data.items : []
  React.useEffect(() => {
    // 删除末页最后一项后回到上一页。加载中和请求失败时保留页码以便重试。
    if (invitePage > 1 && invites.isSuccess && !invites.isFetching && items.length === 0) {
      setInvitePage(invitePage - 1)
    }
  }, [invitePage, invites.isFetching, invites.isSuccess, items.length])
  const [createOpen, setCreateOpen] = React.useState(false)
  const [code, setCode] = React.useState("")
  // 存字符串：受控 number 输入框清空时 Number("") 会回填为 0。
  const [maxUses, setMaxUses] = React.useState("1")
  const [groupId, setGroupId] = React.useState("")
  const [removeItem, setRemoveItem] = React.useState<RegistrationInvite | null>(null)
  React.useEffect(() => {
    if (invites.isError) setRemoveItem(null)
  }, [invites.isError])
  const groups = useQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: api.permissionGroups,
    enabled: createOpen,
  })
  // pg_super_admin and pg_regular_user are not assignable: the former would let a
  // code hand out super administrator rights, the latter is inherited by everyone.
  const assignableGroups = (groups.data?.items || []).filter(
    (item) => item.id !== "pg_super_admin" && item.id !== "pg_regular_user"
  )
  // 旧实例尚在提交时，切走再返回也不能重复创建或删除。
  const busy = useIsMutating({ mutationKey: inviteKey }) > 0
  const submitting = React.useRef(false)
  function reportFailure(error: Error, title: string) {
    const uncertain = !(error instanceof ApiError) || error.status === 0 || error.status >= 500
    if (uncertain) void refreshAfterWrite(qc, inviteKey)
    toast({
      title: uiText(uncertain ? "无法确认邀请码操作结果，请核对最新列表" : title),
      description: errorMessage(error),
      variant: "destructive",
    })
  }
  const create = useMutation({
    mutationKey: inviteKey,
    ...credentialMutationOptions,
    onMutate: authSessionGeneration,
    mutationFn: api.createRegistrationInvite,
    onSettled: () => {
      submitting.current = false
      create.reset()
    },
    onSuccess: (_, _payload, generation) => {
      if (generation !== authSessionGeneration()) return
      void refreshAfterWrite(qc, inviteKey)
      setInvitePage(1)
      setCreateOpen(false)
      setCode("")
      setMaxUses("1")
      setGroupId("")
      // 全局通知在退出管理页后仍会显示，明文只在受限列表中提供。
      toast({ title: uiText("邀请码已创建") })
    },
    onError: (error, _, generation) => {
      if (generation === authSessionGeneration()) reportFailure(error, "创建失败")
    },
  })
  const remove = useMutation({
    mutationKey: inviteKey,
    ...credentialMutationOptions,
    onMutate: authSessionGeneration,
    mutationFn: api.deleteRegistrationInvite,
    onSettled: (_, error, id, generation) => {
      if (generation !== authSessionGeneration()) return
      if (error && !(error instanceof ApiError && error.status === 404)) {
        reportFailure(error, "删除失败")
        return
      }
      // 回查失败也不能继续展示已删除的邀请码。先取消旧读取，避免取消时回滚本地补丁。
      void qc.cancelQueries({ queryKey: inviteKey })
      qc.setQueriesData<Awaited<ReturnType<typeof api.registrationInvites>>>(
        { queryKey: inviteKey },
        (current) =>
          current?.items.some((item) => item.id === id)
            ? { ...current, items: current.items.filter((item) => item.id !== id) }
            : undefined
      )
      void qc.invalidateQueries({ queryKey: inviteKey })
      setRemoveItem(null)
      toast({ title: uiText("邀请码已删除") })
    },
  })
  const submitCreate = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    event.stopPropagation()
    if (busy || submitting.current || qc.isMutating({ mutationKey: inviteKey })) return
    if (groupId && (!groups.isSuccess || !assignableGroups.some((item) => item.id === groupId))) {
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
      permissionGroupIds: groupId ? [groupId] : [],
    })
  }
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="font-medium">{uiText("邀请码")}</div>
        </div>
        <Dialog
          open={createOpen}
          onOpenChange={(open) => {
            if (!submitting.current) setCreateOpen(open)
          }}
        >
          <DialogTrigger asChild>
            <Button type="button" size="sm" disabled={busy}>
              <Plus className="h-4 w-4" />
              {uiText("创建邀请码")}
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
                  <Label>{uiText("注册后加入的用户组")}</Label>
                  <span className="text-xs text-muted-foreground">
                    {uiText("留空则仅普通用户")}
                  </span>
                </div>
                <Select
                  disabled={busy}
                  value={groupId || "none"}
                  onValueChange={(value) => setGroupId(value === "none" ? "" : value)}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="none">{uiText("默认用户组")}</SelectItem>
                    {assignableGroups.map((item) => (
                      <SelectItem key={item.id} value={item.id}>
                        {item.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <DialogFooter>
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => setCreateOpen(false)}
                  disabled={create.isPending}
                >
                  {uiText("取消")}
                </Button>
                <Button type="submit" disabled={busy}>
                  {create.isPending ? uiText("创建中...") : uiText("创建")}
                </Button>
              </DialogFooter>
            </form>
          </DialogContent>
        </Dialog>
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
            {items.slice(0, clientPageSize).map((item) => (
              <TableRow key={item.id}>
                <TableCell>
                  <div className="flex min-w-48 items-center gap-2">
                    <span className="font-mono text-sm">{item.code}</span>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon"
                      className="h-8 w-8"
                      title={uiText("复制邀请码")}
                      aria-label={uiText("复制邀请码")}
                      onClick={() =>
                        void copyToClipboard(item.code).then((ok) =>
                          toast({ title: uiText(ok ? "邀请码已复制" : "复制失败，请手动选择") })
                        )
                      }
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
                        <Badge key={group.id} variant="secondary" className="font-normal">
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
                    variant="ghost"
                    size="icon"
                    className="text-destructive hover:bg-destructive/10 hover:text-destructive"
                    disabled={busy}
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
      {invites.isLoading && <Empty text={uiText("正在加载邀请码...")} />}
      {invites.isError && (
        <div role="alert" className="flex items-center justify-center gap-2">
          {uiText("无法加载邀请码")}
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={invites.isFetching}
            onClick={() => void invites.refetch()}
          >
            {uiText("重试")}
          </Button>
        </div>
      )}
      {invites.isSuccess && invitePage === 1 && items.length === 0 && (
        <Empty text={uiText("暂无邀请码")} />
      )}
      {(invitePage > 1 || items.length > clientPageSize) && (
        <div className="flex items-center justify-end gap-2 text-xs text-muted-foreground">
          {uiText("第 {0} 页", [invitePage])}
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={invitePage <= 1}
            onClick={() => setInvitePage(invitePage - 1)}
          >
            {uiText("上一页")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={invites.isFetching || invites.isError || items.length <= clientPageSize}
            onClick={() => setInvitePage(invitePage + 1)}
          >
            {uiText("下一页")}
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={!!removeItem && !invites.isError}
        title={uiText("删除邀请码")}
        description={removeItem ? uiText("邀请码 {0} 删除后将立即失效。", [removeItem.code]) : ""}
        confirmText={uiText("删除")}
        destructive
        pending={remove.isPending}
        onOpenChange={(open) => {
          if (!open) setRemoveItem(null)
        }}
        onConfirm={() => {
          if (removeItem && !qc.isMutating({ mutationKey: inviteKey })) remove.mutate(removeItem.id)
        }}
      />
    </div>
  )
}
