import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"

HTMLElement.prototype.scrollIntoView = () => {}
const { DomainCollectionDialog } = await import("@/components/domain-collection-dialog")
const { startAuthSession } = await import("@/lib/auth-session")
after(() => window.close())
const targets = [
  { id: "target+a&b", address: "team@example.org" },
  { id: "other", address: "other@example.org" },
]
const settings = { enabled: true, targetMailboxId: targets[0].id }
async function waitFor(predicate) {
  for (let i = 0; i < 60 && !predicate(); i++) await act(async () => delay(10))
  assert.ok(predicate())
}
async function setup(
  t,
  handler,
  current = () => settings,
  loadTargets = () => Response.json({ items: targets })
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    onlineManager.setOnline(true)
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(globalThis, "fetch", async (path, init) => {
    const url = new URL(path, window.location.href)
    if (url.pathname === "/api/admin/domain-collection-targets") return loadTargets(init.signal)
    if (url.pathname === "/api/admin/domains/domain/collection" && !init.method)
      return Response.json(current())
    return handler(url, init)
  })
  const show = (key) =>
    act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          key && h(DomainCollectionDialog, { key, domainId: "domain", domainName: "example.org" })
        )
      )
    )
  await show("first")
  await click(button("统一收件"))
  await waitFor(() => button("保存"))
  if (document.getElementById("collection-enabled").getAttribute("aria-checked") === "true")
    await waitFor(() => document.getElementById("collection-target")?.disabled === false)
  return { client, show }
}
async function selectOther() {
  await act(async () =>
    document
      .getElementById("collection-target")
      .dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
  await click(
    [...document.querySelectorAll("[role=option]")].find(
      (node) => node.textContent === targets[1].address
    )
  )
}

test("diagnostics filter before pagination and stay bound to the saved mailbox while editing", async (t) => {
  const reads = []
  await setup(t, (url) => {
    const { targetMailboxId, status, limit } = Object.fromEntries(url.searchParams)
    reads.push({ targetMailboxId, status, limit })
    const failed = status === "failed"
    return Response.json({
      hasMore: failed,
      items: [
        {
          id: status,
          targetMailboxId,
          status: failed ? "failed" : "sending",
          attempts: 3,
          lastError: failed ? "mailbox_quota_exceeded" : "",
        },
      ],
    })
  })
  await waitFor(() => document.body.textContent.includes("目标邮箱容量不足"))
  assert.ok(document.body.textContent.includes("投递中"))
  assert.ok(document.body.textContent.includes("各显示最近 5 条"))
  await selectOther()
  assert.deepEqual(
    reads,
    ["failed", "pending"].map((status) => ({ targetMailboxId: targets[0].id, status, limit: "5" }))
  )
})

test("mismatched diagnostic results are not displayed and retry cannot submit the form", async (t) => {
  let wrong = true
  let writes = 0
  await setup(t, (url, init) => {
    if (init.method === "POST") writes++
    const items =
      wrong && url.searchParams.get("status") === "failed"
        ? [
            {
              id: "job",
              targetMailboxId: "other",
              status: "failed",
              attempts: 3,
              lastError: "mailbox_quota_exceeded",
            },
          ]
        : []
    return Response.json({ items, hasMore: false })
  })
  await waitFor(() => button("重试"))
  assert.ok(!document.body.textContent.includes("目标邮箱容量不足"))
  wrong = false
  await click(button("重试"))
  await waitFor(() => !button("重试"))
  assert.equal(writes, 0)
})

test("a task that finishes between the two reads only shows its terminal state", async (t) => {
  await setup(t, (url) =>
    Response.json({
      hasMore: false,
      items: [
        {
          id: "same",
          targetMailboxId: targets[0].id,
          attempts: 2,
          lastError: "",
          status: url.searchParams.get("status") === "failed" ? "failed" : "sending",
        },
      ],
    })
  )
  await waitFor(() => document.body.textContent.includes("投递失败"))
  assert.ok(!document.body.textContent.includes("投递中"))
})

const settingsKey = ["domain-collection", "domain"]
const emptyJobs = () => Response.json({ items: [], hasMore: false })
const replacement = { enabled: true, targetMailboxId: targets[1].id }
const disabled = { enabled: false, targetMailboxId: "" }

test("a concurrent change on the server stops a stale collection edit before POST", async (t) => {
  let current = settings
  let writes = 0
  const { client } = await setup(
    t,
    (_, init) => {
      if (init.method === "POST") writes++
      return emptyJobs()
    },
    () => current
  )
  await selectOther()
  current = disabled
  await click(button("保存"))
  await waitFor(
    () => document.body.textContent.includes("统一收件设置已变化") && button("保存")?.disabled
  )
  assert.equal(writes, 0)
  assert.deepEqual(client.getQueryData(settingsKey), disabled)
})

test("a target removed before the directory renders cannot be submitted", async (t) => {
  let writes = 0
  const { client } = await setup(t, (_, init) => {
    if (init.method === "POST") writes++
    return emptyJobs()
  })
  await selectOther()
  client.setQueryData(["domain-collection-targets"], { items: [targets[0]] })
  await click(button("保存"))
  await waitFor(() => document.body.textContent.includes("目标邮箱已变化"))
  assert.equal(writes, 0)
})

test("a mismatched collection receipt leaves the editor open and rechecks the saved target", async (t) => {
  let reads = 0
  const writes = []
  const { client } = await setup(
    t,
    (_, init) => {
      if (init.method !== "POST") return emptyJobs()
      writes.push(JSON.parse(init.body))
      return Response.json(disabled)
    },
    () => {
      reads++
      return settings
    }
  )
  await selectOther()
  await click(button("保存"))
  await waitFor(() => reads >= 3 && button("保存") && !button("保存").disabled)
  assert.deepEqual(writes, [replacement])
  assert.deepEqual(client.getQueryData(settingsKey), settings)
  assert.ok(document.querySelector("[role=alert]"))
})

test("a save is never replayed on reconnect or allowed to affect a later account", async (t) => {
  const response = Promise.withResolvers()
  let writes = 0
  const { client, show } = await setup(t, (_, init) => {
    if (init.method !== "POST") return emptyJobs()
    writes++
    return response.promise
  })
  await selectOther()
  onlineManager.setOnline(false)
  await click(button("保存"))
  await waitFor(() => writes === 1)
  onlineManager.setOnline(true)
  await show("second")
  await click(button("统一收件"))
  await waitFor(() => button("保存"))
  assert.equal(button("保存").disabled, true)
  await show(null)
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(settingsKey, disabled)
    response.resolve(Response.json(replacement))
    await delay(15)
  })
  assert.equal(writes, 1)
  assert.deepEqual(client.getQueryData(settingsKey), disabled)
  assert.equal(client.getQueryState(settingsKey).isInvalidated, false)
})

