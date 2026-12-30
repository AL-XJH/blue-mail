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
globalThis.FormData = window.FormData
const { authApi } = await import("@/lib/auth-api")
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")
const { startAuthSession } = await import("@/lib/auth-session")
const key = ["contacts"]
const row = {
  id: "ctc1",
  name: "Ada",
  email: "ada@example.org",
  note: "old",
  createdAt: "2026-01-02T03:04:05Z",
}
const edit = () => document.querySelector('[aria-label="编辑联系人 ada@example.org"]')
const remove = () => document.querySelector('[aria-label="删除联系人 ada@example.org"]')
const name = () => document.querySelector("[role=dialog] input[name=name]")

async function until(check) {
  for (let i = 0; i < 100 && !check(); i++) await act(async () => delay(10))
  assert.ok(check())
}

async function setup(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  const request = Promise.withResolvers()
  t.after(async () => {
    await act(async () => root.unmount())
    request.resolve(row)
    client.clear()
    onlineManager.setOnline(true)
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      displayName: "Ada",
      email: "ada@example.org",
      permissions: ["mail.contacts.manage"],
    },
  }))
  const reads = t.mock.method(api, "contacts", async () => ({ items: [row] }))
  const saves = t.mock.method(api, "createContact", () => request.promise)
  const deletes = t.mock.method(api, "deleteContact", async () => ({ ok: true }))
  async function show(key) {
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(MemoryRouter, { key, initialEntries: ["/profile?tab=contacts"] }, h(ProfilePage))
        )
      )
    )
    await until(edit)
  }
  await show("first")
  return { client, request, reads, saves, deletes, show, root }
}

test("a changed contact keeps the draft and requires another review before saving", async (t) => {
  const { client, request, saves, reads } = await setup(t)
  await click(edit())
  await input(name(), "Draft")
  await act(async () => client.setQueryData(key, { items: [{ ...row, note: "new note" }] }))
  await until(() => button("已核对，继续编辑"))
  assert.equal(name().value, "Draft")
  assert.ok(document.querySelector("[role=alert]").textContent.includes("最新备注：new note"))
  assert.ok(button("保存修改").disabled)
  await click(button("保存修改"))
  assert.equal(saves.mock.callCount(), 0)
  await click(button("已核对，继续编辑"))
  assert.equal(name().value, "Draft")
  await click(button("保存修改"))
  assert.deepEqual(saves.mock.calls[0].arguments, [
    { name: "Draft", email: row.email, note: "new note" },
    row.id,
  ])
  await act(async () => request.resolve({ ...row, name: "Draft", note: "new note" }))
  await until(() => !name())
  assert.equal(client.getQueryData(key).items[0].name, "Draft")
  assert.equal(reads.mock.callCount(), 1)
})

test("a replaced contact cannot be deleted from the old confirmation", async (t) => {
  const { client, deletes } = await setup(t)
  await click(remove())
  await act(async () => client.setQueryData(key, { items: [{ ...row, id: "replacement" }] }))
  await until(() => button("删除联系人").disabled)
  await click(button("删除联系人"))
  assert.equal(deletes.mock.callCount(), 0)
  await click(button("取消"))
  await click(remove())
  await click(button("删除联系人"))
  await until(() => !remove())
  assert.deepEqual(deletes.mock.calls[0].arguments, ["replacement"])
  assert.deepEqual(client.getQueryData(key).items, [])
})

test("lost contact receipts trigger a single recheck without offline replay across remounts", async (t) => {
  const { request, saves, reads, show } = await setup(t)
  onlineManager.setOnline(false)
  await click(edit())
  await input(name(), "Draft")
  await click(button("保存修改"))
  assert.equal(saves.mock.callCount(), 1)
  await show("again")
  assert.ok(edit().disabled)
  assert.ok(remove().disabled)
  await act(async () => {
    onlineManager.setOnline(true)
    request.reject(new Error("missing receipt"))
  })
  await until(() => !edit().disabled)
  assert.equal(saves.mock.callCount(), 1)
  assert.equal(reads.mock.callCount(), 2)
})

test("a delayed contact failure cannot invalidate the next account's address book", async (t) => {
  const { client, request, root, saves } = await setup(t)
  await click(edit())
  await click(button("保存修改"))
  assert.equal(saves.mock.callCount(), 1)
  await act(async () => root.render(null))
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(key, { items: [] })
    request.reject(new Error("lost response"))
    await delay(10)
  })
  assert.equal(client.getQueryState(key).isInvalidated, false)
  assert.deepEqual(client.getQueryData(key).items, [])
})

test("a newly taken address cannot overwrite a contact before the next render", async (t) => {
  const { client, saves } = await setup(t)
  const addEmail = document.querySelector("input[name=email]")
  await input(addEmail, "new@example.org")
  await act(async () => {
    client.setQueryData(key, { items: [row, { ...row, id: "new", email: addEmail.value }] })
    button("保存联系人").click()
  })
  await until(() => client.isMutating() === 0)
  assert.equal(saves.mock.callCount(), 0)
  assert.equal(addEmail.value, "new@example.org")
})

test("after a lost receipt a changed note stays editable and an untouched name follows the server", async (t) => {
  const { request, saves, reads } = await setup(t)
  await click(edit())
  const note = document.querySelector("[role=dialog] textarea")
  await act(async () => {
    Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, "value").set.call(
      note,
      "draft note"
    )
    note.dispatchEvent(new Event("input", { bubbles: true }))
  })
  reads.mock.mockImplementation(async () => ({
    items: [{ ...row, name: "New name", note: "new note" }],
  }))
  await click(button("保存修改"))
  await act(async () => request.reject(new Error("lost receipt")))
  await until(() => button("已核对，继续编辑"))
  await click(button("已核对，继续编辑"))
  assert.equal(note.value, "draft note")
  assert.equal(name().value, "New name")
  assert.equal(saves.mock.callCount(), 1)
})

test("contact limits count Unicode code points and reject invalid drafts without truncation", async (t) => {
  const { saves, request } = await setup(t)
  const addName = document.querySelector("input[name=name]")
  const addEmail = document.querySelector("input[name=email]")
  const note = document.querySelector("textarea")
  const setNote = (value) =>
    act(async () => {
      Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, "value").set.call(
        note,
        value
      )
      note.dispatchEvent(new Event("input", { bubbles: true }))
    })
  const allowed = "🌟".repeat(120)
  await input(addName, allowed + "字")
  await input(addEmail, "a..b@example.org")
  await setNote("字".repeat(2001))
  assert.equal(addName.value, allowed + "字")
  assert.ok(button("保存联系人").disabled)
  assert.equal(document.querySelectorAll("[aria-invalid=true]").length, 3)
  await act(async () =>
    addName.form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }))
  )
  assert.equal(saves.mock.callCount(), 0)
  await input(addName, allowed)
  await setNote("a\u200bb")
  await input(addEmail, "second@example.org")
  assert.ok(button("保存联系人").disabled)
  await setNote(" A\n\t" + "好".repeat(1997))
  assert.equal(document.querySelectorAll("[aria-invalid=true]").length, 0)
  await click(button("保存联系人"))
  assert.equal(saves.mock.calls[0].arguments[0].name, allowed)
  await act(async () =>
    request.resolve({
      ...row,
      id: "two",
      email: "second@example.org",
      name: allowed,
      note: note.value.trim(),
    })
  )
  await until(() => !addName.value)
  assert.equal(note.value, "")
  assert.equal(addEmail.value, "")
})
