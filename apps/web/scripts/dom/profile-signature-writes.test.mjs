import { test } from "node:test"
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
globalThis.HTMLTextAreaElement = window.HTMLTextAreaElement
globalThis.FormData = window.FormData
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")
const { startAuthSession } = await import("@/lib/auth-session")
const key = ["signature", "default", "box"]
const row = { id: "sig1", mailboxId: "", name: "Work", content: "Thanks", isDefault: false }
const old = { signature: { ...row, id: "prev", content: "Old", isDefault: true } }

async function setup(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  const request = Promise.withResolvers()
  t.after(async () => {
    await act(async () => root.unmount())
    request.resolve({ ...row, isDefault: true })
    client.clear()
    onlineManager.setOnline(true)
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      displayName: "Ada",
      email: "ada@example.org",
      permissions: ["mail.signatures.manage"],
    },
  }))
  const reads = t.mock.method(api, "signatures", async () => ({ items: [row] }))
  const writes = t.mock.method(api, "setDefaultSignature", () => request.promise)
  async function show(key) {
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(MemoryRouter, { key, initialEntries: ["/profile?tab=signatures"] }, h(ProfilePage))
        )
      )
    )
    for (let i = 0; i < 40 && !button("设为默认"); i++) await act(async () => delay(10))
    assert.ok(button("设为默认"))
  }
  await show("first")
  client.setQueryData(key, old)
  return { client, request, reads, writes, show, root }
}

test("changing the global default drops inactive compose results and cancels older lookups", async (t) => {
  const { client, request, reads } = await setup(t)
  const otherKey = ["signature", "default", "other"]
  const late = Promise.withResolvers()
  const lookup = client
    .fetchQuery({ queryKey: otherKey, queryFn: () => late.promise })
    .catch(() => undefined)
  await click(button("设为默认"))
  await act(async () => {
    request.resolve({ ...row, isDefault: true })
    await delay(10)
    late.resolve(old)
    await lookup
  })
  assert.equal(client.getQueryData(key), undefined)
  assert.equal(client.getQueryData(otherKey), undefined)
  assert.equal(reads.mock.callCount(), 2)
})

test("a lost signature receipt triggers a recheck, without offline replay or a second write on remount", async (t) => {
  const { client, request, reads, writes, show } = await setup(t)
  onlineManager.setOnline(false)
  await click(button("设为默认"))
  assert.equal(writes.mock.callCount(), 1)
  await show("again")
  assert.ok(button("设为默认").disabled)
  await act(async () => {
    onlineManager.setOnline(true)
    request.reject(new Error("lost response"))
    await delay(20)
  })
  assert.equal(writes.mock.callCount(), 1)
  assert.equal(reads.mock.callCount(), 2)
  assert.equal(client.getQueryData(key), undefined)
  assert.ok(!button("设为默认").disabled)
})

test("a previous session's late signature write cannot invalidate the next account", async (t) => {
  const { client, request, root } = await setup(t)
  await click(button("设为默认"))
  await act(async () => root.render(null))
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(key, { signature: null })
    request.resolve({ ...row, isDefault: true })
    await delay(10)
  })
  assert.equal(client.getQueryState(key)?.isInvalidated, false)
  assert.deepEqual(client.getQueryData(key), { signature: null })
})

const signatures = ["signatures"]

test("a signature moved to another mailbox cannot become default from its old row", async (t) => {
  const { client, writes } = await setup(t)
  await act(async () => {
    client.setQueryData(signatures, { items: [{ ...row, mailboxId: "box" }] })
    button("设为默认").click()
  })
  assert.equal(writes.mock.callCount(), 0)
})

test("a concurrent default change in the target scope cannot be silently displaced", async (t) => {
  const { client, writes } = await setup(t)
  await act(async () => {
    client.setQueryData(signatures, { items: [row, old.signature] })
    button("设为默认").click()
  })
  assert.equal(writes.mock.callCount(), 0)
})

test("an unrelated mailbox default and timestamp changes do not invalidate the selection", async (t) => {
  const { client, writes } = await setup(t)
  await act(async () => {
    client.setQueryData(signatures, {
      items: [
        { ...row, updatedAt: "2026-12-01T00:00:00Z" },
        { ...old.signature, mailboxId: "other" },
      ],
    })
    button("设为默认").click()
  })
  assert.equal(writes.mock.callCount(), 1)
  assert.equal(writes.mock.calls[0].arguments[0], row.id)
})

test("signature removal checks the current content again before dispatch", async (t) => {
  const drop = t.mock.method(api, "deleteSignature", async () => ({ ok: true }))
  const { client } = await setup(t)
  await click(document.querySelector('[aria-label="删除签名 Work"]'))
  await act(async () => {
    client.setQueryData(signatures, { items: [{ ...row, content: "Updated" }] })
    button("删除签名").click()
  })
  assert.equal(drop.mock.callCount(), 0)
  assert.ok(document.querySelector('[role="dialog"]'))
})

test("signature edits preserve the draft on a last-moment conflict", async (t) => {
  const edit = t.mock.method(api, "updateSignature", async () => row)
  const { client } = await setup(t)
  await click(document.querySelector('[aria-label="编辑签名 Work"]'))
  const name = () => document.querySelector('[role="dialog"] input[name=name]')
  await input(name(), "Draft")
  await act(async () => {
    client.setQueryData(signatures, { items: [{ ...row, name: "Changed" }] })
    button("保存修改").click()
  })
  assert.equal(edit.mock.callCount(), 0)
  assert.equal(name().value, "Draft")
})

test("a new signature cannot overlap a default change before pending renders", async (t) => {
  const create = t.mock.method(api, "createSignature", async () => row)
  const { writes } = await setup(t)
  await input(document.querySelector('input[name="name"]'), "Draft")
  document.querySelector('textarea[name="content"]').value = "Hello"
  await act(async () => {
    button("设为默认").click()
    button("创建签名").click()
  })
  assert.equal(writes.mock.callCount(), 1)
  assert.equal(create.mock.callCount(), 0)
  assert.equal(document.querySelector('input[name="name"]').value, "Draft")
})

test("a session switch between signature submit and dispatch prevents the API call", async (t) => {
  const { client, writes, root } = await setup(t)
  await act(async () => {
    button("设为默认").click()
    root.render(null)
    startAuthSession(client)
    client.setQueryData(signatures, { items: [row] })
  })
  assert.equal(writes.mock.callCount(), 0)
  assert.equal(client.getQueryState(signatures).isInvalidated, false)
})
