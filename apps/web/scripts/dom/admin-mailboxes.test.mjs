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
const { MailboxesSection } = await import("@/components/admin-mailboxes")
const { startAuthSession } = await import("@/lib/auth-session")
after(() => window.close())

const directory = ["admin", "mailboxes"]
const ownerKey = ["admin", "users"]
const oldOwner = { id: "old", email: "old@example.org", disabled: false }
const target = { id: "next", email: "next@example.org", disabled: false }
const mailbox = {
  id: "box",
  address: "box@example.org",
  userId: oldOwner.id,
  userEmail: oldOwner.email,
  status: "active",
  quotaMb: 100,
  displayName: "Inbox",
}
const domain = { id: "example", name: "example.org", status: "active" }
const menu = () => document.querySelector("[data-row-actions=mailbox] button")
const enter = (element) =>
  act(async () =>
    element.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
async function waitFor(predicate) {
  for (let i = 0; i < 60 && !predicate(); i++) await act(async () => delay(10))
  assert.ok(predicate())
}
async function action(text) {
  await enter(menu())
  await click(
    [...document.querySelectorAll("[role=menuitem]")].find((node) => node.textContent === text)
  )
}
const ownerSelect = () => document.querySelector("[role=dialog] [role=combobox]")
async function preview() {
  await action("编辑邮箱")
  await enter(ownerSelect())
  await click(
    [...document.querySelectorAll("[role=option]")].find(
      (node) => node.textContent === target.email
    )
  )
  await click(button("保存"))
  await waitFor(() => button("确认转移") && !button("确认转移").disabled)
  assert.ok(button("确认转移").closest("[role=dialog]").textContent.includes(target.email))
}
function List() {
  const request = useQuery({ queryKey: directory, queryFn: ({ signal }) => adminApi.mailboxes(signal) })
  return h(MailboxesSection, { mailboxes: request.data?.items ?? [], request })
}
async function setup(t, role = "admin") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    onlineManager.setOnline(true)
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(authApi, "me", async () => ({
    user: { id: "viewer", role, permissions: ["admin.mailboxes.update"] },
  }))
  const list = t.mock.method(adminApi, "mailboxes", async () => ({ items: [{ ...mailbox }] }))
  const users = t.mock.method(adminApi, "users", async () => ({ items: [oldOwner, target] }))
  t.mock.method(adminApi, "domains", async () => ({ items: [domain] }))
  const impact = t.mock.method(adminApi, "mailboxTransferImpact", async () => ({
    importedMessages: 1,
    externalAccounts: 2,
    scheduledSends: 3,
    activeShares: 0,
  }))
  const update = t.mock.method(adminApi, "updateMailbox", async (_, patch) => ({ ...mailbox, ...patch }))
  const create = t.mock.method(adminApi, "createMailbox", async () => mailbox)
  const remove = t.mock.method(adminApi, "deleteMailbox", async () => ({ ok: true }))
  const show = (key) =>
    act(async () => root.render(h(QueryClientProvider, { client }, key && h(List, { key }))))
  await show("list")
  await waitFor(menu)
  client.setQueryData(ownerKey, { items: [oldOwner, target] })
  client.setQueryData(["admin", "domains"], { items: [domain] })
  return { client, show, list, users, impact, update, create, remove }
}

test("transfer binds the preview to the chosen account and drops detached mail after confirmation", async (t) => {
  const { client, update, list } = await setup(t)
  client.setQueryData(["messages", mailbox.id], { items: [] })
  client.setQueryData(["scheduled-sends", mailbox.id], { items: [] })
  await preview()
  const reads = list.mock.callCount()
  await click(button("确认转移"))
  await waitFor(() => !document.querySelector("[role=dialog]"))
  assert.ok(list.mock.callCount() > reads)
  assert.equal(update.mock.callCount(), 1)
  assert.deepEqual(update.mock.calls[0].arguments, [mailbox.id, { userId: target.id }])
  assert.equal(client.getQueryData(["messages", mailbox.id]), undefined)
  assert.equal(client.getQueryData(["scheduled-sends", mailbox.id]), undefined)
})

test("a target disabled while reviewing the impact cannot receive a mailbox", async (t) => {
  const { client, update } = await setup(t)
  await preview()
  client.setQueryData(ownerKey, { items: [oldOwner, { ...target, disabled: true }] })
  await click(button("确认转移"))
  await act(async () => delay(20))
  assert.equal(update.mock.callCount(), 0)
})

test("a server-side owner change stops transfer even without a background refresh", async (t) => {
  const { list, update } = await setup(t)
  await preview()
  list.mock.mockImplementation(async () => ({ items: [{ ...mailbox, userId: "another" }] }))
  await click(button("确认转移"))
  await waitFor(() => !button("确认转移") && button("保存")?.disabled)
  assert.equal(update.mock.callCount(), 0)
})

