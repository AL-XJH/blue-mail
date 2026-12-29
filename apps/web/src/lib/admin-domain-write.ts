import type { QueryClient } from "@tanstack/react-query"
import { adminApi } from "./admin-api"
import type { Domain } from "./api-types"
import { domainListState, refreshDomains } from "./admin-cache"
import { authSessionGeneration } from "./auth-session"
import { ApiError } from "./ui-errors"

export const domainWriteKey = ["admin-domain-write"]

type DomainWrite =
  | { kind: "create"; name: string }
  | { kind: "update"; domain: Domain; status: Domain["status"] }
  | { kind: "delete"; domain: Domain }

function reviewedDomain(items: Domain[] | undefined, domain: Domain) {
  const matches = items?.filter((item) => item.id === domain.id)
  const row = matches?.[0]
  if (
    matches?.length !== 1 ||
    !row ||
    row.name !== domain.name ||
    row.status !== domain.status ||
    row.createdAt !== domain.createdAt
  )
    throw new ApiError(409, "域名状态已变化，请刷新后重试")
  return row
}

// 域名停用和删除会立即影响投递。离线不排队，回执丢失只回查，不能自动重放。
export function domainWriteOptions(client: QueryClient) {
  const generation = authSessionGeneration()
  function checkSession() {
    if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
  }
  function currentDomain(domain: Domain) {
    checkSession()
    const state = domainListState(client)
    if (state?.status !== "success" || state.fetchStatus !== "idle" || state.isInvalidated)
      throw new ApiError(409, "域名状态已变化，请刷新后重试")
    return reviewedDomain(state.data?.items, domain)
  }
  return {
    mutationKey: domainWriteKey,
    networkMode: "always" as const,
    retry: false,
    onMutate: () => ({ generation, before: domainListState(client) }),
    async mutationFn(change: DomainWrite) {
      checkSession()
      if (change.kind === "create") {
        const name = change.name.trim().toLowerCase().replace(/\.$/, "")
        if (!name || name.length > 253 || name.split(".").some((part) => !part || part.length > 63))
          throw new ApiError(400, "域名过长或格式无效（总长不超过 253，每段不超过 63 个字符）")
        const result = await adminApi.createDomain(name)
        if (
          typeof result?.id !== "string" ||
          !result.id.trim() ||
          result.name !== name ||
          result.status !== "active"
        )
          throw new ApiError(0, "响应内容格式错误")
        return result
      }
      const { domain } = change
      currentDomain(domain)
      // 列表观察者卸载时可能回退到缓存。启停和删除只接受独立读取的实际结果。
      const fresh = await adminApi.domains()
      reviewedDomain(fresh.items, domain)
      const current = currentDomain(domain)
      if (change.kind === "delete") {
        const result = await adminApi.deleteDomain(domain.id)
        if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
        return domain
      }
      const result = await adminApi.updateDomain(domain.id, { status: change.status })
      if (
        result?.id !== domain.id ||
        result.name !== domain.name ||
        result.status !== change.status
      )
        throw new ApiError(0, "未能确认域名状态，请刷新后核对")
      // 只合并本次写入字段，不能覆盖 DNS 检查结果。
      return { ...current, status: change.status }
    },
    onSettled(
      domain: Domain | undefined,
      error: Error | null,
      change: DomainWrite,
      context?: { generation: number; before: ReturnType<typeof domainListState> }
    ) {
      if (!context || context.generation !== authSessionGeneration()) return
      if (
        error instanceof ApiError &&
        error.status >= 400 &&
        error.status < 500 &&
        ![404, 408, 409].includes(error.status)
      )
        return
      if (change.kind === "update" && domain)
        refreshDomains(client, { domain, before: context.before })
      else refreshDomains(client, change.kind)
    },
  }
}
