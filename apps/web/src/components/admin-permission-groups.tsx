import { adminApi } from "@/lib/admin-api"
import { localizePermissionInfo } from "@/lib/permission-translations"
import { createTextMatcher } from "@/lib/text-matcher"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { parsePermissionQuota } from "@/lib/validation"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import * as React from "react"
import { useIsMutating, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Ellipsis, Plus, RotateCcw, Search } from "lucide-react"
import type {
  PermissionGroup,
  PermissionInfo,
  PermissionKey,
  PermissionLimits,
  User,
} from "@/lib/api-types"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Badge } from "@/components/ui/badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { ConfirmDialog } from "@/components/confirm-dialog"
import {
  defaultPermissionLimits,
  groupPermissionCatalog,
  paginateSlice,
  permissionLimitText as limitText,
} from "@/components/admin-config"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import { authSessionGeneration } from "@/lib/auth-session"
import { invalidateAdmin } from "@/lib/admin-cache"
import { Field } from "@/components/admin-form-fields"
import { Empty, ListSkeleton } from "@/components/admin-fields"
import { PaginationBar } from "@/components/ui/pagination-bar"

const writeKey = ["admin-permission-group-write"]
type GroupInput = Parameters<typeof adminApi.createPermissionGroup>[0]
type GroupChange =
  | { kind: "save"; group?: PermissionGroup; payload: GroupInput }
  | { kind: "delete"; group: PermissionGroup }

function mayEdit(user: User | undefined, group: PermissionGroup) {
  return (
    group.id !== "pg_super_admin" &&
    hasPermission(user, "admin.permission_groups.update") &&
    (user?.role === "admin" ||
      (!group.system &&
        user?.permissionGroupIds?.includes(group.id) &&
        group.permissions.every((key) => hasPermission(user, key))))
  )
}

function mayDelete(user: User | undefined, group: PermissionGroup) {
  return (
    !group.system &&
    group.userCount === 0 &&
    hasPermission(user, "admin.permission_groups.delete") &&
    group.permissions.every((key) => hasPermission(user, key))
  )
}

function useGroupWrite(onSuccess: () => void) {
  const qc = useQueryClient()
  const generation = authSessionGeneration()
  const write = useMutation({
    mutationKey: writeKey,
    networkMode: "always",
    retry: false,
    mutationFn: async ({ change, generation }: { change: GroupChange; generation: number }) => {
      if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
      // 弹窗打开后，列表或成员资格可能已刷新，React 还没渲染出新快照。
      const latest = qc.getQueryState<{ items: PermissionGroup[] }>(["admin", "permission-groups"])
      const identity = qc.getQueryState<{ user: User }>(["me"])
      const actor = identity?.status === "success" ? identity.data?.user : undefined
      const { group } = change
      const allowed =
        change.kind === "delete"
          ? mayDelete(actor, change.group)
          : (group
              ? mayEdit(actor, group)
              : hasPermission(actor, "admin.permission_groups.create")) &&
            change.payload.permissions.every((key) => hasPermission(actor, key))
      if (
        !allowed ||
        latest?.status !== "success" ||
        latest.fetchStatus !== "idle" ||
        latest.isInvalidated ||
        (group && !latest.data?.items.includes(group))
      )
        throw new ApiError(409, "权限组或操作权限已变化，请刷新后重新核对")
      if (change.kind === "delete") return adminApi.deletePermissionGroup(change.group.id)
      return group
        ? adminApi.updatePermissionGroup(group.id, change.payload)
        : adminApi.createPermissionGroup(change.payload)
    },
    onSuccess: (_, { change, generation }) => {
      if (generation !== authSessionGeneration()) return
      onSuccess()
      invalidateAdmin(qc)
      toast({
        title: uiText(
          change.kind === "delete" ? "权限组已删除" : change.group ? "权限组已更新" : "权限组已创建"
        ),
      })
    },
    onError: (error, { change, generation }) => {
      if (generation !== authSessionGeneration()) return
      const status = error instanceof ApiError ? error.status : 0
      const uncertain = !status || status === 408 || status >= 500
      if (uncertain || [403, 404, 409].includes(status)) invalidateAdmin(qc)
      toast({
        title: uiText(
          uncertain
            ? "无法确认操作结果，请核对最新权限组"
            : change.kind === "delete"
              ? "删除失败"
              : "保存失败"
        ),
        description: errorMessage(error),
        variant: "destructive",
      })
    },
  })
  function submit(change: GroupChange) {
    if (!qc.isMutating({ mutationKey: writeKey })) write.mutate({ change, generation })
  }
  return { submit, isPending: write.isPending }
}

