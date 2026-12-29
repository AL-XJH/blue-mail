import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
globalThis.FormData = window.FormData
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")
const { startAuthSession } = await import("@/lib/auth-session")
const { ApiError } = await import("@/lib/ui-errors")
const { useToasts } = await import("@/hooks/use-toast")
after(() => window.close())

const identity = ["linuxdo-identity"]
const tokens = ["api-tokens"]
const telegram = ["telegram-settings"]
const notices = () => document.querySelector("output").textContent
function Notices() {
  return h(
    "output",
    null,
    useToasts()
      .map((notice) => notice.title)
      .join(" ")
  )
}
async function setup(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "me", async () => ({
    user: {
      id: "user",
      role: "user",
      displayName: "Test",
      email: "user@example.org",
      permissions: [],
    },
  }))
  t.mock.method(api, "publicSettings", async () => ({}))
  const reads = t.mock.method(api, "linuxDoIdentity", async () => ({
    linked: true,
    username: "first",
  }))
  const receipt = Promise.withResolvers()
  const save = t.mock.method(api, "changePassword", () => receipt.promise)
  const unlink = t.mock.method(api, "unlinkLinuxDo", () => receipt.promise)
  const render = (active) =>
    act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(Notices),
          active && h(MemoryRouter, null, h(ProfilePage))
        )
      )
    )
  await render(true)
  for (let i = 0; i < 50 && !button("解除绑定"); i++) await act(async () => delay(10))
  assert.ok(button("解除绑定"))
  client.setQueryData(tokens, { items: [{ id: "previous" }] })
  client.setQueryData(telegram, { configured: true })
  window.sessionStorage.setItem("blue-mail:query-cache", "previous")
  async function replaceAccount() {
    await render(false)
    await act(async () => {
      startAuthSession(client)
      client.setQueryData(identity, { linked: true, username: "next" })
      window.sessionStorage.setItem("blue-mail:query-cache", "next")
    })
  }
  return { client, reads, receipt, save, replaceAccount, unlink }
}
async function submitPassword(confirm = "example-test-1") {
  const submit = button("更新密码")
  const { elements } = submit.form
  await input(elements.namedItem("currentPassword"), "example-test-0")
  await input(elements.namedItem("newPassword"), "example-test-1")
  await input(elements.namedItem("confirmPassword"), confirm)
  await click(submit)
}

test("a lost password receipt discards all possibly revoked credentials and only retries the read", async (t) => {
  const { client, reads, receipt, save } = await setup(t)
  reads.mock.mockImplementation(async () => ({ linked: false }))
  await submitPassword()
  await act(async () => {
    receipt.reject(new ApiError(0, "invalid receipt"))
    await delay(15)
  })
  assert.equal(save.mock.callCount(), 1)
  assert.equal(client.getQueryData(tokens), undefined)
  assert.equal(client.getQueryData(telegram), undefined)
  assert.deepEqual(client.getQueryData(identity), { linked: false })
  assert.equal(window.sessionStorage.getItem("blue-mail:query-cache"), null)
  assert.match(notices(), /无法确认/)
})

test("local validation and a definite password rejection keep existing credentials", async (t) => {
  const { client, reads, receipt, save } = await setup(t)
  await submitPassword("does-not-match")
  assert.equal(save.mock.callCount(), 0)
  await submitPassword()
  await act(async () => {
    receipt.reject(new ApiError(400, "rejected"))
    await delay(10)
  })
  assert.equal(save.mock.callCount(), 1)
  assert.equal(reads.mock.callCount(), 1)
  assert.equal(client.getQueryData(tokens).items[0].id, "previous")
  assert.equal(client.getQueryData(telegram).configured, true)
  assert.doesNotMatch(notices(), /无法确认/)
})

