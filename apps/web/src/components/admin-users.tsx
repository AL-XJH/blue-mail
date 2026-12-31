import { adminApi } from "@/lib/admin-api"
import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { newPasswordProblem } from "@/lib/validation"
import { NewPasswordInput } from "@/components/new-password-input"
import { localizePermissionInfo, permissionMessages } from "@/lib/permission-translations"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import * as React from "react"
import { useIsMutating, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query"
import { CircleCheck, Circle, Ellipsis, Plus, Search, ShieldCheck, Users } from "lucide-react"
import type { AdminUser, User } from "@/lib/api-types"
import { cn, formatDateTime } from "@/lib/utils"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { NativeSelect } from "@/components/ui/native-select"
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
import { Separator } from "@/components/ui/separator"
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
import { ConfirmDialog } from "@/components/confirm-dialog"
import {
  groupPermissionCatalog,
  paginateSlice,
  permissionLimitText as limitText,
} from "@/components/admin-config"
import { StatusBadge } from "@/components/status-badge"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import { authSessionGeneration } from "@/lib/auth-session"
import { refreshAfterWrite } from "@/lib/query-cache"
import { cacheCreatedUser, invalidateAdmin } from "@/lib/admin-cache"
import { adminDetailButtonClass, Empty, ListSkeleton } from "@/components/admin-fields"
import { PaginationBar } from "@/components/ui/pagination-bar"
import { Field, SelectField } from "@/components/admin-form-fields"

function userWriteFailure(qc: QueryClient, error: Error, title: string, generation?: number) {
  if (generation !== authSessionGeneration()) return
  const status = error instanceof ApiError ? error.status : 0
  const uncertain = status === 0 || status === 408 || status >= 500
  if (uncertain || status === 404 || status === 409) {
    invalidateAdmin(qc)
    void refreshAfterWrite(qc, ["share-users"])
  }
  toast({
    title: uiText(uncertain ? "无法确认操作结果，请核对最新用户列表" : title),
    description: errorMessage(error),
    variant: "destructive",
  })
}

function userWriteKey(id?: string) {
  return ["admin-user-write", id]
}

// 行会随筛选或分页卸载。按目标账号互斥，并在提交时核对 React 尚未渲染的列表刷新。
function useUserWrite<T, R>(
  target: AdminUser | null,
  options: {
    mutationFn: (input: T) => Promise<R>
    onSuccess: () => void
    failure: string
  }
) {
  const qc = useQueryClient()
  const mutationKey = userWriteKey(target?.id)
  const write = useCredentialMutation({
    mutationKey,
    onMutate: authSessionGeneration,
    mutationFn: options.mutationFn,
    onSuccess: (_, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      invalidateAdmin(qc)
      void refreshAfterWrite(qc, ["share-users"])
      options.onSuccess()
    },
    onError: (error, _, generation) => userWriteFailure(qc, error, options.failure, generation),
  })
  function mutate(input: T) {
    if (!target || qc.isMutating({ mutationKey })) return
    const latest = qc.getQueryState<{ items: AdminUser[] }>(["admin", "users"])
    if (
      latest?.status !== "success" ||
      latest.fetchStatus !== "idle" ||
      latest.isInvalidated ||
      latest.data?.items.find((item) => item.id === target.id) !== target
    ) {
      toast({ title: uiText("用户列表已变化或正在刷新，请重新核对后操作"), variant: "destructive" })
      return
    }
    write.mutate(input)
  }
  return { mutate, isPending: write.isPending }
}

export default function UsersSection({
  users,
  loading,
  failed,
  refreshing,
  onRefresh,
}: {
  users: AdminUser[]
  loading: boolean
  failed: boolean
  refreshing: boolean
  onRefresh: () => void
}) {
  useUiLanguage()

  const me = useMe()
  const currentUser = me.data?.user
  const [query, setQuery] = React.useState("")
  const searchInput = React.useRef<HTMLInputElement>(null)
  const debounced = useDebouncedValue(query.trim().toLowerCase(), 300)
  const keyword = query.trim() ? debounced : ""
  const [userPage, setUserPage] = React.useState(1)
  const [roleFilter, setRoleFilter] = React.useState("all")
  const [statusFilter, setStatusFilter] = React.useState("all")
  const [securityFilter, setSecurityFilter] = React.useState("all")
  const [groupFilter, setGroupFilter] = React.useState("")
  const filtering =
    !!query ||
    !!groupFilter ||
    roleFilter !== "all" ||
    statusFilter !== "all" ||
    securityFilter !== "all"
  function resetFilters() {
    setQuery("")
    setGroupFilter("")
    setRoleFilter("all")
    setStatusFilter("all")
    setSecurityFilter("all")
    setUserPage(1)
    searchInput.current?.focus()
  }
  const [detailUserId, setDetailUserId] = React.useState<string | null>(null)
  const detailTrigger = React.useRef<HTMLButtonElement | null>(null)
  const detailUser = React.useMemo(
    () => (detailUserId ? users.find((item) => item.id === detailUserId) : undefined),
    [users, detailUserId]
  )
  const [removal, setRemoval] = React.useState<AdminUser | null>(null)
  const canCreate = hasPermission(currentUser, "admin.users.create")
  const canDelete = hasPermission(currentUser, "admin.users.delete")
  // 只在搜索期间保留文本索引。单行输入无法跨换行匹配相邻字段。
  const searching = !!keyword
  const searchText = React.useMemo(
    () =>
      searching
        ? users.map((item) =>
            [item.id, item.email, item.displayName, ...(item.mailboxes || [])]
              .join("\n")
              .toLowerCase()
          )
        : undefined,
    [users, searching]
  )
  const filteredUsers = React.useMemo(() => {
    if (
      !searchText &&
      !groupFilter &&
      roleFilter === "all" &&
      statusFilter === "all" &&
      securityFilter === "all"
    )
      return users
    return users.filter((item, index) => {
      if (groupFilter && !userGroupSummaries(item).some((group) => group.id === groupFilter))
        return false
      if (roleFilter !== "all" && item.role !== roleFilter) return false
      if (statusFilter !== "all" && (statusFilter === "active" ? item.disabled : !item.disabled))
        return false
      if (
        securityFilter !== "all" &&
        (securityFilter === "enabled" ? !item.twoFactorEnabled : item.twoFactorEnabled)
      )
        return false
      return !searchText || searchText[index].includes(keyword)
    })
  }, [users, searchText, keyword, groupFilter, roleFilter, statusFilter, securityFilter])
  const counts = React.useMemo(() => {
    let disabled = 0
    let secured = 0
    // 使用用户列表随附的组摘要；无需向仅有用户查看权限的管理员请求权限组目录。
    const groups = new Map<string, string>()
    for (const item of users) {
      for (const group of userGroupSummaries(item)) groups.set(group.id, group.name)
      if (item.disabled) disabled++
      if (item.twoFactorEnabled) secured++
    }
    return {
      disabled,
      secured,
      groups: Array.from(groups).sort((a, b) => a[1].localeCompare(b[1], "zh-CN")),
    }
  }, [users])
  React.useEffect(() => {
    setUserPage(1)
  }, [keyword, groupFilter, roleFilter, statusFilter, securityFilter])
  const userSlice = paginateSlice(filteredUsers, userPage)
  if (userPage !== userSlice.page && !loading && !failed && !refreshing) {
    setUserPage(userSlice.page)
  }
  const removalChanged =
    removal && (!users.includes(removal) || removal.protected || !canDelete || failed)
  const remove = useUserWrite(removal, {
    mutationFn: (input: { id: string; password?: string }) =>
      adminApi.deleteUser(input.id, input.password),
    onSuccess: () => {
      setRemoval(null)
      toast({ title: uiText("用户已删除") })
    },
    failure: "删除失败",
  })
  const showDetails = React.useCallback((id: string, trigger: HTMLButtonElement) => {
    detailTrigger.current = trigger
    setDetailUserId(id)
  }, [])
  return (
    <div className="space-y-4" data-blue-mail-i18n-ignore>
      {!loading && !failed && (
        <div className="grid auto-rows-fr grid-cols-2 gap-3 xl:grid-cols-4">
          <Stat icon={<Users />} label={uiText("用户总数")} value={uiText("{0}", [users.length])} />
          <Stat
            icon={<CircleCheck />}
            label={uiText("正常用户")}
            value={uiText("{0}", [users.length - counts.disabled])}
          />
          <Stat
            icon={<Circle />}
            label={uiText("已停用用户")}
            value={uiText("{0}", [counts.disabled])}
          />
          <Stat
            icon={<ShieldCheck />}
            label={uiText("双因素已启用")}
            value={uiText("{0}", [counts.secured])}
          />
        </div>
      )}
      <Card>
        <CardHeader>
          <div className="flex flex-col gap-3 md:flex-row md:flex-wrap md:items-center md:justify-between">
            <CardTitle>{uiText("用户管理")}</CardTitle>
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
              <Button
                variant="outline"
                size="sm"
                className="min-w-0 max-w-full"
                onClick={onRefresh}
                disabled={refreshing}
              >
                <RefreshIcon active={refreshing} />
                <span className="truncate">
                  {refreshing ? uiText("刷新中...") : uiText("刷新")}
                </span>
              </Button>
              {canCreate && <CreateUserDialog />}
            </div>
          </div>
        </CardHeader>
        <CardContent className="space-y-4" aria-busy={refreshing}>
          {loading ? (
            <ListSkeleton text="正在加载用户..." />
          ) : failed ? (
            <div role="alert">
              <Empty state="error" text={uiText("无法加载用户列表，请刷新重试")} />
            </div>
          ) : (
            <>
              <div className="grid grid-cols-2 gap-2 md:grid-cols-4">
                <div className="col-span-full flex min-w-0 flex-wrap items-center gap-2">
                  <div className="relative min-w-0 basis-full sm:max-w-md sm:flex-1 sm:basis-48">
                    <Search
                      aria-hidden="true"
                      className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-icon-muted"
                    />
                    <Input
                      ref={searchInput}
                      type="search"
                      value={query}
                      onChange={(event) => setQuery(event.target.value)}
                      placeholder={uiText("搜索用户或邮箱")}
                      aria-label={uiText("搜索用户、邮箱、显示名称或 ID")}
                      className="pl-9"
                    />
                  </div>
                  {filtering && (
                    <Button type="button" variant="outline" onClick={resetFilters}>
                      {uiText("清除筛选")}
                    </Button>
                  )}
                  <div
                    className="ml-auto shrink-0 text-xs tabular-nums text-muted-foreground xl:text-sm"
                    role="status"
                  >
                    {uiText("显示 {0} / {1} 位用户", [filteredUsers.length, users.length])}
                  </div>
                </div>
                <Select value={roleFilter} onValueChange={setRoleFilter}>
                  <SelectTrigger className="w-full min-w-0" aria-label={uiText("身份")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部角色")}</SelectItem>
                    <SelectItem value="admin">{uiText("超级管理员")}</SelectItem>
                    <SelectItem value="user">{uiText("普通用户")}</SelectItem>
                  </SelectContent>
                </Select>
                <Select value={statusFilter} onValueChange={setStatusFilter}>
                  <SelectTrigger className="w-full min-w-0" aria-label={uiText("状态")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部状态")}</SelectItem>
                    <SelectItem value="active">{uiText("正常")}</SelectItem>
                    <SelectItem value="disabled">{uiText("停用")}</SelectItem>
                  </SelectContent>
                </Select>
                <Select value={securityFilter} onValueChange={setSecurityFilter}>
                  <SelectTrigger className="w-full min-w-0" aria-label={uiText("双因素认证")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部双因素认证状态")}</SelectItem>
                    <SelectItem value="enabled">{uiText("已启用")}</SelectItem>
                    <SelectItem value="disabled">{uiText("未启用")}</SelectItem>
                  </SelectContent>
                </Select>
                <NativeSelect
                  aria-label={uiText("筛选权限组")}
                  value={groupFilter}
                  onChange={(event) => setGroupFilter(event.currentTarget.value)}
                >
                  <option value="">{uiText("全部权限组")}</option>
                  {groupFilter && !counts.groups.some(([id]) => id === groupFilter) && (
                    <option value={groupFilter} disabled>
                      {uiText("所选组已无成员")}
                    </option>
                  )}
                  {counts.groups.map(([id, name]) => (
                    <option key={id} value={id}>
                      {name}
                    </option>
                  ))}
                </NativeSelect>
              </div>
              <div className="w-0 min-w-full">
                <Table className="max-md:block md:[&_td]:whitespace-nowrap md:[&_th]:whitespace-nowrap">
                  <TableHeader className="max-md:sr-only">
                    <TableRow>
                      <TableHead>{uiText("用户")}</TableHead>
                      <TableHead>{uiText("身份")}</TableHead>
                      <TableHead>{uiText("权限组")}</TableHead>
                      <TableHead>{uiText("邮箱")}</TableHead>
                      <TableHead>{uiText("状态")}</TableHead>
                      <TableHead>{uiText("双因素认证")}</TableHead>
                      <TableHead>{uiText("创建时间")}</TableHead>
                      <TableHead className="sticky right-0 z-10 w-40 bg-muted text-right">
                        {uiText("操作")}
                      </TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody className="max-md:block max-md:space-y-3">
                    {userSlice.rows.map((user) => (
                      <UserRow
                        key={user.id}
                        user={user}
                        currentUser={currentUser}
                        onDetails={showDetails}
                        onDelete={canDelete ? setRemoval : undefined}
                      />
                    ))}
                  </TableBody>
                </Table>
              </div>
              {filteredUsers.length === 0 && (
                <Empty text={uiText(users.length === 0 ? "暂无用户" : "没有匹配的用户")} />
              )}
              <PaginationBar
                page={userSlice.page}
                totalPages={userSlice.totalPages}
                totalItems={filteredUsers.length}
                onPageChange={setUserPage}
              />
            </>
          )}
        </CardContent>
        <ConfirmDialog
          open={!!removal}
          title="删除用户？"
          description={
            removalChanged
              ? uiText("用户资料已变化，请取消后重新核对。")
              : uiMessage("将删除 {0} 及其关联数据。", [removal?.email || ""])
          }
          confirmText="删除用户"
          destructive
          pending={remove.isPending}
          confirmDisabled={!!removalChanged || loading || refreshing}
          onOpenChange={(open) => {
            if (!open) setRemoval(null)
          }}
          onConfirm={(password) => {
            if (removal && !removalChanged) remove.mutate({ id: removal.id, password })
          }}
          requirePassword
        />
      </Card>
      {detailUser && !loading && !failed && (
        <UserDetailsDialog
          user={detailUser}
          onClose={() => setDetailUserId(null)}
          onRestoreFocus={() => detailTrigger.current?.focus()}
        />
      )}
    </div>
  )
}

// 两种宽度共用一组行操作和弹窗，旋转屏幕时不卸载正在编辑的表单。
// 查询框、刷新动画与详情弹窗的状态变化无需重新渲染每一行。
const UserRow = React.memo(function UserRow({
  user,
  currentUser,
  onDetails,
  onDelete,
}: {
  user: AdminUser
  currentUser?: User
  onDetails: (id: string, trigger: HTMLButtonElement) => void
  onDelete?: (user: AdminUser) => void
}) {
  // 窄屏用整行宽的伪元素换行，让姓名与操作按钮独占首行。
  return (
    <TableRow className="max-md:flex max-md:flex-wrap max-md:items-center max-md:gap-x-2 max-md:rounded-lg max-md:border-0 max-md:bg-muted/40 max-md:p-4 max-md:after:order-1 max-md:after:w-full max-md:[&>td]:p-0">
      <TableCell className="max-md:min-w-0 max-md:flex-1">
        <Button
          variant="link"
          size="sm"
          className={cn(adminDetailButtonClass, "md:max-w-64")}
          onClick={(event) => onDetails(user.id, event.currentTarget)}
          aria-label={uiText("查看用户详情：{0}", [user.displayName || user.email])}
        >
          <span className="truncate py-1">{user.displayName || user.email}</span>
        </Button>
        {user.displayName && (
          <div className="truncate text-xs text-muted-foreground">{user.email}</div>
        )}
      </TableCell>
      <TableCell className="max-md:mt-3 max-md:order-2">
        <RoleBadge user={user} />
      </TableCell>
      <TableCell className="max-md:mt-3 max-md:order-3 max-md:flex max-md:w-full max-md:flex-wrap max-md:items-center max-md:gap-2">
        <span className="text-xs text-muted-foreground md:hidden">{uiText("权限组")}</span>
        <UserPermissionGroupsCell user={user} />
      </TableCell>
      <TableCell className="max-md:mt-3 max-md:order-4 max-md:w-full">
        <UserMailboxCell user={user} />
      </TableCell>
      <TableCell className="max-md:mt-3 max-md:order-2">
        <StatusBadge tone={user.disabled ? "muted" : "success"}>
          {user.disabled ? uiText("停用") : uiText("正常")}
        </StatusBadge>
      </TableCell>
      <TableCell className="max-md:mt-3 max-md:order-2">
        <UserSecurityBadge user={user} />
      </TableCell>
      <TableCell className="whitespace-nowrap text-muted-foreground max-md:mt-3 max-md:order-5 max-md:text-xs">
        <span className="md:hidden">{uiText("创建时间：")}</span>
        {formatDateTime(user.createdAt)}
      </TableCell>
      <TableCell
        className="max-md:self-start max-md:bg-transparent! max-md:empty:hidden md:sticky md:right-0"
        data-sticky-column
      >
        <UserActions
          currentUser={currentUser}
          user={user}
          onDelete={onDelete ? () => onDelete(user) : undefined}
        />
      </TableCell>
    </TableRow>
  )
})

function Stat({
  icon,
  label,
  value,
}: {
  icon: React.ReactNode
  label: string
  value: React.ReactNode
}) {
  useUiLanguage()

  return (
    <Card className="h-full">
      <CardContent className="flex h-full items-center gap-3 p-4 sm:gap-4 sm:p-5">
        <div className="grid h-9 w-9 shrink-0 place-items-center rounded-lg bg-muted/60 text-muted-foreground ring-1 ring-inset ring-border/50 sm:h-10 sm:w-10">
          {icon}
        </div>
        <div className="min-w-0">
          <div className="truncate text-xl font-semibold tracking-tight tabular-nums sm:text-2xl">
            {value}
          </div>
          <div className="text-xs leading-4 text-muted-foreground">{uiText(label)}</div>
        </div>
      </CardContent>
    </Card>
  )
}

function UserMailboxCell({ user }: { user: AdminUser }) {
  useUiLanguage()

  const mailboxes = user.mailboxes || []
  if (mailboxes.length === 0)
    return <span className="text-muted-foreground">{uiText("未绑定")}</span>
  if (mailboxes.length === 1 && mailboxes[0].toLowerCase() === user.email.toLowerCase()) {
    return (
      <span className="text-sm text-muted-foreground" data-user-mailboxes>
        {uiText("同登录邮箱")}
      </span>
    )
  }
  return (
    <div
      className="flex max-w-md min-w-0 items-center gap-1.5"
      title={mailboxes.join("、")}
      data-user-mailboxes
    >
      <Badge variant="outline" className="max-w-44 truncate font-normal">
        {mailboxes[0]}
      </Badge>
      {mailboxes.length > 1 && (
        <Badge variant="secondary" className="shrink-0">
          +{mailboxes.length - 1}
        </Badge>
      )}
    </div>
  )
}

function UserSecurityBadge({ user }: { user: AdminUser }) {
  useUiLanguage()
  return (
    <StatusBadge
      tone={user.twoFactorEnabled ? "success" : "muted"}
      dot={false}
      className="whitespace-nowrap"
    >
      <ShieldCheck className="h-3 w-3" aria-hidden="true" />
      {uiText(user.twoFactorEnabled ? "双因素认证已启用" : "双因素认证未启用")}
    </StatusBadge>
  )
}

function UserDetailsDialog({
  user,
  onClose,
  onRestoreFocus,
}: {
  user: AdminUser
  onClose: () => void
  onRestoreFocus: () => void
}) {
  useUiLanguage()
  const limits = user.limits
  const mailboxLimit = limits.maxMailboxes > 0 ? limits.maxMailboxes + user.mailboxQuotaBonus : 0
  const permissions = groupPermissionCatalog(
    (user.permissions || [])
      .filter((key) => Object.prototype.hasOwnProperty.call(permissionMessages, key))
      .map((key) => localizePermissionInfo({ key, ...permissionMessages[key] }))
  )
  const fields: { label: string; value: React.ReactNode }[] = [
    { label: "用户 ID", value: user.id },
    { label: "显示名称", value: user.displayName || "—" },
    { label: "登录邮箱", value: user.email },
    { label: "创建时间", value: formatDateTime(user.createdAt) },
    { label: "身份", value: <RoleBadge user={user} /> },
    { label: "状态", value: uiText(user.disabled ? "停用" : "正常") },
    { label: "双因素认证", value: uiText(user.twoFactorEnabled ? "已启用" : "未启用") },
    { label: "权限组", value: <UserPermissionGroupsCell user={user} /> },
  ]
  const quotaFields = [
    { label: "已用邮箱额度", value: uiText("{0}", [user.mailboxCount]) },
    { label: "累计创建邮箱", value: uiText("{0}", [user.mailboxesCreatedTotal]) },
    { label: "额外邮箱额度", value: uiText("{0}", [user.mailboxQuotaBonus]) },
    { label: "邮箱数量上限", value: limitText(mailboxLimit, "").trim() },
    { label: "每日新建邮箱上限", value: limitText(limits.maxMailboxesPerDay, "").trim() },
    { label: "附件上限 MB", value: limitText(limits.maxAttachmentMb, "").trim() },
    { label: "SMTP 每日收件人数", value: limitText(limits.smtpDailyLimit, "").trim() },
    { label: "SMTP 每分钟封数", value: limitText(limits.smtpMinuteLimit, "").trim() },
    { label: "IMAP 每分钟命令数", value: limitText(limits.imapMinuteLimit, "").trim() },
    { label: "POP3 每分钟命令数", value: limitText(limits.pop3MinuteLimit, "").trim() },
  ]
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
    >
      <DialogContent
        className="max-h-[90svh] overflow-y-auto sm:max-w-2xl"
        aria-describedby={undefined}
        data-blue-mail-i18n-ignore
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          onRestoreFocus()
        }}
      >
        <DialogHeader>
          <DialogTitle>{uiText("用户详情")}</DialogTitle>
        </DialogHeader>
        <dl className="grid gap-4 sm:grid-cols-2">
          {fields.map(({ label, value }) => (
            <div key={label} className="min-w-0 space-y-1">
              <dt className="text-sm text-muted-foreground">{uiText(label)}</dt>
              <dd className="break-all text-sm font-medium">{value}</dd>
            </div>
          ))}
        </dl>
        <Separator />
        <section className="space-y-3">
          <h3 className="font-medium">{uiText("绑定邮箱（{0}）", [user.mailboxCount])}</h3>
          {user.mailboxes?.length ? (
            <div className="flex flex-wrap gap-2">
              {user.mailboxes.map((mailbox) => (
                <Badge key={mailbox} variant="outline" className="break-all font-normal">
                  {mailbox}
                </Badge>
              ))}
            </div>
          ) : (
            <div className="text-sm text-muted-foreground">{uiText("未绑定")}</div>
          )}
        </section>
        <Separator />
        <section className="space-y-3">
          <h3 className="font-medium">{uiText("配额与限制")}</h3>
          <div className="flex flex-wrap gap-2">
            <Badge variant="outline">{uiText("按当前拥有邮箱数计算")}</Badge>
            <Badge variant="outline">{uiText("删除邮箱会释放总额度")}</Badge>
          </div>
          <dl className="grid gap-3 sm:grid-cols-2">
            {quotaFields.map(({ label, value }) => (
              <div
                key={label}
                className="flex items-center justify-between gap-3 rounded-lg bg-muted/30 p-3 text-sm"
              >
                <dt className="text-muted-foreground">{uiText(label)}</dt>
                <dd className="shrink-0 font-medium">{value}</dd>
              </div>
            ))}
          </dl>
        </section>
        <Separator />
        <section className="space-y-3">
          <h3 className="font-medium">{uiText("已授予权限")}</h3>
          {user.disabled && (
            <StatusBadge tone="warning">{uiText("账号已停用，权限暂不可用")}</StatusBadge>
          )}
          {permissions.length ? (
            permissions.map(({ category, items }) => (
              <div key={category} className="space-y-2">
                <h4 className="text-sm text-muted-foreground">{category}</h4>
                <div className="flex flex-wrap gap-1">
                  {items.map((item) => (
                    <Badge key={item.key} variant="secondary" className="font-normal">
                      {item.label}
                    </Badge>
                  ))}
                </div>
              </div>
            ))
          ) : (
            <div className="text-sm text-muted-foreground">{uiText("未授予权限")}</div>
          )}
        </section>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {uiText("关闭")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// 旧接口可能只有 ID。仅按实际返回的成员关系筛选，不从角色推断自定义权限。
function userGroupSummaries(user: AdminUser) {
  if (user.permissionGroups?.length) return user.permissionGroups
  return (user.permissionGroupIds || []).map((id) => ({
    id,
    name:
      id === "pg_regular_user"
        ? uiText("普通用户")
        : id === "pg_super_admin"
          ? uiText("超级管理员")
          : id,
  }))
}

function UserPermissionGroupsCell({ user }: { user: AdminUser }) {
  useUiLanguage()

  const groups = userGroupSummaries(user)
  if (groups.length === 0)
    return <span className="text-muted-foreground">{uiText("普通用户")}</span>
  return (
    <div className="flex max-w-md flex-wrap gap-1">
      {groups.map((group) => (
        <Badge
          key={group.id}
          variant={group.id === "pg_super_admin" ? "default" : "secondary"}
          className="font-normal"
        >
          {group.id === "pg_super_admin" || group.id === "pg_regular_user"
            ? uiText(group.name)
            : group.name}
        </Badge>
      ))}
    </div>
  )
}

function assignableUserGroupIDs(user: AdminUser) {
  return (user.permissionGroupIds || []).filter(
    (id) => id !== "pg_super_admin" && id !== "pg_regular_user"
  )
}

// 列表与详情直接显示用户接口的组摘要。仅在需要分配权限组时查询完整目录，
// select 只转换当前观察者的结果，权限组管理页仍可复用原始目录和权限清单。
function assignableGroups(data: Awaited<ReturnType<typeof adminApi.permissionGroups>>) {
  return (data.items || []).filter(
    (group) => group.id !== "pg_super_admin" && group.id !== "pg_regular_user"
  )
}

function useAssignableGroups(enabled: boolean) {
  return useQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: ({ signal }) => adminApi.permissionGroups(signal),
    enabled,
    select: assignableGroups,
  })
}

function PermissionGroupPicker({
  query,
  value,
  onChange,
}: {
  query: ReturnType<typeof useAssignableGroups>
  value: string[]
  onChange: (value: string[]) => void
}) {
  useUiLanguage()

  const groups = query.data
  if (!groups) {
    if (query.isPending) return <p role="status">{uiText("正在加载权限组...")}</p>
    return (
      <div role="alert" className="flex items-center gap-2 text-sm text-destructive">
        {uiText("权限组加载失败")}
        <Button type="button" variant="outline" size="sm" onClick={() => void query.refetch()}>
          {uiText("重试")}
        </Button>
      </div>
    )
  }
  function toggle(groupID: string, checked: boolean) {
    onChange(
      checked ? Array.from(new Set([...value, groupID])) : value.filter((id) => id !== groupID)
    )
  }
  return (
    <div className="space-y-2">
      <Label>{uiText("权限组")}</Label>
      <div className="grid gap-2 md:grid-cols-2">
        {groups.map((group) => {
          const checked = value.includes(group.id)
          return (
            <label
              key={group.id}
              className="flex min-h-16 items-start gap-3 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 transition-colors hover:bg-muted/40"
            >
              <Checkbox
                checked={checked}
                onCheckedChange={(next) => toggle(group.id, next === true)}
              />
              <span className="min-w-0">
                <span className="block text-sm font-medium">
                  {group.id === "pg_super_admin" || group.id === "pg_regular_user"
                    ? uiText(group.name)
                    : group.name}
                </span>
                <span className="line-clamp-2 text-xs text-muted-foreground">
                  {group.system ? uiText(group.description) : group.description}
                </span>
              </span>
            </label>
          )
        })}
      </div>
      {groups.length === 0 && <Empty text={uiText("暂无可分配权限组")} />}
    </div>
  )
}

function RoleBadge({ user }: { user: AdminUser }) {
  useUiLanguage()

  return (
    <div className="flex flex-wrap items-center gap-1">
      <Badge
        variant={user.role === "admin" ? "default" : "secondary"}
        className="whitespace-nowrap"
      >
        {user.role === "admin" ? uiText("超级管理员") : uiText("普通用户")}
      </Badge>
      {user.protected && (
        <span
          className="whitespace-nowrap text-xs text-muted-foreground"
          title={uiText("默认账号")}
        >
          · {uiText("默认")}
        </span>
      )}
    </div>
  )
}

function UserActions({
  currentUser,
  user,
  onDelete,
}: {
  currentUser: User | undefined
  user: AdminUser
  onDelete?: () => void
}) {
  useUiLanguage()

  const busy = useIsMutating({ mutationKey: userWriteKey(user.id) }) > 0
  const [editOpen, setEditOpen] = React.useState(false)
  const [passwordOpen, setPasswordOpen] = React.useState(false)
  const [confirmation, setConfirmation] = React.useState<{
    action: "role" | "status" | "two-factor"
    target: AdminUser
  } | null>(null)
  const target = confirmation?.target ?? user
  const changed = target !== user
  const pendingStatus = confirmation?.action === "status" ? !target.disabled : null
  const pendingRoleChange =
    confirmation?.action === "role" ? (target.role === "admin" ? "user" : "admin") : null
  const canUpdate = hasPermission(currentUser, "admin.users.update")
  // 目标是超级管理员时，只有超级管理员才能对其做敏感操作（停用/重置密码/重置 2FA）。
  // 后端必须有同等校验，这里只是不暴露入口。
  const canManageTarget = user.role !== "admin" || currentUser?.role === "admin"
  const canChangeStatus = canUpdate && canManageTarget
  // 角色变更（越级授权/降权）仅限超级管理员。
  const canChangeRole = canUpdate && currentUser?.role === "admin"
  const canResetPassword = hasPermission(currentUser, "admin.users.reset_password")
  const resetTwoFactor = useUserWrite(target, {
    mutationFn: (currentPassword: string) => adminApi.resetUserTwoFactor(user.id, currentPassword),
    onSuccess: () => {
      setConfirmation(null)
      toast({
        title: uiText("已重置双因素认证"),
        description: uiText("该用户的会话与 API Token 已同时失效"),
      })
    },
    failure: "重置失败",
  })
  const update = useUserWrite(target, {
    mutationFn: (payload: Parameters<typeof adminApi.updateUser>[1]) =>
      adminApi.updateUser(user.id, payload),
    onSuccess: () => {
      setConfirmation(null)
      toast({ title: uiText("用户已更新") })
    },
    failure: "更新失败",
  })
  if (!canManageTarget || (!canUpdate && !canResetPassword && !onDelete)) return null
  const warning = changed ? uiText("用户资料已变化，请取消后重新核对。") : undefined
  return (
    <div className="flex shrink-0 items-center justify-end gap-1" data-row-actions="user">
      {canChangeStatus && (
        <Button
          variant="outline"
          size="sm"
          className="w-[4.75rem] px-0"
          disabled={user.protected || busy}
          title={user.protected ? uiText("默认管理员不可停用") : undefined}
          aria-label={uiText(user.disabled ? "启用用户：{0}" : "停用用户：{0}", [user.email])}
          onClick={() => setConfirmation({ action: "status", target: user })}
        >
          <span className="truncate">
            {user.protected ? uiText("不可停用") : user.disabled ? uiText("启用") : uiText("停用")}
          </span>
        </Button>
      )}
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className="size-8"
            disabled={busy}
            aria-label={uiText("用户操作：{0}", [user.email])}
          >
            <Ellipsis className="h-4 w-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {canUpdate && canManageTarget && (
            <DropdownMenuItem onSelect={() => setEditOpen(true)}>
              {uiText("编辑用户")}
            </DropdownMenuItem>
          )}
          {canResetPassword && canManageTarget && (
            <DropdownMenuItem onSelect={() => setPasswordOpen(true)}>
              {uiText("重置密码")}
            </DropdownMenuItem>
          )}
          {canResetPassword && canManageTarget && user.twoFactorEnabled && (
            <DropdownMenuItem
              disabled={resetTwoFactor.isPending}
              onSelect={() => setConfirmation({ action: "two-factor", target: user })}
            >
              {uiText("重置双因素认证")}
            </DropdownMenuItem>
          )}
          {!user.protected && canChangeRole && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem onSelect={() => setConfirmation({ action: "role", target: user })}>
                {user.role === "admin" ? uiText("设为普通用户") : uiText("设为超级管理员")}
              </DropdownMenuItem>
            </>
          )}
          {!user.protected && onDelete && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem variant="destructive" onSelect={onDelete}>
                {uiText("删除用户")}
              </DropdownMenuItem>
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
      {pendingStatus !== null && (
        <ConfirmDialog
          open
          title={uiMessage(pendingStatus ? "确认停用用户 {0}？" : "确认启用用户 {0}？", [
            user.email,
          ])}
          description={warning}
          confirmText={pendingStatus ? "停用用户" : "启用用户"}
          destructive={pendingStatus === true}
          pending={update.isPending}
          confirmDisabled={changed || !canChangeStatus || user.protected}
          onOpenChange={(open) => {
            if (!open && !update.isPending) setConfirmation(null)
          }}
          onConfirm={() => {
            if (pendingStatus !== null && canChangeStatus && !user.protected && !update.isPending)
              update.mutate({ disabled: pendingStatus })
          }}
        />
      )}
      {confirmation?.action === "two-factor" && (
        <ConfirmDialog
          open
          title={uiMessage("重置 {0} 的双因素认证？", [user.email])}
          description={
            warning ?? "该用户的所有会话与 API Token 会立即失效，需要重新绑定验证器才能再次登录。"
          }
          confirmText="重置双因素"
          destructive
          pending={resetTwoFactor.isPending}
          confirmDisabled={
            changed || !canResetPassword || !canManageTarget || !user.twoFactorEnabled
          }
          requirePassword
          onOpenChange={(open) => {
            if (!open && !resetTwoFactor.isPending) setConfirmation(null)
          }}
          onConfirm={(password) => {
            if (
              canResetPassword &&
              canManageTarget &&
              user.twoFactorEnabled &&
              !resetTwoFactor.isPending
            )
              resetTwoFactor.mutate(password || "")
          }}
        />
      )}
      {pendingRoleChange !== null && (
        <ConfirmDialog
          open
          title={uiMessage(
            pendingRoleChange === "admin" ? "将 {0} 设为超级管理员？" : "将 {0} 设为普通用户？",
            [user.email]
          )}
          description={
            warning ??
            (pendingRoleChange === "admin"
              ? "超级管理员拥有全部管理权限，可管理所有用户、邮箱和系统设置。"
              : "该用户将失去全部管理权限，只能使用自己的邮箱。")
          }
          confirmText={pendingRoleChange === "admin" ? "设为超级管理员" : "设为普通用户"}
          destructive={pendingRoleChange === "user"}
          requirePassword
          pending={update.isPending}
          confirmDisabled={changed || !canChangeRole || user.protected}
          onOpenChange={(open) => {
            if (!open && !update.isPending) setConfirmation(null)
          }}
          onConfirm={(password) => {
            if (pendingRoleChange !== null && canChangeRole && !user.protected && !update.isPending)
              update.mutate({ role: pendingRoleChange, currentPassword: password || "" })
          }}
        />
      )}
      {canUpdate && canManageTarget && editOpen && (
        <EditUserDialog key={user.id} user={user} open={editOpen} onOpenChange={setEditOpen} />
      )}
      {canResetPassword && canManageTarget && passwordOpen && (
        <ResetPasswordDialog user={user} open={passwordOpen} onOpenChange={setPasswordOpen} />
      )}
    </div>
  )
}

