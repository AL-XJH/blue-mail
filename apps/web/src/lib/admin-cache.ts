import type { QueryClient } from "@tanstack/react-query"
import type { AdminUser, Alias, Domain, ListResponse } from "./api-types"
import { authSessionGeneration } from "./auth-session"
import { refreshAfterWrite } from "./query-cache"

export function invalidateAdmin(qc: QueryClient) {
  refreshAfterWrite(qc, ["admin"])
  refreshAfterWrite(qc, ["mailboxes"])
  qc.invalidateQueries({ queryKey: ["me"] })
}

// 创建接口与列表返回相同的 AdminUser，列表按创建时间倒序。只补齐已有的完整列表，
// 不延长其余用户的缓存有效期，也不让迟到的旧账号回调把授权明细写入新会话。
export function cacheCreatedUser(qc: QueryClient, user: AdminUser, generation: number) {
  if (generation !== authSessionGeneration()) return
  const key = ["admin", "users"]
  const state = qc.getQueryState<ListResponse<AdminUser>>(key)
  if (
    state?.status === "success" &&
    state.fetchStatus === "idle" &&
    !state.isInvalidated &&
    state.data &&
    !state.data.nextCursor &&
    state.data.totalCount === undefined &&
    user?.id
  ) {
    // 刷新可能比创建响应更早拿到新记录。保留已加载的版本，避免重复或覆盖后续修改。
    if (!state.data.items.some((item) => item.id === user.id)) {
      qc.setQueryData(
        key,
        { items: [user, ...state.data.items] },
        {
          updatedAt: state.dataUpdatedAt,
        }
      )
    }
  } else {
    void refreshAfterWrite(qc, key)
  }
  // 默认组也有成员计数。创建登录账号不会更改操作者身份和邮箱归属。
  void refreshAfterWrite(qc, ["admin", "permission-groups"])
  void refreshAfterWrite(qc, ["admin", "overview"])
  void refreshAfterWrite(qc, ["share-users"])
}

const domainsKey = ["admin", "domains"]

export function domainListState(qc: QueryClient) {
  return qc.getQueryState<ListResponse<Domain>>(domainsKey)
}

export function refreshDomains(
  qc: QueryClient,
  change:
    "create" | "delete" | "update" | { domain: Domain; before: ReturnType<typeof domainListState> }
) {
  // 启停只改变状态。如果在提交期间发生过刷新、DNS 检测或并发写入，
  // 重新同步列表，不能让迟到的响应覆盖新状态。
  const state = domainListState(qc)
  if (
    typeof change === "object" &&
    state === change.before &&
    state?.status === "success" &&
    state.fetchStatus === "idle" &&
    !state.isInvalidated &&
    state.data?.items.some((item) => item.id === change.domain?.id)
  ) {
    const items = state.data.items.map((item) =>
      item.id === change.domain.id ? change.domain : item
    )
    qc.setQueryData(domainsKey, { ...state.data, items }, { updatedAt: state.dataUpdatedAt })
  } else {
    void refreshAfterWrite(qc, domainsKey)
  }
  // 删除会级联移除别名，现有邮箱则会阻止删除。概览只统计域名总数。
  if (change === "delete") void refreshAfterWrite(qc, ["admin", "aliases"])
  if (change === "create" || change === "delete") void refreshAfterWrite(qc, ["admin", "overview"])
  else void refreshAfterWrite(qc, ["mailboxes"])
  void refreshAfterWrite(qc, ["public-settings"])
  void refreshAfterWrite(qc, ["mailbox-apply-options"])
  void refreshAfterWrite(qc, ["domain-collection-targets"])
}

const aliasesKey = ["admin", "aliases"]

export function aliasListState(qc: QueryClient) {
  return {
    generation: authSessionGeneration(),
    state: qc.getQueryState<ListResponse<Alias>>(aliasesKey),
  }
}

type AliasChange = { alias: Alias; before: ReturnType<typeof aliasListState> } & (
  { kind: "toggle"; result: Alias } | { kind: "delete"; result: { ok: boolean } }
)

// 列表按来源排序。仅在原行和列表都未变化时就地启停或删除，新增仍按服务端排序重查。
export function refreshAliases(qc: QueryClient, change?: AliasChange) {
  if (change && change.before.generation !== authSessionGeneration()) return false
  const state = aliasListState(qc).state
  const confirmed =
    !change ||
    (change.kind === "delete"
      ? change.result?.ok === true
      : change.result?.id === change.alias.id && change.result.enabled === !change.alias.enabled)
  if (
    change &&
    confirmed &&
    state === change.before.state &&
    state?.status === "success" &&
    state.fetchStatus === "idle" &&
    !state.isInvalidated &&
    state.data &&
    !state.data.nextCursor &&
    state.data.totalCount === undefined &&
    state.data.items.includes(change.alias) &&
    (change.kind === "delete" ||
      (change.result.domainId === change.alias.domainId &&
        change.result.source === change.alias.source &&
        change.result.destination === change.alias.destination))
  ) {
    const items =
      change.kind === "delete"
        ? state.data.items.filter((item) => item !== change.alias)
        : state.data.items.map((item) =>
            item === change.alias ? { ...item, enabled: change.result.enabled } : item
          )
    qc.setQueryData(aliasesKey, { items }, { updatedAt: state.dataUpdatedAt })
  } else {
    void refreshAfterWrite(qc, aliasesKey)
  }
  if (change?.kind !== "toggle") void refreshAfterWrite(qc, ["admin", "overview"])
  void refreshAfterWrite(qc, ["domain-collection-targets"])
  return confirmed
}
