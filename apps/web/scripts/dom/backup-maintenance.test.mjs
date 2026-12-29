import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { BackupMaintenancePanel } = await import("@/components/backup-maintenance-panel")
const { backupApi } = await import("@/lib/backup-api")
const { savedAttempt } = await import("@/lib/backup-maintenance-attempt")
globalThis.FormData = window.FormData
after(() => window.close())

const source = {
  id: "bkj_" + "1".repeat(32), kind: "restore", status: "succeeded",
  restore: { ready: true, manifest: { driver: "sqlite" } },
}
const plan = { id: "local", templateSHA256: "a".repeat(64), driver: "sqlite", queueQuarantine: false }
const key = ["admin", "backup-maintenance-plans", "user"]
const submit = () => button("停止服务并覆盖恢复")
async function mount(t, initialAttempt = null) {
  window.sessionStorage.clear()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60000 } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const plans = t.mock.method(backupApi, "backupMaintenancePlans", async () => ({
    available: true, items: [plan],
  }))
  await act(async () => root.render(
    h(QueryClientProvider, { client }, h(BackupMaintenancePanel, { userId: "user", source, initialAttempt }))
  ))
  await act(async () => delay(20))
  if (!initialAttempt) {
    await click(button("覆盖恢复"))
    await input(document.querySelector("input[name=password]"), "test-only")
    await click(document.querySelector("[role=checkbox]"))
    assert.equal(submit().disabled, false)
  }
  return { client, plans, root }
}

test("a revised maintenance template with the same plan ID requires fresh confirmation", async (t) => {
  const { client } = await mount(t)
  await act(async () => {
    client.setQueryData(key, { available: true, items: [{ ...plan, templateSHA256: "b".repeat(64) }] })
    await delay(20)
  })
  assert.ok(!submit() || submit().disabled)
  assert.ok(!document.querySelector("input[name=password]")?.value)
})

test("an unsuccessful plan refresh cannot authorize maintenance from stale choices", async (t) => {
  const { client, plans } = await mount(t)
  plans.mock.mockImplementation(async () => { throw new Error("offline") })
  await act(async () => {
    await client.invalidateQueries({ queryKey: key })
    await delay(20)
  })
  assert.ok(!submit() || submit().disabled)
  assert.ok(button("刷新"))
})

test("a plan change while deriving the request ID prevents the maintenance POST", async (t) => {
  const create = t.mock.method(backupApi, "createBackupMaintenance", async () => ({}))
  t.mock.method(backupApi, "backupMaintenanceStatus", async () => ({}))
  const { client } = await mount(t)
  const pending = Promise.withResolvers()
  const digest = t.mock.method(crypto.subtle, "digest", () => pending.promise)
  await click(submit())
  assert.equal(digest.mock.callCount(), 1)
  await act(async () => {
    client.setQueryData(key, { available: true, items: [{ ...plan, queueQuarantine: true }] })
    pending.resolve(new ArrayBuffer(32))
    await delay(20)
  })
  assert.equal(create.mock.callCount(), 0)
  assert.equal(savedAttempt("user"), null)
})

test("maintenance plans reject missing quarantine flags and duplicate IDs", async (t) => {
  let result
  t.mock.method(globalThis, "fetch", () => Response.json(result))
  for (result of [
    { available: true, items: [{ ...plan, queueQuarantine: undefined }] },
    { available: true, items: [plan, plan] },
    { available: "true", items: [plan] },
    { available: true, items: [{ ...plan, templateSHA256: "" }] },
  ]) await assert.rejects(backupApi.backupMaintenancePlans(), { status: 0 })
  result = { available: true, items: [plan] }
  assert.deepEqual(await backupApi.backupMaintenancePlans(), result)
})

const attempt = {
  statusId: "2".repeat(32), requestId: "example-request-123", sourceJobId: source.id, planId: plan.id,
}
const complete = {
  version: 1, id: attempt.statusId, webJob: source.id, planId: plan.id, state: "succeeded",
  phase: "completed", createdAt: "2026-03-01T00:00:00Z", updatedAt: "2026-03-01T00:01:00Z",
}

