import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query"

const { default: MailTemplatesPanel } = await import("@/components/admin-mail-templates")
const { adminApi } = await import("@/lib/admin-api")
const { startAuthSession, useAuthSession } = await import("@/lib/auth-session")
const key = ["admin", "mail-templates"]
const initial = {
  key: "welcome",
  name: "Welcome",
  subject: "Hi",
  bodyText: "Hello",
  bodyHtml: "<p>Hello</p>",
  revision: "one",
  customized: false,
  updatedAt: null,
}
const newer = {
  ...initial,
  revision: "two",
  subject: "Changed elsewhere",
  customized: true,
  updatedAt: "2026-01-02T00:00:00Z",
}
const subject = () => document.querySelector("input")
const settle = () => act(async () => delay(20))
after(() => window.close())

// Mirror the session boundary in AuthGuard, including unmounting pending mutations.
function Panel(props) {
  return h(TemplateQuery, { ...props, key: useAuthSession().generation })
}
function TemplateQuery({ canReset }) {
  const query = useQuery({ queryKey: key, queryFn: adminApi.mailTemplates })
  return h(MailTemplatesPanel, {
    templates: query.data?.items ?? [],
    loading: query.isLoading,
    error: query.isError,
    canUpdate: true,
    canReset,
  })
}
async function mount(t, handler) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  client.setQueryData(key, { items: [initial] })
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    onlineManager.setOnline(true)
  })
  const requests = []
  t.mock.method(globalThis, "fetch", async (path, init) => {
    requests.push({ path, body: init.body && JSON.parse(init.body) })
    return handler(path, init)
  })
  const show = (instance, canReset = true) =>
    act(async () =>
      root.render(h(QueryClientProvider, { client }, h(Panel, { key: instance, canReset })))
    )
  await show("first")
  return { client, requests, show }
}

test("template conflicts preserve the draft without silently adopting the refreshed revision", async (t) => {
  const { requests } = await mount(t, (_path, init) =>
    init.body
      ? Response.json({ error: "conflict" }, { status: 409 })
      : Response.json({ items: [newer] })
  )
  await input(subject(), "My draft")
  await click(button("保存模板"))
  await settle()
  assert.equal(requests[0].body.revision, initial.revision)
  assert.equal(requests.length, 2)
  assert.equal(subject().value, "My draft")
  assert.ok(button("保存模板").disabled)
  await click(button("载入最新模板"))
  await click(button("放弃修改"))
  assert.equal(subject().value, newer.subject)
  assert.equal(button("保存模板").disabled, false)
})

test("reset is bound to the version and permission reviewed in the confirmation dialog", async (t) => {
  const { client, requests, show } = await mount(t, () =>
    Response.json({ ...initial, revision: "three", updatedAt: newer.updatedAt })
  )
  await click(button("恢复默认"))
  const confirm = () => document.querySelector("[role=dialog] button[type=submit]")
  const old = confirm()
  await act(async () => {
    client.setQueryData(key, { items: [newer] })
    old.click()
    await delay(20)
  })
  assert.equal(requests.length, 0)
  if (confirm()) await click(button("取消"))
  await click(button("恢复默认"))
  await show("first", false)
  assert.ok(!confirm() || confirm().disabled)
  await show("first")
  await click(button("恢复默认"))
  await click(confirm())
  await settle()
  assert.equal(requests.length, 1)
  assert.equal(requests[0].path, "/api/admin/mail-templates/welcome/reset")
  assert.deepEqual(requests[0].body, { revision: newer.revision })
  assert.equal(subject().value, initial.subject)
})

test("an offline save is never queued, locks remounts and cannot overwrite a newer cache", async (t) => {
  const write = Promise.withResolvers()
  const { client, requests, show } = await mount(t, (_path, init) =>
    init.body ? write.promise : Response.json({ items: [newer] })
  )
  await input(subject(), "draft")
  onlineManager.setOnline(false)
  await act(async () => {
    button("保存模板").click()
    button("保存模板").click()
  })
  assert.equal(requests.length, 1)
  assert.equal(requests[0].body.subject, "draft")
  await show("again")
  assert.ok(subject().disabled)
  await act(async () => {
    onlineManager.setOnline(true)
    client.setQueryData(key, { items: [newer] })
    write.resolve(Response.json({ ...newer, subject: "draft", revision: "intermediate" }))
    await delay(20)
  })
  assert.equal(requests.filter((r) => r.body).length, 1)
  assert.equal(client.getQueryData(key).items[0].revision, newer.revision)
  assert.equal(subject().value, newer.subject)
})

test("an unconfirmed template write keeps the draft and retries only the read", async (t) => {
  const { requests } = await mount(t, (_path, init) =>
    init.body ? new Response(null, { status: 204 }) : Response.json({ items: [initial] })
  )
  await input(subject(), "Unsaved")
  await click(button("保存模板"))
  await settle()
  assert.equal(requests.length, 2)
  assert.equal(requests.filter((r) => r.body).length, 1)
  assert.equal(subject().value, "Unsaved")
  assert.equal(button("保存模板").disabled, false)
})

for (const operation of ["save", "reset"]) {
  test(`template ${operation} cannot be dispatched into a replacement session with the same revision`, async (t) => {
    const { client, requests } = await mount(t, () => Response.json({ items: [initial] }))
    await input(subject(), "Previous administrator's draft")
    if (operation === "reset") await click(button("恢复默认"))
    const submit = operation === "reset"
      ? document.querySelector("[role=dialog] button[type=submit]")
      : button("保存模板")
    await act(async () => {
      submit.click()
      startAuthSession(client)
      client.setQueryData(key, { items: [initial] })
    })
    await settle()
    assert.equal(requests.filter((r) => r.body).length, 0)
    assert.equal(subject().value, initial.subject)
    assert.equal(document.querySelector("[role=dialog]"), null)
  })
}

test("template save rechecks the revision after the click and keeps the conflicting draft", async (t) => {
  const { client, requests } = await mount(t, () => Response.json({ items: [newer] }))
  await input(subject(), "Keep this draft")
  await act(async () => {
    button("保存模板").click()
    client.setQueryData(key, { items: [newer] })
  })
  await settle()
  assert.equal(requests.length, 0)
  assert.equal(subject().value, "Keep this draft")
  assert.ok(button("保存模板").disabled)
})