export default function PermissionGroupsSection({
  groups,
  catalog: rawCatalog,
  loading,
  failed,
  refreshing,
  onRefresh,
}: {
  groups: PermissionGroup[]
  catalog: PermissionInfo[]
  loading: boolean
  failed: boolean
  refreshing: boolean
  onRefresh: () => void
}) {
  useUiLanguage()

  const me = useMe()
  const user = me.data?.user
  const busy = useIsMutating({ mutationKey: writeKey }) > 0
  const [query, setQuery] = React.useState("")
  const debouncedQuery = useDebouncedValue(query, 300)
  const [groupPage, setGroupPage] = React.useState(1)
  const [editing, setEditing] = React.useState<PermissionGroup | null>(null)
  const [removing, setRemoving] = React.useState<PermissionGroup | null>(null)
  const unavailable = failed || (!loading && !rawCatalog.length)
  const canCreate = hasPermission(user, "admin.permission_groups.create")
  const editChanged = editing && (!groups.includes(editing) || !mayEdit(user, editing))
  const deleteChanged = removing && (!groups.includes(removing) || !mayDelete(user, removing))
  const remove = useGroupWrite(() => setRemoving(null))
  const catalog = React.useMemo(() => rawCatalog.map(localizePermissionInfo), [rawCatalog])
  const labelByKey = React.useMemo(
    () => new Map(catalog.map((item) => [item.key, item.label])),
    [catalog]
  )
  const filtered = React.useMemo(() => {
    const keyword = debouncedQuery.trim().toLowerCase()
    if (!keyword) return groups
    return groups.filter(
      (group) =>
        group.name.toLowerCase().includes(keyword) ||
        group.description?.toLowerCase().includes(keyword) ||
        group.permissions.some(
          (key) =>
            key.toLowerCase().includes(keyword) ||
            labelByKey.get(key)?.toLowerCase().includes(keyword)
        )
    )
  }, [groups, debouncedQuery, labelByKey])
  React.useEffect(() => {
    setGroupPage(1)
  }, [debouncedQuery])
  const groupSlice = paginateSlice(filtered, groupPage)
  if (groupPage !== groupSlice.page && !loading && !unavailable && !refreshing) {
    setGroupPage(groupSlice.page)
  }
  // 当前接口返回每个组的限额。仅旧数据缺失时整页共用一次兜底查询。
  const defaults = useQuery({
    queryKey: ["admin", "permission-limits", "defaults"],
    queryFn: adminApi.defaultPermissionLimits,
    enabled: groupSlice.rows.some((group) => !group.limits),
  })
  const grantable = React.useMemo(
    () => catalog.filter((entry) => hasPermission(user, entry.key)),
    [catalog, user]
  )
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-col gap-3 md:flex-row md:flex-wrap md:items-center md:justify-between">
          <div>
            <CardTitle>{uiText("权限组管理")}</CardTitle>
          </div>
          <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-w-0 max-w-full"
              disabled={refreshing}
              onClick={onRefresh}
            >
              <RefreshIcon active={refreshing} icon={unavailable ? RotateCcw : undefined} />
              <span className="truncate">{uiText(unavailable ? "重试" : "刷新")}</span>
            </Button>
            {canCreate && !!rawCatalog.length && (
              <PermissionGroupDialog
                catalog={grantable}
                disabled={busy || refreshing || unavailable || loading}
                changed={unavailable}
              />
            )}
          </div>
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        {unavailable && (
          <p role="alert" className="text-sm text-destructive">
            {uiText("权限组或权限目录加载失败，请重试")}
          </p>
        )}
        <div className="relative">
          <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
          <Input
            type="search"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder={uiText("搜索权限组、说明、权限名称或权限键")}
            aria-label={uiText("搜索权限组、说明、权限名称或权限键")}
            className="pl-9"
          />
        </div>
        <div className="grid gap-3 lg:grid-cols-2">
          {loading && <ListSkeleton />}
          {!loading &&
            groupSlice.rows.map((group) => (
              <div key={group.id} className="rounded-lg bg-muted/40 p-4">
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <div className="font-medium">
                        {group.id === "pg_super_admin" || group.id === "pg_regular_user"
                          ? uiText(group.name)
                          : group.name}
                      </div>
                      {group.system && <Badge variant="outline">{uiText("系统组")}</Badge>}
                      {!group.system && <Badge variant="secondary">{uiText("自定义")}</Badge>}
                      <Badge variant="outline">{uiText("{0} 人", [group.userCount])}</Badge>
                    </div>
                    <div className="mt-1 line-clamp-2 text-sm text-muted-foreground">
                      {group.system
                        ? uiText(group.description)
                        : group.description || uiText("未填写说明")}
                    </div>
                  </div>
                  {!unavailable && (mayEdit(user, group) || mayDelete(user, group)) && (
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button
                          variant="ghost"
                          size="icon"
                          disabled={busy || refreshing}
                          aria-label={uiText("更多操作")}
                        >
                          <Ellipsis className="h-4 w-4" />
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem
                          disabled={!mayEdit(user, group)}
                          onSelect={() => setEditing(group)}
                        >
                          {uiText("编辑权限组")}
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          variant="destructive"
                          disabled={!mayDelete(user, group)}
                          onSelect={() => setRemoving(group)}
                        >
                          {uiText("删除权限组")}
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  )}
                </div>
                <PermissionBadges permissions={group.permissions} labelByKey={labelByKey} />
                <PermissionLimitBadges
                  value={group.limits || defaults.data || defaultPermissionLimits}
                />
              </div>
            ))}
        </div>
        {!loading && !unavailable && filtered.length === 0 && (
          <Empty text={uiText("暂无匹配的权限组")} />
        )}
        <PaginationBar
          page={groupSlice.page}
          totalPages={groupSlice.totalPages}
          totalItems={filtered.length}
          onPageChange={setGroupPage}
        />
      </CardContent>
      {editing && (
        <PermissionGroupDialog
          group={editing}
          catalog={grantable}
          disabled={busy || refreshing || loading}
          changed={!!editChanged || unavailable}
          open={!!editing}
          onOpenChange={(open) => {
            if (!open) setEditing(null)
          }}
        />
      )}
      <ConfirmDialog
        open={!!removing}
        title="删除权限组？"
        description={
          deleteChanged
            ? "权限组已变化，请关闭窗口重新核对"
            : uiMessage("{0} 删除后不能再分配给用户。", [removing?.name || ""])
        }
        confirmText="删除权限组"
        destructive
        pending={remove.isPending}
        confirmDisabled={unavailable || loading || refreshing || busy || !!deleteChanged}
        onOpenChange={(open) => {
          if (!open) setRemoving(null)
        }}
        onConfirm={() => removing && remove.submit({ kind: "delete", group: removing })}
      />
    </Card>
  )
}

