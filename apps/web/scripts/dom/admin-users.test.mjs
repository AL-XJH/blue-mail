import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { input, click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { default: UsersSection } = await import("@/components/admin-users")
const { api } = await import("@/lib/api")
const { adminApi } = await import("@/lib/admin-api")
const { startAuthSession } = await import("@/lib/auth-session")
after(() => window.close())

test("admin search reuses user and mailbox text until the directory changes", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "me", async () => ({
    user: { id: "viewer", role: "user", permissions: ["admin.users.view"] },
  }))
  let ids = 0
  let mailboxes = 0
  const history = Array.from({ length: 10000 }, (_, i) => ({
    get id() {
      if (i > 100) ids++
      return "user-" + i
    },
    email: "user-" + i + "@example.org",
    displayName: "Name " + i,
    role: "user",
    createdAt: "2026-01-01T00:00:00Z",
    get mailboxes() {
      if (i > 100) mailboxes++
      return ["inbox-" + i + "@example.org", "mail-" + i + "@example.org"]
    },
  }))
  const match = {
    ...history[0],
    limits: {
      maxMailboxes: 0,
      maxMailboxesPerDay: 0,
      maxAttachmentMb: 25,
      smtpDailyLimit: 0,
      smtpMinuteLimit: 0,
      imapMinuteLimit: 0,
      pop3MinuteLimit: 0,
    },
    displayName: "Unique Person",
    mailboxes: ["team@example.org", "Projects@example.org"],
  }
  const render = async (users) =>
    act(async () => root.render(h(QueryClientProvider, { client }, h(UsersSection, { users }))))
  await render([...history.slice(1), match])
  await act(async () => delay(15))
  t.mock.timers.enable({ apis: ["setTimeout"] })
  t.mock.method(window, "setTimeout", globalThis.setTimeout)
  t.mock.method(window, "clearTimeout", globalThis.clearTimeout)
  const search = document.querySelector('[aria-label="搜索用户、邮箱、显示名称或 ID"]')
  const tick = async () => act(async () => t.mock.timers.tick(300))
  ids = mailboxes = 0
  for (const term of ["p", "pr", "pro", "project"]) await input(search, term)
  const draftReads = ids
  await tick()
  assert.equal(document.querySelectorAll("tbody tr").length, 1)
  ids = mailboxes = 0
  const start = performance.now()
  for (const term of ["PROJECTS@", " unique person ", "user-0", "projects"]) {
    await input(search, term)
    await tick()
    assert.equal(document.querySelectorAll("tbody tr").length, 1)
    assert.ok(document.querySelector("tbody").textContent.includes(match.email))
  }
  t.diagnostic(
    JSON.stringify({ ms: Math.round(performance.now() - start), draftReads, ids, mailboxes })
  )
  assert.deepEqual({ draftReads, ids, mailboxes }, { draftReads: 0, ids: 0, mailboxes: 0 })
  await render([...history.slice(1), { ...match, mailboxes: [] }])
  assert.equal(document.querySelectorAll("tbody tr").length, 0)
  await input(search, "updated")
  await tick()
  await render([{ ...match, displayName: "Updated" }])
  await click(document.querySelector('[aria-label="查看用户详情：Updated"]'))
  assert.ok(document.querySelector("[role=dialog]").textContent.includes("Updated"))
})

const directory = ["admin", "users"]
const account = {
  id: "account",
  email: "reviewed@example.org",
  displayName: "Reviewed",
  role: "user",
  disabled: false,
  twoFactorEnabled: false,
  protected: false,
  permissionGroupIds: ["pg_regular_user"],
  createdAt: "2026-03-01T00:00:00Z",
}
const disable = () => document.querySelector('[aria-label="停用用户：reviewed@example.org"]')
async function manageUsers(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "me", async () => ({ user: { id: "viewer", role: "admin", permissions: [] } }))
  const receipt = Promise.withResolvers()
  const update = t.mock.method(adminApi, "updateUser", () => receipt.promise)
  const remove = t.mock.method(adminApi, "deleteUser", async () => ({ ok: true }))
  async function show(users, key = "list") {
    if (users) client.setQueryData(directory, { items: users })
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          users &&
            h(UsersSection, {
              key,
              users: client.getQueryData(directory).items,
            })
        )
      )
    )
  }
  await show([])
  for (let i = 0; i < 40 && !button("用户"); i++) await act(async () => delay(10))
  await show([account])
  assert.ok(disable())
  return { client, show, receipt, update, remove }
}

