import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { input, click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { onlineManager, QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query"

const { default: Groups } = await import("@/components/admin-permission-groups")
const { defaultPermissionLimits: limits } = await import("@/components/admin-config")
const { api } = await import("@/lib/api")
const { adminApi } = await import("@/lib/admin-api")
const { startAuthSession } = await import("@/lib/auth-session")
after(() => window.close())
const directory = ["admin", "permission-groups"]
const team = {
  id: "team",
  name: "Team",
  description: "Inbox",
  permissions: ["mail.access"],
  limits,
  userCount: 0,
  system: false,
}
const catalog = [{ key: "mail.access" }, { key: "admin.settings.update" }]
const menu = () => document.querySelector('[aria-label="更多操作"]')
async function choose(text) {
  await act(async () =>
    menu().dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
  await click(
    [...document.querySelectorAll('[role="menuitem"]')].find((el) => el.textContent === text)
  )
}
async function manage(t, user = { id: "viewer", role: "admin", permissions: [] }) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  const oldForm = globalThis.FormData
  globalThis.FormData = window.FormData
  t.after(async () => {
    onlineManager.setOnline(true)
    await act(async () => root.unmount())
    client.clear()
    globalThis.FormData = oldForm
  })
  t.mock.method(api, "me", async () => ({ user }))
  t.mock.method(adminApi, "defaultPermissionLimits", async () => limits)
  const receipt = Promise.withResolvers()
  const update = t.mock.method(adminApi, "updatePermissionGroup", () => receipt.promise)
  const remove = t.mock.method(adminApi, "deletePermissionGroup", async () => ({ ok: true }))
  const create = t.mock.method(adminApi, "createPermissionGroup", async () => team)
  const show = async (items, key = "list", props = {}) => {
    if (items) client.setQueryData(directory, { items, catalog })
    await act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          items &&
            h(Groups, {
              key,
              groups: client.getQueryData(directory).items,
              catalog,
              ...props,
            })
        )
      )
    )
  }
  await show([])
  for (let i = 0; i < 50 && !client.getQueryData(["me"]); i++) await act(async () => delay(10))
  await show([team])
  return { client, receipt, show, update, remove, create }
}

test("group edits recheck the reviewed grants even before a refresh renders", async (t) => {
  const { client, update, show } = await manage(t)
  await choose("编辑权限组")
  await input(document.querySelector('[name="name"]'), "Draft")
  const changed = [{ ...team, permissions: [] }]
  client.setQueryData(directory, { items: changed, catalog })
  await click(button("保存"))
  assert.equal(update.mock.callCount(), 0)
  await show(changed)
  assert.equal(button("保存").disabled, true)
  assert.equal(document.querySelector('[name="name"]').value, "Draft")
})

test("group deletion stops when membership changes while confirmation is open", async (t) => {
  const { client, remove } = await manage(t)
  await choose("删除权限组")
  client.setQueryData(directory, { items: [{ ...team, userCount: 1 }], catalog })
  await click(button("删除权限组"))
  assert.equal(remove.mock.callCount(), 0)
})

test("delegated admins can edit only their own custom groups and see only grantable permissions", async (t) => {
  const { client, update, show } = await manage(t, {
    id: "viewer",
    role: "user",
    permissionGroupIds: [team.id],
    permissions: ["mail.access", "admin.permission_groups.update"],
  })
  await show([
    { ...team, id: "other" },
    { ...team, system: true, id: "pg_regular_user" },
  ])
  assert.equal(menu(), null)
  await show([team])
  await choose("编辑权限组")
  assert.equal(document.querySelectorAll("[role=dialog] [role=checkbox]").length, 3)
  client.setQueryData(["me"], ({ user }) => ({ user: { ...user, permissionGroupIds: [] } }))
  await click(button("保存"))
  assert.equal(update.mock.callCount(), 0)
})

