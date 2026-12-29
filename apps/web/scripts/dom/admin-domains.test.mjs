import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { input, click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query"

window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
globalThis.FormData = window.FormData
const { DomainsSection } = await import("@/components/admin-domains")
const { api } = await import("@/lib/api")
const { adminApi } = await import("@/lib/admin-api")
const { startAuthSession } = await import("@/lib/auth-session")
after(() => window.close())
const directory = ["admin", "domains"]
const domain = {
  id: "domain",
  name: "example.org",
  status: "active",
  dnsStatus: "unchecked",
  dkimSelector: "mail",
  createdAt: "2026-03-01T00:00:00Z",
}
async function waitFor(check) {
  for (let n = 0; n < 80 && !check(); n++) await act(async () => delay(10))
  assert.ok(check())
}
function List() {
  const request = useQuery({ queryKey: directory, queryFn: ({ signal }) => adminApi.domains(signal) })
  return h(DomainsSection, { domains: request.data?.items ?? [], request })
}
async function mount(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "me", async () => ({ user: { id: "viewer", role: "admin", permissions: [] } }))
  const list = t.mock.method(adminApi, "domains", async () => ({ items: [domain] }))
  const update = t.mock.method(adminApi, "updateDomain", async (_, patch) => ({ ...domain, ...patch }))
  const create = t.mock.method(adminApi, "createDomain", async (name) => ({
    ...domain,
    name,
    id: "new",
  }))
  const remove = t.mock.method(adminApi, "deleteDomain", async () => ({ ok: true }))
  const show = (key) =>
    act(async () => root.render(h(QueryClientProvider, { client }, key && h(List, { key }))))
  await show("list")
  await waitFor(() => button("删除"))
  return { client, list, show, update, create, remove }
}

async function prepareCreate() {
  await click(button("域名"))
  await input(document.querySelector('input[name="name"]'), "New.Example.org.")
  return button("创建")
}

test("domain creation cannot start in a different session", async (t) => {
  const { client, create } = await mount(t)
  const submit = await prepareCreate()
  await act(async () => {
    submit.click()
    assert.equal(client.isMutating(), 1)
    startAuthSession(client)
  })
  assert.equal(create.mock.callCount(), 0)
})

test("duplicate submit and remount share the pending domain creation", async (t) => {
  const { create, show } = await mount(t)
  const pending = Promise.withResolvers()
  create.mock.mockImplementation(() => pending.promise)
  const submit = await prepareCreate()
  await act(async () => {
    submit.click()
    submit.click()
  })
  assert.equal(create.mock.callCount(), 1)
  assert.equal(create.mock.calls[0].arguments[0], "new.example.org")
  await show("again")
  assert.equal(button("域名").disabled, true)
  await act(async () => pending.resolve({ ...domain, name: "new.example.org" }))
  await waitFor(() => !button("域名").disabled)
})

test("deletion independently checks the server even if the cached domain still matches", async (t) => {
  const { list, remove } = await mount(t)
  await click(button("删除"))
  list.mock.mockImplementation(async () => ({ items: [{ ...domain, status: "disabled" }] }))
  await click(button("删除域名"))
  await waitFor(() => button("启用"))
  assert.equal(remove.mock.callCount(), 0)
})

test("a local replacement while checking the domain prevents the pending update", async (t) => {
  const { client, list, update } = await mount(t)
  const pending = Promise.withResolvers()
  list.mock.mockImplementationOnce(() => pending.promise)
  await click(button("停用"))
  await click(button("停用域名"))
  await act(async () => {
    client.setQueryData(directory, { items: [] })
    pending.resolve({ items: [domain] })
    await delay(20)
  })
  assert.equal(update.mock.callCount(), 0)
})