function PermissionGroupDialog({
  group,
  catalog,
  changed,
  disabled,
  open,
  onOpenChange,
}: {
  group?: PermissionGroup
  disabled: boolean
  changed?: boolean
  catalog: PermissionInfo[]
  open?: boolean
  onOpenChange?: (open: boolean) => void
}) {
  useUiLanguage()

  const [internalOpen, setInternalOpen] = React.useState(false)
  const dialogOpen = open ?? internalOpen
  const setDialogOpen = onOpenChange ?? setInternalOpen
  const defaultLimitsQuery = useQuery({
    queryKey: ["admin", "permission-limits", "defaults"],
    queryFn: adminApi.defaultPermissionLimits,
    enabled: dialogOpen && !group?.limits,
  })
  const limits = group?.limits || defaultLimitsQuery.data || defaultPermissionLimits
  const [permissions, setPermissions] = React.useState<PermissionKey[]>(group?.permissions || [])
  React.useEffect(() => {
    if (dialogOpen) setPermissions(group?.permissions || [])
  }, [dialogOpen, group])
  const waitingForDefaultLimits = !group?.limits && defaultLimitsQuery.isPending
  const mutation = useGroupWrite(() => setDialogOpen(false))
  const blocked = changed || disabled || waitingForDefaultLimits || mutation.isPending
  const trigger = group ? null : (
    <DialogTrigger asChild>
      <Button size="sm" className="min-w-0 max-w-full" disabled={disabled}>
        <Plus aria-hidden="true" />
        <span className="truncate">{uiText("权限组")}</span>
      </Button>
    </DialogTrigger>
  )
  return (
    <Dialog
      open={dialogOpen}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mutation.isPending) return
        setDialogOpen(nextOpen)
      }}
    >
      {trigger}
      <DialogContent
        closeDisabled={mutation.isPending}
        aria-busy={mutation.isPending}
        aria-describedby={undefined}
        className="max-h-[86vh] overflow-y-auto sm:max-w-3xl"
        onEscapeKeyDown={(event) => {
          const target = event.target
          if (
            target instanceof HTMLInputElement &&
            target.type === "search" &&
            (target.value || event.isComposing)
          ) {
            event.preventDefault()
          }
        }}
      >
        <DialogHeader>
          <DialogTitle>{group ? uiText("编辑权限组") : uiText("创建权限组")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (blocked) return
            const form = new FormData(event.currentTarget)
            const parsed = { ...limits }
            for (const key of Object.keys(defaultPermissionLimits) as (keyof PermissionLimits)[]) {
              const quota = parsePermissionQuota(String(form.get(key) ?? ""))
              if (quota === null) {
                toast({ title: uiText("配额必须为非负安全整数"), variant: "destructive" })
                return
              }
              parsed[key] = quota
            }
            mutation.submit({
              kind: "save",
              group,
              payload: {
                name: String(form.get("name") || ""),
                description: String(form.get("description") || ""),
                permissions,
                limits: parsed,
              },
            })
          }}
        >
          <fieldset className="min-w-0 space-y-4" disabled={mutation.isPending}>
            <div className="grid gap-4 md:grid-cols-2">
              <Field
                name="name"
                label={uiText("名称")}
                defaultValue={group?.name || ""}
                placeholder={uiText("例如：客服主管")}
              />
              <Field
                name="description"
                label={uiText("说明")}
                defaultValue={group?.description || ""}
                required={false}
              />
            </div>
            {!group?.limits && defaultLimitsQuery.isError && !defaultLimitsQuery.data && (
              <div role="alert" className="flex items-center justify-between gap-2 text-sm">
                {uiText("默认配额加载失败，请核对下方预填值")}
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  disabled={defaultLimitsQuery.isFetching}
                  onClick={() => void defaultLimitsQuery.refetch()}
                >
                  {uiText("重试")}
                </Button>
              </div>
            )}
            <PermissionLimitEditor value={limits} />
            <PermissionPicker catalog={catalog} value={permissions} onChange={setPermissions} />
          </fieldset>
          {changed && (
            <p role="alert" className="text-sm text-destructive">
              {uiText("权限组或操作权限已变化，请关闭窗口重新核对")}
            </p>
          )}
          <DialogFooter>
            <Button disabled={blocked}>
              {mutation.isPending
                ? uiText("保存中...")
                : waitingForDefaultLimits
                  ? uiText("加载中...")
                  : uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function PermissionPicker({
  catalog,
  value,
  onChange,
}: {
  catalog: PermissionInfo[]
  value: PermissionKey[]
  onChange: (value: PermissionKey[]) => void
}) {
  useUiLanguage()

  const [query, setQuery] = React.useState("")
  const [selectedOnly, setSelectedOnly] = React.useState(false)
  const selected = new Set(value)
  const matches = createTextMatcher(query)
  const visible = catalog.filter(
    (item) =>
      (!selectedOnly || selected.has(item.key)) &&
      matches(item.category, item.label, item.description, item.key)
  )
  const grouped = groupPermissionCatalog(visible)
  const filtering = selectedOnly || !!query.trim()
  function toggle(permission: PermissionKey, checked: boolean) {
    onChange(
      checked
        ? Array.from(new Set([...value, permission]))
        : value.filter((item) => item !== permission)
    )
  }
  function toggleCategory(items: PermissionInfo[], checked: boolean) {
    const keys = items.map((item) => item.key)
    onChange(
      checked
        ? Array.from(new Set([...value, ...keys]))
        : value.filter((item) => !keys.includes(item))
    )
  }
  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-3">
        <Label>{uiText("菜单与操作权限")}</Label>
        <Badge variant="outline">{uiText("已选 {0} 项", [selected.size])}</Badge>
      </div>
      <div className="flex flex-wrap items-center gap-3">
        <Input
          type="search"
          className="min-w-40 flex-1"
          autoComplete="off"
          aria-label={uiText("搜索权限分类、名称、说明或权限键")}
          placeholder={uiText("搜索权限分类、名称、说明或权限键")}
          value={query}
          onChange={(event) => setQuery(event.target.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return
            if (event.key === "Enter") event.preventDefault()
            if (event.key === "Escape") setQuery("")
          }}
        />
        <label className="flex items-center gap-2 text-sm">
          <Checkbox
            checked={selectedOnly}
            onCheckedChange={(next) => setSelectedOnly(next === true)}
          />
          {uiText("仅看已选")}
        </label>
      </div>
      {filtering && (
        <div className="flex items-center justify-between gap-2">
          <span role="status" className="text-xs text-muted-foreground">
            {visible.length
              ? uiText("显示 {0} 项，分类勾选仅影响当前显示的权限", [visible.length])
              : uiText("没有匹配的权限")}
          </span>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            onClick={() => {
              setQuery("")
              setSelectedOnly(false)
            }}
          >
            {uiText("清除筛选")}
          </Button>
        </div>
      )}
      <div className="space-y-3">
        {grouped.map(({ category, items }) => {
          const checkedCount = items.filter((item) => selected.has(item.key)).length
          return (
            <div key={category} className="rounded-lg border border-border/70 bg-muted/20">
              <div className="flex items-center justify-between gap-3 border-b border-border/70 px-3 py-2">
                <label className="flex items-center gap-2 font-medium">
                  <Checkbox
                    checked={
                      checkedCount === items.length ? true : checkedCount ? "indeterminate" : false
                    }
                    onCheckedChange={(next) => toggleCategory(items, next === true)}
                  />
                  {uiText(category)}
                </label>
                <span className="text-xs text-muted-foreground">
                  {uiText("{0}", [checkedCount])}/{uiText("{0}", [items.length])}
                </span>
              </div>
              <div className="grid gap-2 p-3 md:grid-cols-2">
                {items.map((item) => (
                  <label
                    key={item.key}
                    className="flex min-h-16 items-start gap-3 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 transition-colors hover:bg-muted/40"
                  >
                    <Checkbox
                      checked={selected.has(item.key)}
                      onCheckedChange={(next) => toggle(item.key, next === true)}
                    />
                    <span className="min-w-0">
                      <span className="block text-sm font-medium">{uiText(item.label)}</span>
                      <span className="line-clamp-2 text-xs text-muted-foreground">
                        {uiText(item.description)}
                      </span>
                    </span>
                  </label>
                ))}
              </div>
            </div>
          )
        })}
      </div>
    </div>
  )
}