function CreateUserDialog() {
  const passwordId = React.useId()
  useUiLanguage()

  const qc = useQueryClient()
  const [open, setOpen] = React.useState(false)
  const [role, setRole] = React.useState<"admin" | "user">("user")
  const [status, setStatus] = React.useState("active")
  const [permissionGroupIds, setPermissionGroupIds] = React.useState<string[]>([])
  const needsGroups = role === "user"
  const groups = useAssignableGroups(open && needsGroups)
  const waitingForGroups = needsGroups && !groups.data
  const create = useCredentialMutation({
    onMutate: authSessionGeneration,
    mutationFn: (form: FormData) => {
      const password = String(form.get("password") || "")
      const problem = newPasswordProblem(password)
      if (problem) throw new ApiError(400, uiText(problem))
      return adminApi.createUser({
        email: String(form.get("email") || ""),
        displayName: String(form.get("displayName") || ""),
        password,
        currentPassword: String(form.get("currentPassword") || ""),
        role,
        disabled: status === "disabled",
        permissionGroupIds: role === "user" ? permissionGroupIds : [],
      })
    },
    onSuccess: (user, _form, generation) => {
      if (generation !== authSessionGeneration()) return
      cacheCreatedUser(qc, user, generation)
      setOpen(false)
      setPermissionGroupIds([])
      setRole("user")
      setStatus("active")
      toast({ title: uiText("用户已创建") })
    },
    onError: (e, _, generation) => userWriteFailure(qc, e, "创建失败", generation),
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && create.isPending) return
        setOpen(nextOpen)
      }}
    >
      <DialogTrigger asChild>
        <Button size="sm" className="min-w-0 max-w-full">
          <Plus aria-hidden="true" />
          <span className="truncate">{uiText("用户")}</span>
        </Button>
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("创建用户")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (create.isPending || waitingForGroups) return
            create.mutate(new FormData(event.currentTarget))
          }}
        >
          <Field
            name="email"
            label={uiText("登录邮箱")}
            type="email"
            placeholder="user@example.com"
          />
          <Field
            name="displayName"
            label={uiText("显示名称")}
            placeholder={uiText("用户名称")}
            maxLength={80}
          />
          <div className="space-y-2">
            <Label htmlFor={passwordId}>{uiText("初始密码")}</Label>
            <NewPasswordInput id={passwordId} name="password" />
          </div>
          <Field
            name="currentPassword"
            label={uiText("你的当前密码（确认操作）")}
            type="password"
          />
          <div className="grid grid-cols-2 gap-3">
            <SelectField
              label={uiText("身份")}
              value={role}
              onValueChange={(value) => setRole(value as "admin" | "user")}
              items={[
                ["user", "普通用户"],
                ["admin", "超级管理员"],
              ]}
            />
            <SelectField
              label={uiText("状态")}
              value={status}
              onValueChange={setStatus}
              items={[
                ["active", "正常"],
                ["disabled", "停用"],
              ]}
            />
          </div>
          {needsGroups && (
            <PermissionGroupPicker
              query={groups}
              value={permissionGroupIds}
              onChange={setPermissionGroupIds}
            />
          )}
          <DialogFooter>
            <Button disabled={create.isPending || waitingForGroups}>
              {create.isPending ? uiText("创建中...") : uiText("创建")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function EditUserDialog({
  user,
  open,
  onOpenChange,
}: {
  user: AdminUser
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  useUiLanguage()

  // 弹窗关闭即卸载。以打开时的值判断用户改动，后台刷新不能重置输入或改变比较基准。
  const [initial] = React.useState(user)
  const [role, setRole] = React.useState(initial.role)
  const [disabled, setDisabled] = React.useState(initial.disabled ? "disabled" : "active")
  const initialGroups = assignableUserGroupIDs(initial)
  const [permissionGroupIds, setPermissionGroupIds] = React.useState(initialGroups)
  const groupsChanged =
    initialGroups.length !== permissionGroupIds.length ||
    initialGroups.some((id) => !permissionGroupIds.includes(id))
  const roleChanged = role !== initial.role
  const needsGroups = role === "user" && !user.protected
  const groups = useAssignableGroups(open && needsGroups)
  const waitingForGroups = needsGroups && !groups.data
  const mut = useUserWrite(initial, {
    mutationFn: (form: FormData) => {
      const displayName = String(form.get("displayName") || "").trim()
      const isDisabled = disabled === "disabled"
      return adminApi.updateUser(user.id, {
        displayName: displayName !== initial.displayName ? displayName : undefined,
        role: roleChanged ? role : undefined,
        disabled: isDisabled !== initial.disabled ? isDisabled : undefined,
        permissionGroupIds:
          needsGroups && (roleChanged || groupsChanged) ? permissionGroupIds : undefined,
        currentPassword: roleChanged ? String(form.get("currentPassword") || "") : undefined,
      })
    },
    onSuccess: () => {
      onOpenChange(false)
      toast({ title: uiText("用户已更新") })
    },
    failure: "更新失败",
  })
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("编辑用户")}</DialogTitle>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending || waitingForGroups) return
            mut.mutate(new FormData(e.currentTarget))
          }}
        >
          <Field name="email" label={uiText("登录邮箱")} value={user.email} readOnly />
          <Field
            name="displayName"
            label={uiText("显示名称")}
            defaultValue={initial.displayName}
            maxLength={80}
          />
          <div className="grid grid-cols-2 gap-3">
            <SelectField
              label={uiText("身份")}
              value={role}
              onValueChange={(value) => setRole(value as "admin" | "user")}
              items={[
                ["user", "普通用户"],
                ["admin", "超级管理员"],
              ]}
              disabled={user.protected}
            />
            <SelectField
              label={uiText("状态")}
              value={disabled}
              onValueChange={setDisabled}
              items={[
                ["active", "正常"],
                ["disabled", "停用"],
              ]}
              disabled={user.protected}
            />
          </div>
          {roleChanged && (
            <Field
              name="currentPassword"
              label={uiText("你的当前密码（确认身份变更）")}
              type="password"
              required
            />
          )}
          {needsGroups && (
            <PermissionGroupPicker
              query={groups}
              value={permissionGroupIds}
              onChange={setPermissionGroupIds}
            />
          )}
          {initial !== user && (
            <p role="alert" className="text-sm text-destructive">
              {uiText("用户资料已变化，请取消后重新核对。")}
            </p>
          )}
          <DialogFooter>
            <Button disabled={initial !== user || mut.isPending || waitingForGroups}>
              {mut.isPending ? uiText("保存中...") : uiText("保存")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ResetPasswordDialog({
  user,
  open,
  onOpenChange,
}: {
  user: AdminUser
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const passwordId = React.useId()
  useUiLanguage()
  const [initial] = React.useState(user)

  const mut = useUserWrite(initial, {
    mutationFn: (form: FormData) => {
      const password = String(form.get("password") || "")
      const problem = newPasswordProblem(password)
      if (problem) throw new ApiError(400, uiText(problem))
      return adminApi.resetUserPassword(
        user.id,
        password,
        String(form.get("currentPassword") || "")
      )
    },
    onSuccess: () => {
      onOpenChange(false)
      formRef.current?.reset()
      toast({ title: uiText("密码已重置") })
    },
    failure: "重置失败",
  })
  const formRef = React.useRef<HTMLFormElement>(null)
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && mut.isPending) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{uiText("重置密码")}</DialogTitle>
        </DialogHeader>
        <form
          ref={formRef}
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault()
            if (mut.isPending) return
            mut.mutate(new FormData(e.currentTarget))
          }}
        >
          <Field name="email" label={uiText("用户")} value={user.email} readOnly />
          <div className="space-y-2">
            <Label htmlFor={passwordId}>{uiText("新密码")}</Label>
            <NewPasswordInput id={passwordId} name="password" />
          </div>
          <Field
            name="currentPassword"
            label={uiText("你的当前密码（确认操作）")}
            type="password"
          />
          {initial !== user && (
            <p role="alert" className="text-sm text-destructive">
              {uiText("用户资料已变化，请取消后重新核对。")}
            </p>
          )}
          <DialogFooter>
            <Button disabled={initial !== user || mut.isPending}>
              {mut.isPending ? uiText("重置中...") : uiText("重置")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