test("deletion rechecks the original mailbox after reauthentication", async (t) => {
  const { list, remove } = await setup(t)
  await action("删除邮箱")
  await input(document.querySelector("input[type=password]"), "test-only")
  list.mock.mockImplementation(async () => ({ items: [] }))
  await click(button("删除邮箱"))
  await waitFor(() => !menu())
  assert.equal(remove.mock.callCount(), 0)
})

test("delegated editors cannot change owner and cannot round an unsafe quota", async (t) => {
  const { update, users, impact } = await setup(t, "user")
  await action("编辑邮箱")
  assert.equal(ownerSelect().disabled, true)
  assert.equal(users.mock.callCount(), 0)
  const quota = document.querySelector("[name=quotaMb]")
  await input(quota, "9007199254740993")
  await click(button("保存"))
  assert.equal(update.mock.callCount(), 0)
  await input(quota, "0")
  await click(button("保存"))
  assert.equal(impact.mock.callCount(), 0)
  assert.deepEqual(update.mock.calls[0].arguments, [mailbox.id, { quotaMb: 0 }])
})

test("an offline write is attempted once and cannot invalidate a new session after remount", async (t) => {
  const { client, show, update } = await setup(t)
  const receipt = Promise.withResolvers()
  update.mock.mockImplementation(() => receipt.promise)
  await action("编辑邮箱")
  await input(document.querySelector("[name=displayName]"), "Renamed")
  onlineManager.setOnline(false)
  await click(button("保存"))
  assert.equal(update.mock.callCount(), 1)
  await show("returned")
  assert.ok(menu().disabled)
  await show(null)
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(directory, { items: [] })
    onlineManager.setOnline(true)
    receipt.reject(new Error("lost"))
    await delay(15)
  })
  assert.equal(client.getQueryState(directory).isInvalidated, false)
  assert.equal(update.mock.callCount(), 1)
})

test("creation rechecks the selected domain before the directory redraws", async (t) => {
  const { client, create } = await setup(t)
  await click(button("添加邮箱"))
  await input(document.querySelector("[name=localPart]"), "new")
  await input(document.querySelector("[name=displayName]"), "New")
  const save =
    document.querySelector("[role=dialog] button[type=submit]") ??
    [...document.querySelectorAll("[role=dialog] button")].find(
      (node) => node.textContent === "添加邮箱"
    )
  assert.equal(save.disabled, false)
  client.setQueryData(["admin", "domains"], { items: [] })
  await click(save)
  assert.equal(create.mock.callCount(), 0)
})

test("a change to transfer losses requires a fresh review before any write", async (t) => {
  const { impact, update } = await setup(t)
  await preview()
  impact.mock.mockImplementation(async () => ({
    importedMessages: 1,
    externalAccounts: 2,
    scheduledSends: 4,
    activeShares: 0,
  }))
  await click(button("确认转移"))
  await waitFor(() => !button("确认转移") && button("保存") && !button("保存").disabled)
  assert.equal(impact.mock.callCount(), 2)
  assert.equal(update.mock.callCount(), 0)
})

test("an unrelated insertion before a reviewed mailbox does not block deletion", async (t) => {
  const { list, remove } = await setup(t)
  await action("删除邮箱")
  await input(document.querySelector("input[type=password]"), "test-only")
  list.mock.mockImplementation(async () => ({
    items: [{ ...mailbox, id: "a", address: "a@example.org" }, { ...mailbox }],
  }))
  await click(button("删除邮箱"))
  await waitFor(() => !document.querySelector("[role=dialog]"))
  assert.equal(remove.mock.callCount(), 1)
  assert.equal(remove.mock.calls[0].arguments[0], mailbox.id)
})

test("canceling mailbox list reads cannot bypass the fresh owner check during transfer", async (t) => {
  const { client, show, list, impact, update } = await setup(t)
  await preview()
  const directoryRead = Promise.withResolvers()
  const impactRead = Promise.withResolvers()
  list.mock.mockImplementation(() => directoryRead.promise)
  impact.mock.mockImplementation(() => impactRead.promise)
  await click(button("确认转移"))
  assert.equal(list.mock.callCount(), 2)
  assert.equal(impact.mock.callCount(), 2)
  await show(null)
  await act(async () => {
    await client.cancelQueries({ queryKey: directory })
    impactRead.resolve({ importedMessages: 1, externalAccounts: 2, scheduledSends: 3, activeShares: 0 })
  })
  assert.equal(update.mock.callCount(), 0)
  assert.equal(client.isMutating(), 1)
  await act(async () => directoryRead.resolve({ items: [{ ...mailbox, userId: "another" }] }))
  await waitFor(() => client.isMutating() === 0)
  assert.equal(update.mock.callCount(), 0)
})