function PermissionLimitEditor({ value }: { value: PermissionLimits }) {
  useUiLanguage()
  const idPrefix = React.useId()
  // 只记录改过的字段，异步默认值仍可补齐其余配额。0 是不限额，不能取整或将空串转换成 0。
  const [draft, setDraft] = React.useState<Partial<Record<keyof PermissionLimits, string>>>({})
  function quotaInput(key: keyof PermissionLimits) {
    const raw = draft[key] ?? String(value[key])
    const valid = parsePermissionQuota(raw) !== null
    const id = idPrefix + "-" + key
    return (
      <>
        <Input
          id={id}
          name={key}
          inputMode="numeric"
          required
          pattern="[0-9]+"
          value={raw}
          aria-invalid={!valid}
          aria-describedby={valid ? undefined : id + "-error"}
          onChange={(event) => {
            const next = event.currentTarget.value
            setDraft((previous) => ({ ...previous, [key]: next }))
          }}
        />
        {!valid && (
          <p id={id + "-error"} role="alert" className="text-xs text-destructive">
            {uiText("请输入非负整数，最多为 {0}", [
              Number.MAX_SAFE_INTEGER.toLocaleString("zh-CN"),
            ])}
          </p>
        )}
      </>
    )
  }
  return (
    <div className="space-y-3 rounded-lg border border-border/70 bg-muted/20 p-3">
      <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
        <Label>{uiText("账号配额")}</Label>
        <span className="text-xs text-muted-foreground">{uiText("填 0 表示不限制")}</span>
      </div>
      <div className="grid gap-3 md:grid-cols-3">
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-maxAttachmentMb`}>{uiText("附件上限 MB")}</Label>
          {quotaInput("maxAttachmentMb")}
        </div>
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-smtpDailyLimit`}>{uiText("SMTP 每日收件人数")}</Label>
          {quotaInput("smtpDailyLimit")}
        </div>
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-smtpMinuteLimit`}>{uiText("SMTP 每分钟封数")}</Label>
          {quotaInput("smtpMinuteLimit")}
        </div>
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-imapMinuteLimit`}>{uiText("IMAP 每分钟命令数")}</Label>
          {quotaInput("imapMinuteLimit")}
        </div>
        <div className="space-y-2">
          <Label htmlFor={`${idPrefix}-pop3MinuteLimit`}>{uiText("POP3 每分钟命令数")}</Label>
          {quotaInput("pop3MinuteLimit")}
        </div>
        <div className="space-y-2">
          <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
            <Label htmlFor={`${idPrefix}-maxMailboxes`}>{uiText("邮箱数量上限")}</Label>
            <Badge variant="outline">{uiText("按当前拥有邮箱数计算")}</Badge>
          </div>
          {quotaInput("maxMailboxes")}
          <Badge variant="outline">{uiText("删除邮箱会释放总额度")}</Badge>
        </div>
        <div className="space-y-2">
          <div className="flex flex-col gap-1 sm:flex-row sm:items-center sm:justify-between">
            <Label htmlFor={`${idPrefix}-maxMailboxesPerDay`}>{uiText("每日新建邮箱上限")}</Label>
            <span className="text-xs text-muted-foreground">{uiText("滚动 24 小时")}</span>
          </div>
          {quotaInput("maxMailboxesPerDay")}
          <span className="block text-xs text-muted-foreground">
            {uiText("额度不累积，与数量上限同时生效")}
          </span>
        </div>
      </div>
    </div>
  )
}