test("an unrelated terminal status cannot release the recovery record or stop polling", async (t) => {
  let reply = { ...complete, webJob: "bkj_" + "3".repeat(32) }
  const fetch = t.mock.method(globalThis, "fetch", () => Response.json(reply))
  await mount(t, attempt)
  assert.ok(!button("关闭此记录"))
  assert.match(document.body.textContent, /状态连接已中断/)
  reply = complete
  await click(button("重新查询维护状态"))
  await act(async () => delay(20))
  assert.ok(button("关闭此记录"))
  assert.equal(fetch.mock.callCount(), 2)
})

test("malformed maintenance admission is reconciled only by GET with the original request", async (t) => {
  const calls = []
  const lookup = Promise.withResolvers()
  t.mock.method(globalThis, "fetch", (url, init) => {
    calls.push([url, init.method || "GET"])
    if (init.method === "POST") return Response.json({ ...complete, planId: "other" })
    return lookup.promise
  })
  await mount(t)
  await click(submit())
  for (let n = 0; n < 50 && calls.length < 2; n++) await act(async () => delay(10))
  const saved = savedAttempt("user")
  assert.ok(saved)
  const path = "/api/admin/backups/maintenance/requests"
  assert.deepEqual(calls, [[path, "POST"], [path + "/" + saved.statusId, "GET"]])
  assert.ok(!button("关闭此记录"))
  await act(async () => {
    lookup.resolve(Response.json({ ...complete, id: saved.statusId }))
    await delay(20)
  })
  assert.ok(button("关闭此记录"))
  await click(button("关闭此记录"))
  assert.equal(savedAttempt("user"), null)
  assert.equal(calls.length, 2)
})

test("maintenance status requires coherent identity, phase and time before releasing a request", async (t) => {
  let reply
  t.mock.method(globalThis, "fetch", () => Response.json(reply))
  for (const change of [
    { id: "0".repeat(32) }, { planId: "other" }, { version: 2 }, { state: "other" },
    { phase: "maintenance" }, { errorCode: "interrupted" }, { updatedAt: "invalid" },
    { createdAt: "2026-03-02T00:00:00Z" },
    { progress: { step: "completed", startedAt: "2026-02-28T00:00:00Z" } },
    { progress: { step: "unknown", startedAt: complete.createdAt } },
  ]) {
    reply = { ...complete, ...change }
    await assert.rejects(backupApi.backupMaintenanceStatus(attempt), { status: 0 })
  }
  for (reply of [
    { ...complete, state: "preparing", phase: "importing", progress: { step: "importing", startedAt: complete.createdAt } },
    { ...complete, state: "needsRecovery", phase: "interrupted", errorCode: "interrupted" },
    { ...complete, state: "failed", errorCode: "maintenance_failed" },
  ]) assert.deepEqual(await backupApi.backupMaintenanceStatus(attempt), reply)
})

test("a confirmed admission can finish without another status lookup", async (t) => {
  const calls = []
  t.mock.method(globalThis, "fetch", (url, init) => {
    calls.push(init.method || "GET")
    return Response.json({ ...complete, id: savedAttempt("user").statusId }, { status: 202 })
  })
  await mount(t)
  await click(submit())
  for (let n = 0; n < 50 && !button("关闭此记录"); n++) await act(async () => delay(10))
  assert.ok(button("关闭此记录"))
  assert.deepEqual(calls, ["POST"])
})

test("a delayed queued POST cannot replace the terminal status read by a remounted panel", async (t) => {
  const admission = Promise.withResolvers()
  const calls = []
  t.mock.method(globalThis, "fetch", (url, init) => {
    calls.push(init.method || "GET")
    if (init.method === "POST") return admission.promise
    return Response.json({ ...complete, id: savedAttempt("user").statusId })
  })
  const { client, root } = await mount(t)
  await click(submit())
  for (let n = 0; n < 50 && !calls.length; n++) await act(async () => delay(10))
  const pending = savedAttempt("user")
  assert.ok(pending)
  await act(async () => root.render(
    h(QueryClientProvider, { client }, h(BackupMaintenancePanel, {
      key: "returned", userId: "user", source, initialAttempt: pending,
    }))
  ))
  await act(async () => delay(20))
  assert.ok(button("关闭此记录"))
  await act(async () => {
    admission.resolve(Response.json({
      ...complete, id: pending.statusId, state: "queued", phase: "queued", updatedAt: complete.createdAt,
    }, { status: 202 }))
    await delay(20)
  })
  assert.deepEqual(calls, ["POST", "GET"])
  assert.ok(button("关闭此记录"))
  assert.match(document.body.textContent, /覆盖恢复完成，请重新登录/)
})
