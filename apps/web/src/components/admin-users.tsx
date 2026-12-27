import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { newPasswordProblem } from "@/lib/validation"
import { NewPasswordInput } from "@/components/new-password-input"
import { localizePermissionInfo, permissionMessages } from "@/lib/permission-translations"
import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { useDebouncedValue } from "@/lib/use-debounced-value"
import * as React from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import {
  CheckCircle2,
  Circle,
  MoreHorizontal,
  Plus,
  RefreshCcw,
  Search,
  ShieldCheck,
  Users,
} from "lucide-react"
import { api, AdminUser } from "@/lib/api"
import { cn, formatDateTime } from "@/lib/utils"
import { useMinSpin } from "@/lib/use-min-spin"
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
  type PendingConfirm,
  permissionLimitText as limitText,
} from "@/components/admin-config"
import { StatusBadge } from "@/components/status-badge"
import { useMe } from "@/hooks/use-me"
import { toast } from "@/hooks/use-toast"
import { hasPermission } from "@/lib/permissions"
import type { User } from "@/lib/api-types"
import { authSessionGeneration } from "@/lib/auth-session"
import { cacheCreatedUser, invalidateAdmin } from "@/lib/admin-cache"
import { Empty, PaginationBar } from "@/components/admin-fields"
import { Field, SelectField } from "@/components/admin-form-fields"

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
  const refreshSpin = useMinSpin(refreshing)

  const me = useMe()
  const currentUser = me.data?.user
  const qc = useQueryClient()
  const [query, setQuery] = React.useState("")
  const debouncedQuery = useDebouncedValue(query, 300)
  const [userPage, setUserPage] = React.useState(1)
  const [roleFilter, setRoleFilter] = React.useState("all")
  const [statusFilter, setStatusFilter] = React.useState("all")
  const [securityFilter, setSecurityFilter] = React.useState("all")
  const [detailUserId, setDetailUserId] = React.useState<string | null>(null)
  const detailTrigger = React.useRef<HTMLButtonElement | null>(null)
  const detailUser = users.find((item) => item.id === detailUserId)
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const canCreate = hasPermission(currentUser, "admin.users.create")
  const canDelete = hasPermission(currentUser, "admin.users.delete")
  const keyword = debouncedQuery.trim().toLowerCase()
  const filteredUsers = React.useMemo(
    () =>
      users.filter((item) => {
        if (roleFilter !== "all" && item.role !== roleFilter) return false
        if (statusFilter !== "all" && (statusFilter === "active" ? item.disabled : !item.disabled))
          return false
        if (
          securityFilter !== "all" &&
          (securityFilter === "enabled" ? !item.twoFactorEnabled : item.twoFactorEnabled)
        )
          return false
        return (
          !keyword ||
          [item.id, item.email, item.displayName, ...(item.mailboxes || [])].some((value) =>
            value?.toLowerCase().includes(keyword)
          )
        )
      }),
    [users, keyword, roleFilter, statusFilter, securityFilter]
  )
  const counts = React.useMemo(() => {
    let disabled = 0
    let secured = 0
    for (const item of users) {
      if (item.disabled) disabled++
      if (item.twoFactorEnabled) secured++
    }
    return { disabled, secured }
  }, [users])
  React.useEffect(() => {
    setUserPage(1)
  }, [debouncedQuery, roleFilter, statusFilter, securityFilter])
  const userSlice = paginateSlice(filteredUsers, userPage)
  const { mutate: removeUser, isPending: removing } = useCredentialMutation({
    mutationFn: (input: { id: string; password?: string }) =>
      api.deleteUser(input.id, input.password),
    onSuccess: () => {
      setPendingConfirm(null)
      invalidateAdmin(qc)
      toast({ title: uiText("用户已删除") })
    },
    onError: (e) => toast({ title: uiText("删除失败"), description: errorMessage(e) }),
  })
  const showDetails = React.useCallback((id: string, trigger: HTMLButtonElement) => {
    detailTrigger.current = trigger
    setDetailUserId(id)
  }, [])
  const confirmDelete = React.useCallback(
    (user: AdminUser) => {
      setPendingConfirm({
        title: uiText("删除用户？"),
        description: uiMessage("将删除 {0} 及其关联数据。", [user.email]),
        confirmText: "删除用户",
        requirePassword: true,
        onConfirm: (password) => removeUser({ id: user.id, password }),
      })
    },
    [removeUser]
  )
  return (
    <div className="space-y-4" data-blue-mail-i18n-ignore>
      {!loading && !failed && (
        <div className="grid auto-rows-fr grid-cols-2 gap-3 xl:grid-cols-4">
          <Stat icon={<Users />} label={uiText("用户总数")} value={uiText("{0}", [users.length])} />
          <Stat
            icon={<CheckCircle2 />}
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
          <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
            <CardTitle>{uiText("用户管理")}</CardTitle>
            <div className="flex flex-wrap gap-2">
              <Button variant="outline" size="sm" onClick={onRefresh} disabled={refreshing}>
                <RefreshCcw className={cn("h-4 w-4", refreshSpin && "animate-spin")} />
                {refreshing ? uiText("刷新中...") : uiText("刷新")}
              </Button>
              {canCreate && <CreateUserDialog />}
            </div>
          </div>
        </CardHeader>
        <CardContent className="space-y-4" aria-busy={refreshing}>
          {loading ? (
            <div role="status">
              <Empty text={uiText("正在加载用户...")} />
            </div>
          ) : failed ? (
            <div role="alert">
              <Empty text={uiText("无法加载用户列表，请刷新重试")} />
            </div>
          ) : (
            <>
              <div className="grid grid-cols-2 gap-2 xl:flex xl:items-center">
                <div className="col-span-2 flex min-w-0 items-center gap-2 xl:contents">
                  <div className="relative min-w-0 flex-1 xl:max-w-md">
                    <Search className="absolute left-3 top-2.5 h-4 w-4 text-muted-foreground" />
                    <Input
                      value={query}
                      onChange={(event) => setQuery(event.target.value)}
                      placeholder={uiText("搜索用户或邮箱")}
                      aria-label={uiText("搜索用户、邮箱、显示名称或 ID")}
                      className="pl-9"
                    />
                  </div>
                  <div
                    className="shrink-0 text-xs tabular-nums text-muted-foreground xl:order-last xl:ml-auto xl:text-sm"
                    role="status"
                  >
                    {uiText("显示 {0} / {1} 位用户", [filteredUsers.length, users.length])}
                  </div>
                </div>
                <Select value={roleFilter} onValueChange={setRoleFilter}>
                  <SelectTrigger className="w-full xl:w-36" aria-label={uiText("身份")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部角色")}</SelectItem>
                    <SelectItem value="admin">{uiText("超级管理员")}</SelectItem>
                    <SelectItem value="user">{uiText("普通用户")}</SelectItem>
                  </SelectContent>
                </Select>
                <Select value={statusFilter} onValueChange={setStatusFilter}>
                  <SelectTrigger className="w-full xl:w-36" aria-label={uiText("状态")}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部状态")}</SelectItem>
                    <SelectItem value="active">{uiText("正常")}</SelectItem>
                    <SelectItem value="disabled">{uiText("停用")}</SelectItem>
                  </SelectContent>
                </Select>
                <Select value={securityFilter} onValueChange={setSecurityFilter}>
                  <SelectTrigger
                    className="col-span-2 w-full xl:w-48"
                    aria-label={uiText("双因素认证")}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{uiText("全部双因素认证状态")}</SelectItem>
                    <SelectItem value="enabled">{uiText("已启用")}</SelectItem>
                    <SelectItem value="disabled">{uiText("未启用")}</SelectItem>
                  </SelectContent>
                </Select>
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
                        onDelete={canDelete ? confirmDelete : undefined}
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
          open={!!pendingConfirm}
          title={pendingConfirm?.title || ""}
          description={pendingConfirm?.description}
          confirmText={pendingConfirm?.confirmText || uiText("删除")}
          destructive
          pending={removing}
          onOpenChange={(open) => {
            if (!open) setPendingConfirm(null)
          }}
          onConfirm={(password) => pendingConfirm?.onConfirm(password)}
          requirePassword={pendingConfirm?.requirePassword ?? false}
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
        <div className="min-h-9">
          <Button
            variant="link"
            className="h-auto max-w-full justify-start p-0 text-left md:max-w-64"
            onClick={(event) => onDetails(user.id, event.currentTarget)}
            aria-label={uiText("查看用户详情：{0}", [user.displayName || user.email])}
          >
            <span className="truncate">{user.displayName || user.email}</span>
          </Button>
          {user.displayName && (
            <div className="truncate text-xs text-muted-foreground">{user.email}</div>
          )}
        </div>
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
        className="max-md:bg-transparent! max-md:empty:hidden md:sticky md:right-0"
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

function UserPermissionGroupsCell({ user }: { user: AdminUser }) {
  useUiLanguage()

  const groups = user.permissionGroups || []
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
function assignableGroups(data: Awaited<ReturnType<typeof api.permissionGroups>>) {
  return (data.items || []).filter(
    (group) => group.id !== "pg_super_admin" && group.id !== "pg_regular_user"
  )
}

function useAssignableGroups(enabled: boolean) {
  return useQuery({
    queryKey: ["admin", "permission-groups"],
    queryFn: api.permissionGroups,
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

  const qc = useQueryClient()
  const [editOpen, setEditOpen] = React.useState(false)
  const [passwordOpen, setPasswordOpen] = React.useState(false)
  const [pendingStatus, setPendingStatus] = React.useState<boolean | null>(null)
  const [pendingRoleChange, setPendingRoleChange] = React.useState<"admin" | "user" | null>(null)
  const [resetTwoFactorOpen, setResetTwoFactorOpen] = React.useState(false)
  const canUpdate = hasPermission(currentUser, "admin.users.update")
  // 目标是超级管理员时，只有超级管理员才能对其做敏感操作（停用/重置密码/重置 2FA）。
  // 后端必须有同等校验，这里只是不暴露入口。
  const canManageTarget = user.role !== "admin" || currentUser?.role === "admin"
  const canChangeStatus = canUpdate && canManageTarget
  // 角色变更（提权/降权）仅限超级管理员。
  const canChangeRole = canUpdate && currentUser?.role === "admin"
  const canResetPassword = hasPermission(currentUser, "admin.users.reset_password")
  const resetTwoFactor = useCredentialMutation({
    mutationFn: (currentPassword: string) => api.resetUserTwoFactor(user.id, currentPassword),
    onSuccess: () => {
      setResetTwoFactorOpen(false)
      invalidateAdmin(qc)
      toast({
        title: uiText("已重置双因素认证"),
        description: uiText("该用户的会话与 API Token 已同时失效"),
      })
    },
    onError: (e) => toast({ title: uiText("重置失败"), description: errorMessage(e) }),
  })
  const update = useCredentialMutation({
    mutationFn: (payload: Parameters<typeof api.updateUser>[1]) => api.updateUser(user.id, payload),
    onSuccess: () => {
      setPendingStatus(null)
      setPendingRoleChange(null)
      invalidateAdmin(qc)
      toast({ title: uiText("用户已更新") })
    },
    onError: (e) => toast({ title: uiText("更新失败"), description: errorMessage(e) }),
  })
  if (!canUpdate && !canResetPassword && !onDelete) return null
  return (
    <div className="flex shrink-0 items-center justify-end gap-1" data-row-actions="user">
      {canChangeStatus && (
        <Button
          variant="outline"
          size="sm"
          className="w-[4.75rem] px-0"
          disabled={user.protected || update.isPending}
          title={user.protected ? uiText("默认管理员不可停用") : undefined}
          aria-label={uiText(user.disabled ? "启用用户：{0}" : "停用用户：{0}", [user.email])}
          onClick={() => setPendingStatus(!user.disabled)}
        >
          {user.protected ? uiText("不可停用") : user.disabled ? uiText("启用") : uiText("停用")}
        </Button>
      )}
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className="h-8 w-8 text-muted-foreground hover:text-foreground"
            disabled={update.isPending}
            aria-label={uiText("用户操作：{0}", [user.email])}
          >
            <MoreHorizontal className="h-4 w-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {canUpdate && (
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
              onSelect={() => setResetTwoFactorOpen(true)}
            >
              {uiText("重置双因素认证")}
            </DropdownMenuItem>
          )}
          {!user.protected && canChangeRole && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                onSelect={() => setPendingRoleChange(user.role === "admin" ? "user" : "admin")}
              >
                {user.role === "admin" ? uiText("设为普通用户") : uiText("设为超级管理员")}
              </DropdownMenuItem>
            </>
          )}
          {!user.protected && onDelete && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem className="text-destructive" onSelect={onDelete}>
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
          confirmText={pendingStatus ? "停用用户" : "启用用户"}
          destructive={pendingStatus === true}
          pending={update.isPending}
          onOpenChange={(open) => {
            if (!open && !update.isPending) setPendingStatus(null)
          }}
          onConfirm={() => {
            if (pendingStatus !== null && canChangeStatus && !user.protected && !update.isPending)
              update.mutate({ disabled: pendingStatus })
          }}
        />
      )}
      {resetTwoFactorOpen && (
        <ConfirmDialog
          open
          title={uiMessage("重置 {0} 的双因素认证？", [user.email])}
          description="该用户的所有会话与 API Token 会立即失效，需要重新绑定验证器才能再次登录。"
          confirmText="重置双因素"
          destructive
          pending={resetTwoFactor.isPending}
          requirePassword
          onOpenChange={(open) => {
            if (!open && !resetTwoFactor.isPending) setResetTwoFactorOpen(false)
          }}
          onConfirm={(password) => {
            if (!resetTwoFactor.isPending) resetTwoFactor.mutate(password || "")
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
            pendingRoleChange === "admin"
              ? "超级管理员拥有全部管理权限，可管理所有用户、邮箱和系统设置。"
              : "该用户将失去全部管理权限，只能使用自己的邮箱。"
          }
          confirmText={pendingRoleChange === "admin" ? "设为超级管理员" : "设为普通用户"}
          destructive={pendingRoleChange === "user"}
          requirePassword
          pending={update.isPending}
          onOpenChange={(open) => {
            if (!open && !update.isPending) setPendingRoleChange(null)
          }}
          onConfirm={(password) => {
            if (pendingRoleChange !== null && !user.protected && !update.isPending)
              update.mutate({ role: pendingRoleChange, currentPassword: password || "" })
          }}
        />
      )}
      {canUpdate && editOpen && (
        <EditUserDialog key={user.id} user={user} open={editOpen} onOpenChange={setEditOpen} />
      )}
      {canResetPassword && passwordOpen && (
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
      if (problem) throw new Error(uiText(problem))
      return api.createUser({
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
      cacheCreatedUser(qc, user, generation)
      setOpen(false)
      setPermissionGroupIds([])
      setRole("user")
      setStatus("active")
      toast({ title: uiText("用户已创建") })
    },
    onError: (e) => toast({ title: uiText("创建失败"), description: errorMessage(e) }),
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
        <Button size="sm">
          <Plus className="h-4 w-4" />
          {uiText("用户")}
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

  const qc = useQueryClient()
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
  const mut = useCredentialMutation({
    mutationFn: (form: FormData) => {
      const displayName = String(form.get("displayName") || "").trim()
      const isDisabled = disabled === "disabled"
      return api.updateUser(user.id, {
        displayName: displayName !== initial.displayName ? displayName : undefined,
        role: roleChanged ? role : undefined,
        disabled: isDisabled !== initial.disabled ? isDisabled : undefined,
        permissionGroupIds:
          needsGroups && (roleChanged || groupsChanged) ? permissionGroupIds : undefined,
        currentPassword: roleChanged ? String(form.get("currentPassword") || "") : undefined,
      })
    },
    onSuccess: () => {
      invalidateAdmin(qc)
      onOpenChange(false)
      toast({ title: uiText("用户已更新") })
    },
    onError: (e) => toast({ title: uiText("更新失败"), description: errorMessage(e) }),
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
          <DialogFooter>
            <Button disabled={mut.isPending || waitingForGroups}>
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

  const mut = useCredentialMutation({
    mutationFn: (form: FormData) => {
      const password = String(form.get("password") || "")
      const problem = newPasswordProblem(password)
      if (problem) throw new Error(uiText(problem))
      return api.resetUserPassword(user.id, password, String(form.get("currentPassword") || ""))
    },
    onSuccess: () => {
      onOpenChange(false)
      formRef.current?.reset()
      toast({ title: uiText("密码已重置") })
    },
    onError: (e) => toast({ title: uiText("重置失败"), description: errorMessage(e) }),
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
          <DialogFooter>
            <Button disabled={mut.isPending}>
              {mut.isPending ? uiText("重置中...") : uiText("重置")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
