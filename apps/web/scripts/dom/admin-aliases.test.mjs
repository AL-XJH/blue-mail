import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { input, click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query"

window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
HTMLElement.prototype.scrollIntoView = () => {}
globalThis.FormData = window.FormData
const { authApi } = await import("@/lib/auth-api")
const { adminApi } = await import("@/lib/admin-api")
const { AliasesSection } = await import("@/components/admin-aliases")
const { startAuthSession } = await import("@/lib/auth-session")
after(() => window.close())
const directory = ["admin", "aliases"]
const domain = { id: "domain", name: "example.org", status: "active" }
const alias = {
  id: "a",
  domainId: domain.id,
  source: "team@example.org",
  destination: "old@example.org",
  enabled: false,
}
const menu = () => document.querySelector("[data-row-actions=alias] button")
async function action(text) {
  await act(async () =>
    menu().dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
  await click(
    [...document.querySelectorAll("[role=menuitem]")].find((node) => node.textContent === text)
  )
}
async function waitFor(predicate) {
  for (let i = 0; i < 60 && !predicate(); i++) await act(async () => delay(10))
  assert.ok(predicate())
}
function List() {
  const request = useQuery({ queryKey: directory, queryFn: ({ signal }) => adminApi.aliases(signal) })
  const domains = useQuery({
    queryKey: ["admin", "domains"],
    queryFn: ({ signal }) => adminApi.domains(signal),
  })
  return h(AliasesSection, {
    aliases: request.data?.items ?? [],
    domains: domains.data?.items ?? [],
    request,
  })
}
async function setup(t, item = alias) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    onlineManager.setOnline(true)
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(authApi, "me", async () => ({ user: { id: "viewer", role: "admin", permissions: [] } }))
  t.mock.method(adminApi, "domains", async () => ({ items: [domain] }))
  const list = t.mock.method(adminApi, "aliases", async () => ({ items: [{ ...item }] }))
  const update = t.mock.method(adminApi, "updateAlias", async (_, patch) => ({ ...item, ...patch }))
  const create = t.mock.method(adminApi, "createAlias", async () => ({ ...item, enabled: true }))
  const remove = t.mock.method(adminApi, "deleteAlias", async () => ({ ok: true }))
  const show = (key) =>
    act(async () => root.render(h(QueryClientProvider, { client }, key && h(List, { key }))))
  await show("list")
  await waitFor(menu)
  return { client, show, list, update, create, remove }
}

test("a new destination on the server cannot be enabled from the old row", async (t) => {
  const { list, update } = await setup(t)
  list.mock.mockImplementation(async () => ({
    items: [{ ...alias, destination: "new@example.org" }],
  }))
  await action("启用")
  await waitFor(() => document.body.textContent.includes("new@example.org"))
  assert.equal(update.mock.callCount(), 0)
})

test("a confirmed toggle sends only the reviewed state and updates the list without another read", async (t) => {
  const { client, list, update } = await setup(t)
  await action("启用")
  await waitFor(() => client.getQueryData(directory).items[0].enabled)
  assert.deepEqual(update.mock.calls[0].arguments, [alias.id, { enabled: true }])
  assert.equal(list.mock.callCount(), 2)
})

test("a replaced alias cannot be deleted before React redraws the confirmation", async (t) => {
  const { client, remove } = await setup(t)
  await action("删除别名")
  client.setQueryData(directory, { items: [{ ...alias, source: "different@example.org" }] })
  await click(button("删除别名"))
  assert.equal(remove.mock.callCount(), 0)
})

test("creation cannot use an unavailable domain, even if it was selected earlier", async (t) => {
  const { client, create } = await setup(t)
  await click(button("添加别名"))
  await input(document.querySelector("[name=source]"), "team")
  await input(document.querySelector("[name=destination]"), alias.destination)
  assert.equal(button("创建").disabled, false)
  client.setQueryData(["admin", "domains"], { items: [] })
  await click(button("创建"))
  await waitFor(() => button("创建")?.disabled)
  assert.equal(create.mock.callCount(), 0)
  assert.equal(document.querySelector("[name=source]").value, "team")
})

test("lost disable receipts cause one reconciliation without replay across remounts", async (t) => {
  const { client, show, update, list } = await setup(t, { ...alias, enabled: true })
  const pending = Promise.withResolvers()
  update.mock.mockImplementation(() => pending.promise)
  onlineManager.setOnline(false)
  await action("停用")
  assert.equal(update.mock.callCount(), 1)
  await show("returned")
  assert.ok(menu().disabled)
  list.mock.mockImplementation(async () => ({ items: [alias] }))
  await act(async () => {
    onlineManager.setOnline(true)
    pending.reject(new Error("lost"))
    await delay(15)
  })
  await waitFor(() => !client.getQueryData(directory).items[0].enabled)
  assert.equal(update.mock.callCount(), 1)
  assert.equal(list.mock.callCount(), 2)
})

test("canceling alias list reads cannot let deletion proceed with the cached row", async (t) => {
  const { client, show, list, remove } = await setup(t)
  const pending = Promise.withResolvers()
  list.mock.mockImplementation(() => pending.promise)
  await action("删除别名")
  await click(button("删除别名"))
  assert.equal(list.mock.callCount(), 2)
  await show(null)
  await act(async () => client.cancelQueries({ queryKey: directory }))
  assert.equal(remove.mock.callCount(), 0)
  assert.equal(client.isMutating(), 1)
  await act(async () => pending.resolve({ items: [{ ...alias, destination: "new@example.org" }] }))
  await waitFor(() => client.isMutating() === 0)
  assert.equal(remove.mock.callCount(), 0)
})

test("switching accounts during the final review aborts the pending deletion", async (t) => {
  const { client, show, list, remove } = await setup(t)
  const pending = Promise.withResolvers()
  list.mock.mockImplementation(() => pending.promise)
  await action("删除别名")
  await click(button("删除别名"))
  assert.equal(list.mock.callCount(), 2)
  await show(null)
  assert.equal(remove.mock.callCount(), 0)
  assert.equal(client.isMutating(), 1)
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(directory, { items: [alias] })
    pending.resolve({ items: [alias] })
    await delay(15)
  })
  assert.equal(remove.mock.callCount(), 0)
  assert.equal(client.getQueryState(directory).isInvalidated, false)
})
