import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
globalThis.FormData = window.FormData
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")

after(() => window.close())

async function setup(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    onlineManager.setOnline(true)
  })
  t.mock.method(api, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      email: "user@example.org",
      displayName: "User",
      permissions: ["mail.mailboxes.apply"],
      limits: {},
    },
  }))
  t.mock.method(api, "publicSettings", async () => ({}))
  t.mock.method(api, "mailboxApplyOptions", async () => ({
    enabled: true,
    domains: [{ id: "domain", name: "example.org" }],
  }))
  const request = t.mock.method(api, "applyMailbox", async () => {
    throw new Error("offline")
  })

  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MemoryRouter, { initialEntries: ["/profile?tab=mailboxes"] }, h(ProfilePage))
      )
    )
  )
  for (let i = 0; i < 100 && !button("申请邮箱"); i++) await act(async () => delay(10))
  assert.ok(button("申请邮箱"))
  await click(button("申请邮箱"))
  await input(document.querySelector("[role=dialog] input[name=localPart]"), "newbox")
  return { client, request }
}

test("an offline mailbox application fails immediately and is never replayed on reconnect", async (t) => {
  const { request } = await setup(t)
  onlineManager.setOnline(false)
  await click(button("申请"))
  for (let i = 0; i < 40 && request.mock.callCount() === 0; i++) await act(async () => delay(10))
  assert.equal(request.mock.callCount(), 1)
  assert.deepEqual(request.mock.calls[0].arguments[0], {
    domainId: "domain",
    localPart: "newbox",
    displayName: "",
  })
  onlineManager.setOnline(true)
  await act(async () => delay(30))
  assert.equal(request.mock.callCount(), 1)
})

test("a removed application domain requires a new selection and keeps the local part", async (t) => {
  const { client, request } = await setup(t)
  await act(async () => {
    client.setQueryData(["mailbox-apply-options"], {
      enabled: true, domains: [{ id: "other", name: "other.org" }],
    })
    await delay(25)
  })
  assert.ok(button("申请").disabled)
  assert.equal(document.querySelector("[role=dialog] input[name=localPart]").value, "newbox")
  assert.ok(document.querySelector('[role=dialog] [role=alert]'))
  await click(button("申请"))
  assert.equal(request.mock.callCount(), 0)
  await click(button("取消"))
  await click(button("申请邮箱"))
  assert.equal(button("申请").disabled, false)
  await input(document.querySelector("[role=dialog] input[name=localPart]"), "next")
  await click(button("申请"))
  assert.equal(request.mock.calls[0].arguments[0].domainId, "other")
})

test("a stale application cannot dispatch after a domain rename or account switch", async (t) => {
  const { client, request } = await setup(t)
  const { startAuthSession } = await import("@/lib/auth-session")
  await act(async () => {
    button("申请").click()
    client.setQueryData(["mailbox-apply-options"], {
      enabled: true, domains: [{ id: "domain", name: "changed.org" }],
    })
    await delay(20)
  })
  assert.equal(request.mock.callCount(), 0)
  await click(button("取消"))
  await click(button("申请邮箱"))
  await input(document.querySelector("[role=dialog] input[name=localPart]"), "second")
  await act(async () => {
    button("申请").click()
    startAuthSession(client)
  })
  assert.equal(request.mock.callCount(), 0)
})

test("a lost mailbox creation receipt refreshes options and quota without replaying the request", async (t) => {
  const { request } = await setup(t)
  const reads = api.mailboxApplyOptions.mock.callCount()
  const checks = api.me.mock.callCount()
  await click(button("申请"))
  await act(async () => delay(25))
  assert.equal(request.mock.callCount(), 1)
  assert.equal(api.mailboxApplyOptions.mock.callCount(), reads + 1)
  assert.equal(api.me.mock.callCount(), checks + 1)
  assert.equal(document.querySelector("[role=dialog] input[name=localPart]").value, "newbox")
})