test("switching accounts while verifying a domain cannot dispatch DELETE even for the same row", async (t) => {
  const { client, list, remove, show } = await mount(t)
  const pending = Promise.withResolvers()
  list.mock.mockImplementationOnce(() => pending.promise)
  await click(button("删除"))
  await click(button("删除域名"))
  assert.equal(list.mock.callCount(), 2)
  await show(null)
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(directory, { items: [domain] })
    pending.resolve({ items: [domain] })
    await delay(20)
  })
  assert.equal(remove.mock.callCount(), 0)
  assert.equal(client.getQueryState(directory).isInvalidated, false)
})

test("a confirmed disable runs once and does not overwrite DNS metadata", async (t) => {
  const { client, list, update } = await mount(t)
  await click(button("停用"))
  const submit = button("停用域名")
  await act(async () => {
    submit.click()
    submit.click()
  })
  await waitFor(() => !client.isMutating())
  assert.equal(update.mock.callCount(), 1)
  assert.equal(list.mock.callCount(), 2)
  assert.deepEqual(client.getQueryData(directory).items, [{ ...domain, status: "disabled" }])
})

const checked = { domain: domain.name, status: "ok", checks: { mx: { ok: true, message: "OK" } } }
async function dnsDialog(t, handler) {
  const state = await mount(t)
  t.mock.method(adminApi, "dnsRecords", async () => ({ items: [] }))
  const check = t.mock.method(adminApi, "checkDns", handler)
  await click(button("DNS"))
  await waitFor(() => button("检测"))
  return { ...state, check }
}

test("closing and reopening the DNS panel cannot start a competing check for the same domain", async (t) => {
  const pending = Promise.withResolvers()
  const { show, check, list } = await dnsDialog(t, () => pending.promise)
  const submit = button("检测")
  await act(async () => {
    submit.click()
    submit.click()
  })
  assert.equal(check.mock.callCount(), 1)
  await show("remount")
  await click(button("DNS"))
  assert.ok(button("检测中...")?.disabled)
  await act(async () => pending.resolve(checked))
  await waitFor(() => button("检测") && !button("检测").disabled)
  assert.equal(list.mock.callCount(), 2)
  assert.equal(check.mock.callCount(), 1)
})

test("an offline DNS check is never replayed after reconnect", async (t) => {
  t.after(() => onlineManager.setOnline(true))
  const { check, client } = await dnsDialog(t, async () => {
    throw new TypeError("offline")
  })
  onlineManager.setOnline(false)
  await click(button("检测"))
  assert.equal(check.mock.callCount(), 1)
  await act(async () => {
    onlineManager.setOnline(true)
    await client.resumePausedMutations()
    await delay(20)
  })
  assert.equal(check.mock.callCount(), 1)
})

test("an old DNS check cannot invalidate the next account's directory", async (t) => {
  const pending = Promise.withResolvers()
  const { client, show, check } = await dnsDialog(t, () => pending.promise)
  await click(button("检测"))
  assert.equal(check.mock.callCount(), 1)
  await show(null)
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(directory, { items: [] })
    pending.resolve(checked)
    await delay(15)
  })
  assert.equal(client.getQueryState(directory).isInvalidated, false)
})

test("a lost DNS result refreshes the saved verdict without another check", async (t) => {
  const { list, check } = await dnsDialog(t, async () => {
    throw new TypeError("lost")
  })
  list.mock.mockImplementation(async () => ({ items: [{ ...domain, dnsStatus: "unknown" }] }))
  await click(button("检测"))
  await waitFor(() => document.body.textContent.includes("DNS 检测未能判定"))
  assert.equal(list.mock.callCount(), 2)
  assert.equal(check.mock.callCount(), 1)
})

test("leaving a DNS dialog aborts an outstanding record read", async (t) => {
  const { show } = await mount(t)
  const response = Promise.withResolvers()
  const fetch = t.mock.method(globalThis, "fetch", () => response.promise)
  await click(button("DNS"))
  assert.equal(fetch.mock.callCount(), 1)
  const [path, init] = fetch.mock.calls[0].arguments
  assert.equal(path, "/api/admin/domains/domain/dns-records")
  await show(null)
  assert.ok(init.signal.aborted)
  await act(async () => response.resolve(Response.json({ items: [] })))
})
