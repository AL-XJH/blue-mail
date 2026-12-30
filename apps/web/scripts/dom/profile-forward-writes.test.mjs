import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
globalThis.Option = window.Option
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")
const { startAuthSession } = await import("@/lib/auth-session")
const { useToasts } = await import("@/hooks/use-toast")
after(() => window.close())
const key = ["forward-addresses"]
const row = {
  id: "addr",
  email: "first@example.org",
  verified: false,
  createdAt: "2026-04-02T00:00:00Z",
}
const verified = { ...row, verified: true, verifiedAt: "2026-04-02T00:01:00Z" }
const target = () => document.querySelector('[aria-label="目标邮箱"]')
const remove = () => document.querySelector('[aria-label="移除转发邮箱"]')
async function waitFor(check) {
  for (let i = 0; i < 60 && !check(); i++) await act(async () => delay(10))
  assert.ok(check())
}
function Notices() {
  return h(
    "output",
    null,
    useToasts()
      .map((notice) => notice.title)
      .join(" ")
  )
}
async function setup(t, initial = [row]) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    onlineManager.setOnline(true)
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      displayName: "Ada",
      email: "ada@example.org",
      permissions: ["mail.rules.manage", "mail.access", "mail.messages.send", "mail.messages.read"],
    },
  }))
  t.mock.method(api, "myOwnedMailboxes", async () => ({ items: [] }))
  t.mock.method(api, "rules", async () => ({ items: [] }))
  t.mock.method(api, "telegramSettings", async () => ({ available: false }))
  const reads = t.mock.method(api, "forwardAddresses", async () => ({ items: initial }))
  const receipt = Promise.withResolvers()
  const send = t.mock.method(api, "requestForwardAddressVerification", () => receipt.promise)
  const deletion = t.mock.method(api, "deleteForwardAddress", async () => ({ ok: true }))
  const verify = t.mock.method(api, "verifyForwardAddress", () => receipt.promise)
  async function show(key) {
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(Notices),
          key && h(MemoryRouter, { key, initialEntries: ["/profile?tab=rules"] }, h(ProfilePage))
        )
      )
    )
    if (key) await waitFor(() => target() && remove())
  }
  await show("first")
  return { client, reads, show, receipt, send, deletion, verify }
}

test("offline forwarding requests are attempted once and stay locked across remount through reconciliation", async (t) => {
  const { client, reads, show, receipt, send } = await setup(t)
  const refresh = Promise.withResolvers()
  await input(target(), row.email)
  onlineManager.setOnline(false)
  await click(button("发送验证码"))
  assert.equal(send.mock.callCount(), 1)
  await show("again")
  assert.equal(remove().disabled, true)
  reads.mock.mockImplementation(() => refresh.promise)
  await act(async () => {
    onlineManager.setOnline(true)
    receipt.resolve(verified)
    await delay(15)
  })
  assert.equal(reads.mock.callCount(), 2)
  assert.equal(remove().disabled, true)
  assert.deepEqual(client.getQueryData(key).items, [verified])
  await act(async () => refresh.resolve({ items: [verified] }))
  await waitFor(() => !remove().disabled)
  assert.equal(send.mock.callCount(), 1)
})

test("verified address replaces a pending challenge even if a stale read finishes and refresh fails", async (t) => {
  const { client, reads, receipt, verify } = await setup(t)
  await input(document.querySelector('[aria-label="转发邮箱验证码"]'), "000000")
  await click(button("验证"))
  const late = Promise.withResolvers()
  reads.mock.mockImplementationOnce(() => late.promise)
  const oldRead = client.refetchQueries({ queryKey: key })
  reads.mock.mockImplementation(async () => {
    throw new Error("refresh failed")
  })
  await act(async () => {
    receipt.resolve(verified)
    await delay(15)
    late.resolve({ items: [row] })
    await oldRead
  })
  assert.deepEqual(client.getQueryData(key).items, [verified])
  assert.deepEqual(verify.mock.calls[0].arguments, [row.id, "000000", row.email])
  await waitFor(() => button("重试"))
  assert.equal(button("验证"), undefined)
  assert.ok(button("重试"))
  reads.mock.mockImplementation(async () => ({ items: [verified] }))
  await click(button("重试"))
  await waitFor(() => !remove().disabled)
  assert.equal(verify.mock.callCount(), 1)
})