test("a confirmed disable clears the saved target", async (t) => {
  const writes = []
  const { client } = await setup(t, (_, init) => {
    if (init.method !== "POST") return emptyJobs()
    writes.push(JSON.parse(init.body))
    return Response.json(disabled)
  })
  await click(document.getElementById("collection-enabled"))
  await click(button("保存"))
  await waitFor(() => !document.querySelector("[role=dialog]"))
  assert.deepEqual(writes, [disabled])
  assert.deepEqual(client.getQueryData(settingsKey), disabled)
})

test("disabled collection avoids the target directory and retry only reloads the failed directory", async (t) => {
  const config = t.mock.fn(() => disabled)
  const load = t.mock.fn(() => Response.json({ items: targets }))
  await setup(t, emptyJobs, config, load)
  assert.equal(load.mock.callCount(), 0)
  load.mock.mockImplementationOnce(() => new Response(null, { status: 503 }))
  await click(document.getElementById("collection-enabled"))
  await waitFor(() => button("重试"))
  assert.ok(button("保存").disabled)
  await click(button("重试"))
  await waitFor(() => document.getElementById("collection-target")?.disabled === false)
  await selectOther()
  assert.equal(button("保存").disabled, false)
  assert.equal(config.mock.callCount(), 1)
  assert.equal(load.mock.callCount(), 2)
})

test("opening an enabled collection cannot reuse cached choices and closing cancels the directory request", async (t) => {
  const load = t.mock.fn(() => Response.json({ items: targets }))
  const { show } = await setup(t, emptyJobs, () => settings, load)
  const pending = Promise.withResolvers()
  load.mock.mockImplementation(() => pending.promise)
  await show("second")
  await click(button("统一收件"))
  await waitFor(() => load.mock.callCount() === 2)
  assert.ok(!button("保存") || button("保存").disabled)
  assert.ok(!document.body.textContent.includes(targets[0].address))
  await show(null)
  assert.ok(load.mock.calls[1].arguments[0].aborted)
  pending.resolve(Response.json({ items: targets }))
})
