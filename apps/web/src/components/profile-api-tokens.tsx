import { uiMessage, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"
import { Copy } from "lucide-react"
import type { api, APIToken, User } from "@/lib/api"
import { usePageVisible } from "@/hooks/use-page-visible"
import { apiTokenStatus } from "@/lib/api-token-status"
import { createTextMatcher } from "@/lib/text-matcher"
import {
  apiTokenScopesEqual,
  storedTokenScopes,
  tokenSnapshotChanged,
} from "@/lib/api-token-snapshot"
import { hasAdminAccess, hasPermission } from "@/lib/permissions"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { NativeSelect } from "@/components/ui/native-select"
import { PasswordInput } from "@/components/ui/password-input"
import { OneTimeCodeInput } from "@/components/ui/one-time-code-input"
import { Badge } from "@/components/ui/badge"
import { StatusBadge } from "@/components/status-badge"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { type PendingConfirm, Field, EmptyState } from "@/components/profile-fields"
import { formatDateTime } from "@/lib/profile-helpers"

function dateInputValue(date: Date) {
  const year = date.getFullYear()
  const month = String(date.getMonth() + 1).padStart(2, "0")
  const day = String(date.getDate()).padStart(2, "0")
  return `${year}-${month}-${day}`
}

function dateInputToISOString(value: string) {
  if (!value) return undefined
  const [year, month, day] = value.split("-").map(Number)
  return new Date(year, month - 1, day, 23, 59, 59, 999).toISOString()
}

const apiTokenScopeOptions = [
  ["*", "全部权限（谨慎）"],
  ["messages:send", "发送邮件"],
  ["messages:read", "读取邮件与投递状态"],
  ["messages:manage", "重试或取消发送"],
  ["domains:read", "查看域名"],
  ["domains:write", "管理域名"],
  ["mailboxes:read", "查看邮箱"],
  ["mailboxes:write", "管理邮箱"],
  ["users:reset-password", "重置用户密码"],
  ["dns:read", "查看 DNS"],
  ["dns:check", "执行 DNS 检测"],
  ["aliases:read", "查看别名"],
  ["aliases:write", "管理别名"],
] as const

const tokensPerPage = 50
const scopeLabels = new Map<string, string>(apiTokenScopeOptions)

// 与 docs/API.md 的 scope 权限表一致：管理类 scope 需要至少一个 admin.* 权限，
// 重置密码还需 admin.users.reset_password。scope 只会收缩权限，不向无权用户展示。
const apiTokenAdminScopes = new Set([
  "*",
  "domains:read",
  "domains:write",
  "mailboxes:read",
  "mailboxes:write",
  "users:reset-password",
  "dns:read",
  "dns:check",
  "aliases:read",
  "aliases:write",
])

function apiTokenScopeAllowed(user: User | undefined | null, scope: string) {
  if (!apiTokenAdminScopes.has(scope)) return true
  if (!hasAdminAccess(user)) return false
  if (scope === "users:reset-password") return hasPermission(user, "admin.users.reset_password")
  return true
}

function toggleApiTokenScope(current: string[], value: string, checked: boolean) {
  if (checked) {
    if (value === "*") return ["*"]
    const withoutWildcard = current.filter((scope) => scope !== "*")
    return withoutWildcard.includes(value) ? withoutWildcard : [...withoutWildcard, value]
  }
  return current.filter((scope) => scope !== value)
}

export default function ApiTokensSection({
  user,
  items,
  loading,
  failed,
  retrying,
  onRetry,
  pending,
  onCreate,
  onUpdate,
  onDelete,
  onCopy,
}: {
  user: User | undefined | null
  items: APIToken[]
  loading: boolean
  failed: boolean
  retrying: boolean
  onRetry: () => void
  pending: boolean
  onCreate: typeof api.createApiToken
  onUpdate: typeof api.updateApiToken
  onDelete: typeof api.deleteApiToken
  onCopy: (text: string) => void
}) {
  useUiLanguage()

  const needsCode = !!user?.twoFactorEnabled
  const creating = React.useRef(false)
  const [createdToken, setCreatedToken] = React.useState<{ id: string; value: string }>()
  const [pendingConfirm, setPendingConfirm] = React.useState<PendingConfirm | null>(null)
  const [scopes, setScopes] = React.useState<string[]>(["messages:send", "messages:read"])
  const [editingToken, setEditingToken] = React.useState<APIToken | null>(null)
  const [editingScopes, setEditingScopes] = React.useState<string[]>([])
  const [editingPassword, setEditingPassword] = React.useState("")
  const [editingCode, setEditingCode] = React.useState("")
  const [enablingToken, setEnablingToken] = React.useState<APIToken | null>(null)
  const [enablePassword, setEnablePassword] = React.useState("")
  const [enableCode, setEnableCode] = React.useState("")
  const [togglePendingId, setTogglePendingId] = React.useState("")
  const [query, setQuery] = React.useState("")
  const [status, setStatus] = React.useState("all")
  const filtering = !!query.trim() || status !== "all"
  const matches = createTextMatcher(query)
  const now = Date.now()
  const rows = items.map((item) => ({ item, ...apiTokenStatus(item, now) }))
  const visibleRows = rows.filter(({ item, state, expiringSoon }) => {
    if (status === "soon" ? !expiringSoon : status !== "all" && state !== status) return false
    if (!query.trim()) return true
    const grants = storedTokenScopes(item)
    return matches(
      item.name,
      ...grants,
      ...grants.map((scope) => uiText(scopeLabels.get(scope) ?? ""))
    )
  })

  // 筛选、到期提醒和弹窗授权校验仍覆盖完整列表，只挂载当前页的操作按钮。
  const [page, setPage] = React.useState(1)
  const pages = Math.max(1, Math.ceil(visibleRows.length / tokensPerPage))
  const currentPage = Math.min(page, pages)
  const start = (currentPage - 1) * tokensPerPage
  React.useEffect(() => setPage((value) => Math.min(value, pages)), [pages])

  // 仅在最近的状态边界刷新本地视图。长于浏览器定时器上限时分段等待。
  const pageVisible = usePageVisible()
  const [tick, refreshTime] = React.useReducer((count: number) => count + 1, 0)
  const nextChangeAt = rows.reduce((next, row) => Math.min(next, row.nextChangeAt), Infinity)
  React.useEffect(() => {
    if (!pageVisible || !Number.isFinite(nextChangeAt)) return
    const timer = window.setTimeout(refreshTime, Math.min(nextChangeAt - Date.now(), 2_147_483_647))
    return () => window.clearTimeout(timer)
  }, [pageVisible, nextChangeAt, tick])

  function closeTokenEditor() {
    setEditingToken(null)
    setEditingPassword("")
    setEditingCode("")
    setEditingScopes([])
  }
  function closeEnableDialog() {
    setEnablingToken(null)
    setEnablePassword("")
    setEnableCode("")
  }
  const toggleTokenDisabled = React.useCallback(
    async (item: APIToken, disabled: boolean, password?: string, code?: string) => {
      if (togglePendingId || item.revoked) return
      // 点击事件可能先于到期定时器执行。
      if (!disabled && apiTokenStatus(item, Date.now()).expired) {
        refreshTime()
        return false
      }
      setTogglePendingId(item.id)
      try {
        await onUpdate(
          item.id,
          password !== undefined
            ? { disabled, currentPassword: password, twoFactorCode: code }
            : { disabled }
        )
        return true
      } catch {
        return false
      } finally {
        setTogglePendingId("")
      }
    },
    [togglePendingId, onUpdate]
  )
  const editToken = React.useCallback((item: APIToken) => {
    setEditingToken(item)
    setEditingScopes(storedTokenScopes(item))
    setEditingPassword("")
  }, [])
  const toggleToken = React.useCallback(
    (item: APIToken) => {
      if (item.disabled) {
        setEnablePassword("")
        setEnablingToken(item)
      } else {
        void toggleTokenDisabled(item, true)
      }
    },
    [toggleTokenDisabled]
  )
  const revokeToken = React.useCallback(
    (item: APIToken) => {
      setPendingConfirm({
        title: uiText(item.revoked ? "删除已撤销的 Token 记录？" : "撤销 API Token？"),
        description: item.revoked
          ? uiMessage("Token “{0}” 已永久撤销。删除后将无法再查看这条记录。", [item.name])
          : uiMessage("Token “{0}” 撤销后无法恢复，正在使用它的集成会立即失效。", [item.name]),
        confirmText: item.revoked ? "删除记录" : "撤销 Token",
        destructive: true,
        onConfirm: async () => {
          try {
            await onDelete(item.id)
            setCreatedToken((current) => (current?.id === item.id ? undefined : current))
            setPendingConfirm(null)
          } catch {
            // 撤销失败时保留确认框，错误由 mutation 提示。
          }
        },
      })
    },
    [onDelete]
  )
  // 创建表单会隐藏已失去的权限。清除这些选择，否则用户无法取消勾选，
  // 也不能提交剩余权限。编辑已有 Token 时保留原范围供用户明确移除。
  React.useEffect(() => {
    setScopes((current) => {
      const allowed = current.filter((scope) => apiTokenScopeAllowed(user, scope))
      return allowed.length === current.length ? current : allowed
    })
  }, [user])
  // 权限刷新到 effect 执行之间仍须在提交时校验。
  const canSubmitScopes = (values: string[]) =>
    values.length > 0 && values.every((scope) => apiTokenScopeAllowed(user, scope))
  const dialogToken = editingToken ?? enablingToken
  const dialogError = failed
    ? "无法确认最新权限，请关闭弹窗并重试加载 Token 列表。"
    : dialogToken && tokenSnapshotChanged(dialogToken, items)
      ? "Token 已变更或撤销，请关闭弹窗并核对最新权限。"
      : enablingToken && apiTokenStatus(enablingToken, now).expired
        ? "Token 已过期，无法重新启用。"
        : ""
  const conflictAlert = dialogError && !pending && (
    <p role="alert" className="text-sm text-destructive">
      {uiText(dialogError)}
    </p>
  )
  const previousScopes = editingToken ? storedTokenScopes(editingToken) : []
  const editingScopesChanged = !!editingToken && !apiTokenScopesEqual(editingScopes, previousScopes)
  // 与服务端 apiTokenScopesSubset 保持一致。收窄权限不额外要求动态码。
  const needsEditCode =
    needsCode &&
    !previousScopes.includes("*") &&
    editingScopes.some((scope) => !previousScopes.includes(scope))
  const defaultExpiresAt = React.useMemo(
    () => dateInputValue(new Date(Date.now() + 90 * 24 * 60 * 60 * 1000)),
    []
  )

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (pending || creating.current || !canSubmitScopes(scopes)) return
    const target = event.currentTarget
    const form = new FormData(target)
    const expiresAt = dateInputToISOString(String(form.get("expiresAt") || ""))
    const name = String(form.get("name") || "").trim()
    // 提交前做字段级校验：纯空格名称、过去的到期日期都直接标在对应输入框上。
    const nameInput = target.elements.namedItem("name")
    const expiresInput = target.elements.namedItem("expiresAt")
    if (nameInput instanceof HTMLInputElement) {
      nameInput.setCustomValidity(name ? "" : uiText("请输入名称"))
      if (!name) return void nameInput.reportValidity()
    }
    if (expiresInput instanceof HTMLInputElement) {
      const expired = !!expiresAt && new Date(expiresAt).getTime() <= Date.now()
      expiresInput.setCustomValidity(expired ? uiText("到期日期需要晚于今天") : "")
      if (expired) return void expiresInput.reportValidity()
    }
    creating.current = true
    try {
      const res = await onCreate({
        name,
        expiresAt,
        scopes,
        currentPassword: String(form.get("currentPassword") || ""),
        twoFactorCode: String(form.get("twoFactorCode") || ""),
      })
      setCreatedToken({ id: res.item.id, value: res.token })
      setPage(1)
      target.reset()
      setScopes(["messages:send", "messages:read"])
    } catch {
      // Mutation-level error handling already shows the toast.
    } finally {
      creating.current = false
    }
  }

  return (
    <div className="space-y-6">
      <Card>
        <CardHeader>
          <CardTitle>{uiText("创建 Token")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-5">
          {createdToken && (
            <div className="rounded-lg border border-warning-border bg-warning-soft p-4 text-warning-strong dark:text-warning">
              <div className="text-sm font-medium text-warning-strong dark:text-warning">
                {uiText("只显示一次，请立即复制保存")}
              </div>
              <div className="mt-2 flex min-w-0 flex-col gap-2 sm:flex-row">
                <code className="min-w-0 flex-1 select-all overflow-x-auto rounded border border-border/70 bg-background/80 px-3 py-2 text-xs">
                  {createdToken.value}
                </code>
                <Button type="button" variant="outline" onClick={() => onCopy(createdToken.value)}>
                  <Copy className="h-4 w-4" />
                  {uiText("复制")}
                </Button>
                <Button type="button" variant="outline" onClick={() => setCreatedToken(undefined)}>
                  {uiText("已保存，清除明文")}
                </Button>
              </div>
            </div>
          )}

          <form className="space-y-4" onSubmit={submit}>
            <div className="grid gap-4 md:grid-cols-[minmax(0,1fr)_160px_180px_180px] md:items-end">
              <Field label={uiText("名称")}>
                <Input
                  name="name"
                  disabled={pending}
                  required
                  maxLength={80}
                  placeholder="billing-system"
                  onInput={(event) => event.currentTarget.setCustomValidity("")}
                />
              </Field>
              <Field label={uiText("到期日期")}>
                <Input
                  name="expiresAt"
                  disabled={pending}
                  type="date"
                  defaultValue={defaultExpiresAt}
                  onInput={(event) => event.currentTarget.setCustomValidity("")}
                  max="9999-12-31"
                  min={dateInputValue(new Date())}
                  required
                />
              </Field>
              <Field label={uiText("当前密码")}>
                <PasswordInput
                  name="currentPassword"
                  disabled={pending}
                  required
                  autoComplete="current-password"
                />
              </Field>
              <Field label={uiText("动态验证码")}>
                <OneTimeCodeInput
                  name="twoFactorCode"
                  disabled={pending}
                  required={needsCode}
                  placeholder={uiText(needsCode ? "请输入 6 位动态验证码" : "未开启两步验证可留空")}
                />
              </Field>
            </div>
            <Field label={uiText("授权范围")}>
              <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
                {apiTokenScopeOptions
                  .filter(([value]) => apiTokenScopeAllowed(user, value))
                  .map(([value, label]) => (
                    <label
                      key={value}
                      className="flex items-center gap-2 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 text-sm"
                    >
                      <Checkbox
                        disabled={pending}
                        checked={scopes.includes(value)}
                        onCheckedChange={(checked) =>
                          setScopes((current) =>
                            toggleApiTokenScope(current, value, checked === true)
                          )
                        }
                      />
                      <span>{uiText(label)}</span>
                    </label>
                  ))}
              </div>
            </Field>
            <div className="flex justify-end">
              <Button disabled={pending || !canSubmitScopes(scopes)}>
                {pending ? uiText("创建中...") : uiText("创建 Token")}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <CardTitle>{uiText("已创建的 Token")}</CardTitle>
            {!loading && !failed && (
              <Badge role="status" variant="secondary">
                {filtering
                  ? uiText("显示 {0} / {1} 个", [visibleRows.length, items.length])
                  : uiText("{0} 个", [items.length])}
              </Badge>
            )}
          </div>
        </CardHeader>
        <CardContent className="space-y-3">
          {loading && <p role="status">{uiText("加载中...")}</p>}
          {failed && (
            <div role="alert" className="flex items-center gap-2 text-sm text-destructive">
              {uiText(
                items.length ? "刷新失败，当前显示上次加载的数据。" : "Token 列表加载失败，请重试。"
              )}
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={retrying}
                onClick={onRetry}
              >
                {uiText("重试")}
              </Button>
            </div>
          )}
          {items.length > 0 && (
            <div className="flex flex-wrap items-center gap-2">
              <Input
                type="search"
                className="min-w-44 flex-1"
                autoComplete="off"
                aria-label={uiText("搜索 Token 名称或授权范围")}
                placeholder={uiText("搜索 Token 名称或授权范围")}
                value={query}
                onChange={(event) => {
                  setQuery(event.target.value)
                  setPage(1)
                }}
              />
              <NativeSelect
                className="w-auto"
                aria-label={uiText("Token 状态")}
                value={status}
                onChange={(event) => {
                  setStatus(event.target.value)
                  setPage(1)
                }}
              >
                <option value="all">{uiText("全部状态")}</option>
                <option value="active">{uiText("可用")}</option>
                <option value="soon">{uiText("7 天内到期（可用）")}</option>
                <option value="disabled">{uiText("已禁用")}</option>
                <option value="revoked">{uiText("已撤销")}</option>
                <option value="expired">{uiText("已过期")}</option>
              </NativeSelect>
              {filtering && (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() => {
                    setQuery("")
                    setStatus("all")
                    setPage(1)
                  }}
                >
                  {uiText("清除筛选")}
                </Button>
              )}
            </div>
          )}
          {items.length > 0 && !visibleRows.length && (
            <EmptyState text={uiText("没有匹配的 Token")} />
          )}
          {pages > 1 && (
            <nav
              aria-label={uiText("Token 分页")}
              className="flex items-center justify-between gap-2"
            >
              <Button
                type="button"
                variant="outline"
                size="sm"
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
                variant="outline"
                size="sm"
                disabled={currentPage === pages}
                onClick={() => setPage(currentPage + 1)}
              >
                {uiText("下一页")}
              </Button>
            </nav>
          )}
          {visibleRows
            .slice(start, start + tokensPerPage)
            .map(({ item, expired, expiringSoon }) => (
              <TokenRow
                key={item.id}
                item={item}
                expired={expired}
                expiringSoon={expiringSoon}
                pending={pending}
                toggling={!!togglePendingId}
                onEdit={editToken}
                onToggle={toggleToken}
                onRevoke={revokeToken}
              />
            ))}
          {!loading && !failed && items.length === 0 && (
            <EmptyState text={uiText("暂无 API Token")} />
          )}
        </CardContent>
      </Card>

      <Dialog
        open={!!editingToken}
        onOpenChange={(open) => {
          if (!open && !pending) closeTokenEditor()
        }}
      >
        <DialogContent
          aria-describedby={undefined}
          closeDisabled={pending}
          className="max-h-[92dvh] overflow-y-auto sm:max-w-2xl"
        >
          <DialogHeader>
            <DialogTitle>{uiText("编辑 Token 权限")}</DialogTitle>
          </DialogHeader>
          {conflictAlert}
          <div className="grid gap-2 sm:grid-cols-2">
            {apiTokenScopeOptions
              .filter(
                ([value]) => apiTokenScopeAllowed(user, value) || editingScopes.includes(value)
              )
              .map(([value, label]) => (
                <label
                  key={value}
                  className="flex items-center gap-2 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 text-sm"
                >
                  <Checkbox
                    disabled={pending}
                    checked={editingScopes.includes(value)}
                    onCheckedChange={(checked) =>
                      setEditingScopes((current) =>
                        toggleApiTokenScope(current, value, checked === true)
                      )
                    }
                  />
                  <span>{uiText(label)}</span>
                </label>
              ))}
          </div>
          <Field label={uiText("当前密码")}>
            <PasswordInput
              autoComplete="current-password"
              disabled={pending}
              value={editingPassword}
              onChange={(event) => setEditingPassword(event.target.value)}
            />
          </Field>
          <Field label={uiText("动态验证码")}>
            <OneTimeCodeInput
              required={needsEditCode}
              placeholder={uiText(needsEditCode ? "扩展权限需要 6 位动态验证码" : "可留空")}
              disabled={pending}
              value={editingCode}
              onValueChange={setEditingCode}
            />
          </Field>
          <DialogFooter>
            <Button type="button" variant="outline" disabled={pending} onClick={closeTokenEditor}>
              {uiText("取消")}
            </Button>
            <Button
              type="button"
              disabled={
                pending ||
                !!dialogError ||
                !canSubmitScopes(editingScopes) ||
                !editingScopesChanged ||
                !editingPassword.trim() ||
                ((needsEditCode || !!editingCode) && editingCode.length !== 6)
              }
              onClick={async () => {
                if (!editingToken || dialogError || !editingScopesChanged) return
                try {
                  await onUpdate(editingToken.id, {
                    scopes: editingScopes,
                    currentPassword: editingPassword,
                    twoFactorCode: editingCode,
                  })
                  closeTokenEditor()
                } catch {
                  // Mutation 层已经提示失败原因，保留对话框和密码让用户重试。
                }
              }}
            >
              {uiText("保存权限")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog
        open={!!enablingToken}
        onOpenChange={(open) => {
          if (!open && !pending && !togglePendingId) closeEnableDialog()
        }}
      >
        <DialogContent aria-describedby={undefined} closeDisabled={pending} className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{uiText("重新启用 Token")}</DialogTitle>
          </DialogHeader>
          {conflictAlert}
          <Field label={uiText("当前密码")}>
            <PasswordInput
              autoComplete="current-password"
              disabled={pending}
              value={enablePassword}
              onChange={(event) => setEnablePassword(event.target.value)}
            />
          </Field>
          <Field label={uiText("动态验证码")}>
            <OneTimeCodeInput
              required={needsCode}
              placeholder={uiText(needsCode ? "请输入 6 位动态验证码" : "未开启两步验证可留空")}
              disabled={pending}
              value={enableCode}
              onValueChange={setEnableCode}
            />
          </Field>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              disabled={pending || !!togglePendingId}
              onClick={closeEnableDialog}
            >
              {uiText("取消")}
            </Button>
            <Button
              type="button"
              disabled={
                pending ||
                !!dialogError ||
                !enablePassword.trim() ||
                !!togglePendingId ||
                ((needsCode || !!enableCode) && enableCode.length !== 6)
              }
              onClick={async () => {
                if (!enablingToken || dialogError) return
                const ok = await toggleTokenDisabled(
                  enablingToken,
                  false,
                  enablePassword,
                  enableCode
                )
                if (!ok) return
                closeEnableDialog()
              }}
            >
              {uiText("启用")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={!!pendingConfirm}
        title={pendingConfirm?.title || ""}
        description={pendingConfirm?.description}
        confirmText={pendingConfirm?.confirmText || uiText("撤销")}
        destructive={!!pendingConfirm?.destructive}
        pending={pending}
        onOpenChange={(open) => {
          if (!open) setPendingConfirm(null)
        }}
        onConfirm={() => pendingConfirm?.onConfirm()}
      />
    </div>
  )
}

const TokenRow = React.memo(function TokenRow({
  item,
  expired,
  expiringSoon,
  pending,
  toggling,
  onEdit,
  onToggle,
  onRevoke,
}: {
  item: APIToken
  expired: boolean
  expiringSoon: boolean
  pending: boolean
  toggling: boolean
  onEdit: (item: APIToken) => void
  onToggle: (item: APIToken) => void
  onRevoke: (item: APIToken) => void
}) {
  return (
    <div className="grid gap-3 rounded-lg bg-muted/40 p-4 lg:grid-cols-[minmax(0,1fr)_auto] lg:items-center">
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-2">
          <div className="min-w-0 truncate font-medium" title={item.name}>
            {item.name}
          </div>
          <StatusBadge tone={item.disabled ? "muted" : expired ? "warning" : "success"}>
            {uiText(
              item.revoked ? "已撤销" : item.disabled ? "已禁用" : expired ? "已过期" : "可用"
            )}
          </StatusBadge>
          {expiringSoon && <Badge variant="warning">{uiText("7 天内到期")}</Badge>}
        </div>
        <div className="mt-2 grid gap-1 text-xs text-muted-foreground sm:grid-cols-3">
          <span>{uiText("创建：{0}", [formatDateTime(item.createdAt)])}</span>
          <span>
            {uiText("过期：{0}", [
              item.expiresAt ? formatDateTime(item.expiresAt) : uiText("未设置"),
            ])}
          </span>
          <span>
            {uiText("最后使用：{0}", [
              item.lastUsedAt ? formatDateTime(item.lastUsedAt) : uiText("从未使用"),
            ])}
          </span>
        </div>
        <div className="mt-2 flex flex-wrap gap-1">
          {!item.scopes?.length && <Badge variant="outline">{uiText("未授予权限")}</Badge>}
          {storedTokenScopes(item).map((scope) => (
            <Badge key={scope} variant="outline" className="max-w-full" title={scope}>
              <span className="truncate">{scope}</span>
            </Badge>
          ))}
        </div>
      </div>
      <div className="flex shrink-0 flex-wrap gap-2">
        {!item.revoked && (
          <>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={pending}
              onClick={() => onEdit(item)}
            >
              {uiText("编辑权限")}
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={pending || expired || toggling}
              onClick={() => onToggle(item)}
            >
              {item.disabled ? uiText("启用") : uiText("禁用")}
            </Button>
          </>
        )}
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="border-destructive/30 text-destructive hover:border-destructive/50 hover:bg-destructive/10 hover:text-destructive"
          disabled={pending}
          onClick={() => onRevoke(item)}
        >
          {uiText(item.revoked ? "删除记录" : "撤销")}
        </Button>
      </div>
    </div>
  )
})