test("a confirmed removal survives a failed list refresh and cannot return from a snapshot", async (t) => {
  const { client, reads } = await setup(t, [verified])
  reads.mock.mockImplementation(async () => {
    throw new Error("refresh failed")
  })
  window.sessionStorage.setItem("blue-mail:query-cache", "old")
  await click(remove())
  await click(button("移除"))
  await waitFor(() => reads.mock.callCount() === 2 && !remove() && button("重试"))
  assert.deepEqual(client.getQueryData(key).items, [])
  assert.equal(window.sessionStorage.getItem("blue-mail:query-cache"), null)
  assert.equal(remove(), null)
})

test("a lost removal response reloads the directory without replaying the action", async (t) => {
  const { client, reads, deletion } = await setup(t, [verified])
  deletion.mock.mockImplementation(async () => {
    throw new Error("lost")
  })
  reads.mock.mockImplementation(async () => ({ items: [] }))
  await click(remove())
  await click(button("移除"))
  await waitFor(() => !client.isMutating())
  assert.equal(reads.mock.callCount(), 2)
  assert.equal(deletion.mock.callCount(), 1)
  assert.deepEqual(client.getQueryData(key).items, [])
})

for (const failed of [true, false]) {
  test(
    "a late forwarding " + (failed ? "error" : "success") + " cannot affect the next account",
    async (t) => {
      const { client, show, receipt, send } = await setup(t)
      await input(target(), row.email)
      await click(button("发送验证码"))
      assert.equal(send.mock.callCount(), 1)
      await show(null)
      await act(async () => {
        startAuthSession(client)
        client.setQueryData(key, { items: [] })
        if (failed) receipt.reject(new Error("late failure"))
        else receipt.resolve(verified)
        await delay(10)
      })
      assert.equal(document.querySelector("output").textContent, "")
      assert.equal(client.getQueryState(key).isInvalidated, false)
      assert.deepEqual(client.getQueryData(key).items, [])
    }
  )
}

const replacement = { ...row, createdAt: "2026-04-03T00:00:00Z", expiresAt: "2026-04-03T00:10:00Z" }

test("a resend between submit and dispatch cannot spend an attempt on a newer challenge", async (t) => {
  const { client, verify } = await setup(t)
  await input(document.querySelector('[aria-label="转发邮箱验证码"]'), "000000")
  await act(async () => {
    button("验证").click()
    client.setQueryData(key, { items: [{ ...row, expiresAt: replacement.expiresAt }] })
  })
  assert.equal(verify.mock.callCount(), 0)
})

test("removal is canceled if the same address was recreated after confirmation", async (t) => {
  const { client, deletion } = await setup(t, [verified])
  await click(remove())
  await act(async () => {
    button("移除").click()
    client.setQueryData(key, { items: [replacement] })
  })
  assert.equal(deletion.mock.callCount(), 0)
  assert.deepEqual(client.getQueryData(key).items, [replacement])
})

test("a delayed verification cannot replace a recreated challenge when reconciliation fails", async (t) => {
  const { client, reads, receipt, verify } = await setup(t)
  await input(document.querySelector('[aria-label="转发邮箱验证码"]'), "000000")
  await click(button("验证"))
  assert.equal(verify.mock.callCount(), 1)
  reads.mock.mockImplementation(async () => {
    throw new Error("refresh failed")
  })
  await act(async () => {
    client.setQueryData(key, { items: [replacement] })
    receipt.resolve(verified)
  })
  await waitFor(() => button("重试"))
  assert.deepEqual(client.getQueryData(key).items, [replacement])
  assert.ok(button("验证").disabled)
  assert.equal(reads.mock.callCount(), 2)
})

test("a confirmed delete must not erase a subsequent registration with the same ID", async (t) => {
  const { client, reads, deletion, receipt } = await setup(t, [verified])
  deletion.mock.mockImplementation(() => receipt.promise)
  await click(remove())
  await click(button("移除"))
  assert.equal(deletion.mock.callCount(), 1)
  reads.mock.mockImplementation(async () => {
    throw new Error("refresh failed")
  })
  await act(async () => {
    client.setQueryData(key, { items: [replacement] })
    receipt.resolve({ ok: true })
  })
  await waitFor(() => button("重试"))
  assert.deepEqual(client.getQueryData(key).items, [replacement])
})

test("a queued verification request never runs in the next session", async (t) => {
  const { client, send } = await setup(t)
  await input(target(), row.email)
  await act(async () => {
    button("发送验证码").click()
    startAuthSession(client)
    client.setQueryData(key, { items: [row] })
  })
  assert.equal(send.mock.callCount(), 0)
})