test("a lost group receipt rechecks the directory once without replay across remounts", async (t) => {
  const { client, receipt, update, show } = await manage(t)
  await choose("编辑权限组")
  await input(document.querySelector('[name="maxMailboxes"]'), "0")
  onlineManager.setOnline(false)
  await click(button("保存"))
  assert.equal(update.mock.callCount(), 1)
  assert.equal(update.mock.calls[0].arguments[1].limits.maxMailboxes, 0)
  await show([team], "returned")
  assert.ok(menu().disabled)
  await act(async () => {
    receipt.reject(new Error("lost"))
    onlineManager.setOnline(true)
    await delay(20)
  })
  assert.ok(client.getQueryState(directory).isInvalidated)
  assert.equal(update.mock.callCount(), 1)
})

test("late group failures leave the next account's directory alone", async (t) => {
  const { client, receipt, update, show } = await manage(t)
  await choose("编辑权限组")
  await click(button("保存"))
  assert.equal(update.mock.callCount(), 1)
  await show(null)
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(directory, { items: [] })
    receipt.reject(new Error("lost"))
    await delay(15)
  })
  assert.equal(client.getQueryState(directory).isInvalidated, false)
})

test("creating a group with no grants and server defaults closes the dialog", async (t) => {
  const { create } = await manage(t)
  await click(button("权限组"))
  await input(document.querySelector('[name="name"]'), "Empty")
  await act(async () => delay(15))
  await click(button("保存"))
  assert.deepEqual(create.mock.calls[0].arguments[0], {
    name: "Empty",
    description: "",
    limits,
    permissions: [],
  })
  assert.equal(document.querySelector("[role=dialog]"), null)
})

// Keep the route query active while the dialog writes and count actual HTTP reads.
function observeGroups(t, client, items) {
  const fetch = t.mock.method(globalThis, "fetch", async (path) => {
    assert.equal(path, "/api/admin/permission-groups")
    return Response.json({
      items,
      catalog: catalog.map(({ key }) => ({ key, label: key, description: "", category: "mail" })),
    })
  })
  const observer = new QueryObserver(client, {
    queryKey: directory,
    queryFn: ({ signal }) => adminApi.permissionGroups(signal),
  })
  t.after(observer.subscribe(() => {}))
  return fetch
}

for (const action of ["edit", "delete"]) {
  test("confirmed custom group " + action + " keeps the ordered directory without another count query", async (t) => {
    const { client, receipt, show } = await manage(t)
    const other = { ...team, id: "second", name: "Work" }
    await show([team, other])
    const updated = { ...team, description: "Changed" }
    const expected = action === "edit" ? [updated, other] : [other]
    const reads = observeGroups(t, client, expected)
    const before = client.getQueryState(directory)
    client.setQueryData(["admin", "users"], { items: [] })
    if (action === "edit") {
      await choose("编辑权限组")
      await input(document.querySelector('[name="description"]'), updated.description)
      await click(button("保存"))
      await act(async () => receipt.resolve(updated))
    } else {
      await choose("删除权限组")
      await click(button("删除权限组"))
    }
    await act(async () => delay(20))
    t.diagnostic(action + " directory GETs=" + reads.mock.callCount())
    assert.equal(reads.mock.callCount(), 0)
    assert.deepEqual(client.getQueryData(directory), { items: expected, catalog })
    assert.equal(client.getQueryState(directory).dataUpdatedAt, before.dataUpdatedAt)
    assert.ok(client.getQueryState(["admin", "users"]).isInvalidated)
    assert.equal(api.me.mock.callCount(), 2)
  })
}

for (const reason of ["rename", "concurrent refresh", "system group"]) {
  test("a " + reason + " requires a new permission group directory", async (t) => {
    const { client, receipt, show } = await manage(t)
    const group = { ...team, system: reason === "system group" }
    await show([group])
    const saved = { ...group, name: reason === "rename" ? "Renamed" : team.name }
    const current = { ...saved, userCount: 3 }
    const reads = observeGroups(t, client, [current])
    await choose("编辑权限组")
    await input(document.querySelector('[name="name"]'), saved.name)
    await click(button("保存"))
    if (reason === "concurrent refresh") client.setQueryData(directory, { items: [current], catalog })
    await act(async () => {
      receipt.resolve(saved)
      await delay(20)
    })
    assert.equal(reads.mock.callCount(), 1)
    assert.deepEqual(client.getQueryData(directory).items, [current])
  })
}