for (const failure of [false, true]) {
  test(
    "old password " + (failure ? "failure" : "success") + " cannot notify or reset another account",
    async (t) => {
      const { receipt, save, replaceAccount } = await setup(t)
      await submitPassword()
      assert.equal(save.mock.callCount(), 1)
      await replaceAccount()
      await act(async () => {
        if (failure) receipt.reject(new Error("lost"))
        else receipt.resolve({ ok: true })
        await delay(10)
      })
      assert.equal(notices(), "")
      assert.equal(window.sessionStorage.getItem("blue-mail:query-cache"), "next")
    }
  )
}

for (const failure of [false, true]) {
  test(
    "a late Linux.do unlink " + (failure ? "error" : "success") + " leaves the new session intact",
    async (t) => {
      const { client, receipt, unlink, replaceAccount } = await setup(t)
      const submit = button("解除绑定")
      await input(submit.form.elements.namedItem("currentPassword"), "example-test-0")
      await click(submit)
      assert.equal(unlink.mock.callCount(), 1)
      await replaceAccount()
      await act(async () => {
        if (failure) receipt.reject(new Error("offline"))
        else receipt.resolve({ ok: true, unlinked: true })
        await delay(10)
      })
      assert.deepEqual(client.getQueryData(identity), { linked: true, username: "next" })
      assert.equal(client.getQueryState(identity).isInvalidated, false)
      assert.equal(window.sessionStorage.getItem("blue-mail:query-cache"), "next")
      assert.equal(notices(), "")
    }
  )
}

test("a replaced Linux.do binding discards the previous confirmation and refuses stale submits", async (t) => {
  const { client, unlink } = await setup(t)
  const submit = button("解除绑定")
  await input(submit.form.elements.namedItem("currentPassword"), "example-test-0")
  await act(async () => {
    client.setQueryData(identity, { linked: true, username: "different" })
    submit.click()
    await delay(15)
  })
  assert.equal(unlink.mock.callCount(), 0)
  assert.equal(button("解除绑定").form.elements.namedItem("currentPassword").value, "")
})

test("a newer Linux.do link is rechecked after an older unlink returns", async (t) => {
  const { client, reads, receipt, unlink } = await setup(t)
  const submit = button("解除绑定")
  await input(submit.form.elements.namedItem("currentPassword"), "example-test-0")
  await click(submit)
  const next = { linked: true, username: "different" }
  reads.mock.mockImplementation(async () => next)
  await act(async () => {
    client.setQueryData(identity, next)
    receipt.resolve({ ok: true, unlinked: true })
    await delay(15)
  })
  assert.equal(unlink.mock.callCount(), 1)
  assert.equal(reads.mock.callCount(), 2)
  assert.deepEqual(client.getQueryData(identity), next)
})

test("password credentials cannot dispatch if the session changes immediately after submit", async (t) => {
  const { client, save } = await setup(t)
  const submit = button("更新密码")
  const { elements } = submit.form
  await input(elements.namedItem("currentPassword"), "example-test-0")
  for (const name of ["newPassword", "confirmPassword"])
    await input(elements.namedItem(name), "example-test-1")
  await act(async () => {
    submit.click()
    startAuthSession(client)
  })
  assert.equal(save.mock.callCount(), 0)
  assert.equal(notices(), "")
})

test("offline avatar removal is attempted once and never replayed after reconnect", async (t) => {
  const { onlineManager } = await import("@tanstack/react-query")
  const { client } = await setup(t)
  t.after(() => onlineManager.setOnline(true))
  const remove = t.mock.method(api, "deleteAvatar", async () => {
    throw new Error("offline")
  })
  await act(async () => {
    client.setQueryData(["me"], ({ user }) => ({ user: { ...user, avatarUrl: "/avatar" } }))
    await delay(30)
  })
  await click(button("移除头像"))
  onlineManager.setOnline(false)
  await click(button("移除"))
  assert.equal(remove.mock.callCount(), 1)
  assert.equal(client.isMutating(), 0)
  await act(async () => onlineManager.setOnline(true))
  assert.equal(remove.mock.callCount(), 1)
})