const PermissionBadges = React.memo(function PermissionBadges({
  permissions,
  labelByKey,
}: {
  permissions: PermissionKey[]
  labelByKey: ReadonlyMap<PermissionKey, string>
}) {
  useUiLanguage()

  const [expanded, setExpanded] = React.useState(false)
  if (permissions.length === 0)
    return <div className="mt-3 text-sm text-muted-foreground">{uiText("未授予任何权限")}</div>
  return (
    <div className="mt-3 flex flex-wrap gap-1.5">
      {(expanded ? permissions : permissions.slice(0, 10)).map((permission) => (
        <Badge key={permission} variant="outline" className="font-normal">
          {uiText(labelByKey.get(permission) || permission)}
        </Badge>
      ))}
      {permissions.length > 10 && (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="px-2"
          aria-expanded={expanded}
          onClick={() => setExpanded((value) => !value)}
        >
          {expanded ? uiText("收起权限") : uiText("展开其余 {0} 项", [permissions.length - 10])}
        </Button>
      )}
    </div>
  )
})

const PermissionLimitBadges = React.memo(function PermissionLimitBadges({
  value,
}: {
  value: PermissionLimits
}) {
  useUiLanguage()
  return (
    <div className="mt-3 flex flex-wrap gap-1.5">
      <Badge variant="secondary" className="font-normal">
        {uiText("附件 {0}", [limitText(value.maxAttachmentMb, "MB")])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("SMTP 每日 {0}", [limitText(value.smtpDailyLimit, uiText("人"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("SMTP 每分钟 {0}", [limitText(value.smtpMinuteLimit, uiText("封"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("IMAP 每分钟 {0}", [limitText(value.imapMinuteLimit, uiText("次"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("POP3 每分钟 {0}", [limitText(value.pop3MinuteLimit, uiText("次"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("邮箱数量 {0}", [limitText(value.maxMailboxes, uiText("个"))])}
      </Badge>
      <Badge variant="secondary" className="font-normal">
        {uiText("每日新建 {0}", [limitText(value.maxMailboxesPerDay, uiText("个"))])}
      </Badge>
    </div>
  )
})
