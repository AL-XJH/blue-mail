import type { DNSCheckResult, DNSRecord, Domain, ListResponse } from "./api-types"
import { ApiError } from "./ui-errors"

function invalid() {
  return new ApiError(0, "响应内容格式错误")
}

function hasText(value: unknown): value is string {
  return typeof value === "string" && !!value.trim()
}

export function readDomains(data: ListResponse<Domain>) {
  if (!Array.isArray(data?.items)) throw invalid()
  const ids = new Set<string>()
  const names = new Set<string>()
  for (const row of data.items) {
    if (
      !hasText(row?.id) ||
      row.id === "." ||
      row.id === ".." ||
      ids.has(row.id) ||
      !hasText(row.name) ||
      names.has(row.name.toLowerCase()) ||
      !["active", "disabled"].includes(row.status) ||
      !["unchecked", "ok", "unknown", "error"].includes(row.dnsStatus) ||
      !hasText(row.dkimSelector) ||
      !hasText(row.createdAt) ||
      !Number.isFinite(Date.parse(row.createdAt))
    )
      throw invalid()
    ids.add(row.id)
    names.add(row.name.toLowerCase())
  }
  return data
}

export function readDNSRecords(data: { items: DNSRecord[] }, name: string) {
  if (!Array.isArray(data?.items)) throw invalid()
  let hasMX = false
  for (const row of data.items) {
    if (
      !hasText(row?.type) ||
      !hasText(row.name) ||
      !hasText(row.value) ||
      !Number.isSafeInteger(row.ttl) ||
      row.ttl < 0
    )
      throw invalid()
    // HELO 的 TXT 记录可以指向独立主机，MX 必须属于选中的域名。
    if (row.type === "MX") {
      if (row.name !== name) throw invalid()
      hasMX = true
    }
  }
  if (!hasMX) throw invalid()
  return data
}

export function readDNSCheck(data: DNSCheckResult, name: string) {
  if (
    data?.domain !== name ||
    !data.checks ||
    !["mx", "spf", "helo_spf", "dkim", "dmarc"].every((key) => Object.hasOwn(data.checks, key))
  )
    throw invalid()
  // 与后端 checkDNS 一致，确定失败优先于解析器暂时无法判定。
  let status = "ok"
  for (const check of Object.values(data.checks)) {
    if (
      typeof check?.ok !== "boolean" ||
      !hasText(check.message) ||
      (check.uncertain !== undefined && typeof check.uncertain !== "boolean") ||
      (check.uncertain && check.ok) ||
      (check.found !== undefined &&
        (!Array.isArray(check.found) || check.found.some((value) => typeof value !== "string")))
    )
      throw invalid()
    if (!check.ok && !check.uncertain) status = "error"
    else if (check.uncertain && status === "ok") status = "unknown"
  }
  if (status !== data.status) throw invalid()
  return data
}