test("a pending status change survives remount and an uncertain response invalidates the directory once", async (t) => {
  const { client, show, receipt, update } = await manageUsers(t)
  await click(disable())
  await click(button("停用用户"))
  assert.equal(update.mock.callCount(), 1)
  await show([account], "returned")
  assert.ok(disable().disabled)
  await act(async () => {
    receipt.reject(new Error("lost receipt"))
    await delay(15)
  })
  assert.equal(client.getQueryState(directory).isInvalidated, true)
  assert.equal(update.mock.callCount(), 1)
})

test("status confirmation rechecks the account even before the new directory renders", async (t) => {
  const { client, update } = await manageUsers(t)
  await click(disable())
  client.setQueryData(directory, { items: [{ ...account, role: "admin" }] })
  await click(button("停用用户"))
  assert.equal(update.mock.callCount(), 0)
})

test("a late user update cannot invalidate the next administrator's directory", async (t) => {
  const { client, show, receipt, update } = await manageUsers(t)
  await click(disable())
  await click(button("停用用户"))
  assert.equal(update.mock.callCount(), 1)
  await show(null)
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(directory, { items: [] })
    receipt.resolve({ ...account, disabled: true })
    await delay(10)
  })
  assert.equal(client.getQueryState(directory).isInvalidated, false)
})

test("removing a user requires the same reviewed account and mailbox list", async (t) => {
  const { show, remove } = await manageUsers(t)
  const menu = document.querySelector('[aria-label="用户操作：reviewed@example.org"]')
  await act(async () =>
    menu.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
  await click(
    [...document.querySelectorAll('[role="menuitem"]')].find((el) => el.textContent === "删除用户")
  )
  await input(document.querySelector("[role=dialog] input[type=password]"), "test-only")
  assert.equal(button("删除用户").disabled, false)
  await show([{ ...account, mailboxes: ["added@example.org"] }])
  const confirm = button("删除用户")
  if (confirm) await click(confirm)
  assert.equal(remove.mock.callCount(), 0)
})

test("admin filters by exact permission group across pages without reading the full permission catalog", async (t) => {
  const catalog = t.mock.method(adminApi, "permissionGroups", async () => ({ items: [] }))
  const { show } = await manageUsers(t)
  const support = { id: "support", name: "Support" }
  const billing = { id: "billing", name: "Billing" }
  const users = Array.from({ length: 53 }, (_, i) => {
    const groups = i === 51 ? [support, billing] : i === 52 ? [billing] : [support]
    return {
      ...account,
      id: "user" + i,
      email: "member" + i + "@example.org",
      displayName: "Member " + i,
      permissionGroups: groups,
      permissionGroupIds: groups.map((g) => g.id),
    }
  })
  await show(users)
  await click(button("下一页"))
  const select = document.querySelector('[aria-label="筛选权限组"]')
  assert.ok(select)
  assert.equal(select.options.length, 3)
  assert.ok(select.textContent.includes("Billing"))
  await act(async () => {
    select.value = "billing"
    select.dispatchEvent(new Event("change", { bubbles: true }))
  })
  const rows = () => [...document.querySelectorAll("tbody tr")].map((row) => row.textContent)
  assert.equal(rows().length, 2)
  assert.match(rows()[0], /member51@example.org/)
  assert.match(rows()[1], /member52@example.org/)
  const search = document.querySelector('[aria-label="搜索用户、邮箱、显示名称或 ID"]')
  await input(search, "member51@")
  await act(async () => delay(330))
  assert.equal(rows().length, 1)
  await show(users.slice(0, 51))
  assert.equal(select.value, "billing")
  assert.equal(rows().length, 0)
  await click(button("清除筛选"))
  assert.equal(search.value, "")
  assert.equal(document.activeElement, search)
  assert.equal(rows().length, 50)
  assert.match(rows()[0], /member0@example.org/)
  await act(async () => delay(330))
  assert.equal(rows().length, 50)
  assert.equal(catalog.mock.callCount(), 0)
})

test("a confirmed status change cannot run in a replacement administrator session", async (t) => {
  const { client, update } = await manageUsers(t)
  await click(disable())
  await act(async () => {
    button("停用用户").click()
    startAuthSession(client)
  })
  assert.equal(update.mock.callCount(), 0)
})
