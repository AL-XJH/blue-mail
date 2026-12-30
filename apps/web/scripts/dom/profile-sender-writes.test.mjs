import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")
const { ApiError } = await import("@/lib/ui-errors")
const { startAuthSession } = await import("@/lib/auth-session")
const blocked = ["blocked-senders"]
const allowed = ["allowed-senders"]
const rule = {
  id: "b1",
  mailboxId: "",
  email: "alice@example.org",
  reason: "original",
  createdAt: "2026-11-01T00:00:00Z",
}
const email = (index = 0) => document.querySelectorAll('input[name="email"]')[index]
const remove = () => document.querySelector('[aria-label^="移除规则："]')

async function until(check) {
  for (let i = 0; i < 100 && !check(); i++) await act(async () => delay(10))
  assert.ok(check())
}

async function setup(t, initial = []) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  const request = Promise.withResolvers()
  t.after(async () => {
    await act(async () => root.unmount())
    request.resolve(rule)
    client.clear()
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "u",
      displayName: "Ada",
      email: "ada@example.org",
      role: "user",
      permissions: ["mail.blocked_senders.manage"],
    },
  }))
  const readBlocked = t.mock.method(api, "blockedSenders", async () => ({ items: initial }))
  const readAllowed = t.mock.method(api, "allowedSenders", async () => ({ items: [] }))
  const block = t.mock.method(api, "createBlockedSender", () => request.promise)
  const allow = t.mock.method(api, "createAllowedSender", () => request.promise)
  const drop = t.mock.method(api, "deleteBlockedSender", async () => ({ ok: true }))
  async function show(key) {
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(MemoryRouter, { key, initialEntries: ["/profile?tab=blocked"] }, h(ProfilePage))
        )
      )
    )
    await until(() => email() && client.isFetching() === 0)
  }
  await show("first")
  return { root, client, request, block, allow, drop, readBlocked, readAllowed, show }
}

test("a newly conflicting opposite rule requires review even before React renders it", async (t) => {
  const { client, block, readAllowed } = await setup(t)
  await input(email(), rule.email)
  readAllowed.mock.mockImplementation(async () => ({ items: [rule] }))
  await act(async () => {
    client.setQueryData(allowed, { items: [rule] })
    button("加入拦截").click()
  })
  assert.equal(block.mock.callCount(), 0)
  await until(() => button("加入拦截") && !button("加入拦截").disabled)
  assert.equal(email().value, rule.email)
  await click(button("加入拦截"))
  assert.match(document.querySelector("[role=dialog]").textContent, /original/)
})

test("same-ID sender upserts between review and dispatch invalidate a removal", async (t) => {
  const { client, drop, readBlocked } = await setup(t, [rule])
  // The query can finish before React commits the row containing its remove button.
  await until(remove)
  await click(remove())
  const changed = { ...rule, reason: "updated" }
  readBlocked.mock.mockImplementation(async () => ({ items: [changed] }))
  await act(async () => {
    client.setQueryData(blocked, { items: [changed] })
    button("移除规则").click()
  })
  assert.equal(drop.mock.callCount(), 0)
  await until(() => button("移除规则")?.disabled)
  await click(button("取消"))
  await click(remove())
  await click(button("移除规则"))
  await until(() => !remove())
  assert.deepEqual(drop.mock.calls[0].arguments, [rule.id])
})

test("submissions in both forms in one turn share the same write lock across remounts", async (t) => {
  const { client, block, allow, request, show } = await setup(t)
  await input(email(), rule.email)
  await input(email(1), rule.email)
  await act(async () => {
    button("加入拦截").click()
    button("加入白名单").click()
  })
  assert.equal(block.mock.callCount(), 1)
  assert.equal(allow.mock.callCount(), 0)
  await show("again")
  assert.ok(email(1).disabled)
  await act(async () => request.resolve(rule))
  await until(() => !email().disabled)
  assert.deepEqual(client.getQueryData(blocked).items, [rule])
})

test("a session switch after submit but before mutation dispatch cancels the old draft", async (t) => {
  const { root, client, block } = await setup(t)
  await input(email(), rule.email)
  await act(async () => {
    button("加入拦截").click()
    root.render(null)
    startAuthSession(client)
    client.setQueryData(blocked, { items: [] })
    client.setQueryData(allowed, { items: [] })
  })
  assert.equal(block.mock.callCount(), 0)
  assert.equal(client.getQueryState(blocked).isInvalidated, false)
})

test("an HTTP timeout on a move rechecks both lists once and leaves the draft intact", async (t) => {
  const { allow, readBlocked, readAllowed, request } = await setup(t, [rule])
  await input(email(1), rule.email)
  await click(button("加入白名单"))
  await click(button("确认保存"))
  await act(async () => request.reject(new ApiError(408, "timeout")))
  await until(() => !email(1).disabled)
  assert.equal(allow.mock.callCount(), 1)
  assert.equal(email(1).value, rule.email)
  assert.equal(readBlocked.mock.callCount(), 2)
  assert.equal(readAllowed.mock.callCount(), 2)
})

test("a successful move reconciles the reviewed opposite even if it was already removed elsewhere", async (t) => {
  const { client, request, readBlocked, readAllowed } = await setup(t, [rule])
  const reload = Promise.withResolvers()
  readBlocked.mock.mockImplementation(() => reload.promise)
  await input(email(1), rule.email)
  await click(button("加入白名单"))
  await click(button("确认保存"))
  const receipt = { ...rule, id: "a1", reason: "" }
  await act(async () => request.resolve(receipt))
  // Query dispatch can precede the React commit that disables the fields.
  await until(() => readBlocked.mock.callCount() === 2 && email().disabled)
  assert.ok(email().disabled)
  assert.equal(readAllowed.mock.callCount(), 1)
  await act(async () => reload.resolve({ items: [] }))
  await until(() => !email().disabled && !remove())
  assert.deepEqual(client.getQueryData(allowed).items, [receipt])
  assert.equal(email(1).value, "")
})
