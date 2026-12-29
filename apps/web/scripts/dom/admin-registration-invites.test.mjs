import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { default: RegistrationInvitesPanel } =
  await import("@/components/admin-registration-invites")
const { clientPageSize } = await import("@/components/admin-config")
const makeRow = (id) => ({
  id: String(id),
  code: "TEST-" + id,
  maxUses: 2,
  usedCount: 0,
  remainingUses: 2,
  permissionGroupIds: [],
  permissionGroups: [],
  createdAt: "2026-01-02T00:00:00Z",
  revision: "version-" + id,
})
after(() => window.close())
async function mount(t, handler) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(globalThis, "fetch", (path, init) =>
    handler(new URL(path, window.location.href), init)
  )
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(RegistrationInvitesPanel)))
  )
  await settle()
  return client
}
async function settle() {
  await act(async () => delay(20))
}
const visibleCodes = () =>
  [...document.querySelectorAll("tbody tr")].map((row) => row.cells[0].textContent)

test("invite pagination keeps its boundary through inserts, deletion and retry", async (t) => {
  const rows = Array.from({ length: clientPageSize + 2 }, (_, i) => makeRow(1000 - i))
  const expected = rows.slice(clientPageSize).map((row) => row.code)
  const requests = []
  let fail = false
  await mount(t, (url) => {
    const query = url.searchParams
    const cursor = query.get("cursor")
    const limit = Number(query.get("limit"))
    requests.push(cursor)
    if (fail) return new Response(null, { status: 503 })
    const from = cursor
      ? rows.findIndex((row) => Number(row.id) < Number(cursor))
      : Number(query.get("offset"))
    const items = rows.slice(from, from + limit)
    const hasMore = from + limit < rows.length
    return Response.json({ items, hasMore, nextCursor: hasMore ? items.at(-1).id : undefined })
  })
  assert.equal(visibleCodes().length, clientPageSize)
  const boundary = rows[clientPageSize - 1].id
  rows.splice(clientPageSize - 1, 1)
  rows.unshift(makeRow(1002), makeRow(1001))
  fail = true
  await click(button("下一页"))
  await settle()
  assert.ok(button("重试"))
  fail = false
  await click(button("重试"))
  await settle()
  assert.deepEqual(visibleCodes(), expected)
  assert.deepEqual(requests.slice(-2), [boundary, boundary])
  await click(button("上一页"))
  await settle()
  assert.equal(visibleCodes().length, clientPageSize)
})

test("creating an invite from history reloads the first page without rereading the abandoned page", async (t) => {
  const rows = Array.from({ length: clientPageSize + 2 }, (_, i) => makeRow(1000 - i))
  const reads = []
  let nextId = 1001
  const client = await mount(t, (url, init) => {
    if (url.pathname === "/api/admin/permission-groups")
      return Response.json({ items: [], catalog: [] })
    assert.equal(url.pathname, "/api/admin/registration-invites")
    if (init.method === "POST") {
      const created = makeRow(nextId++)
      rows.unshift(created)
      return Response.json(created, { status: 201 })
    }
    const cursor = url.searchParams.get("cursor") || ""
    reads.push(cursor)
    const from = cursor ? rows.findIndex((row) => Number(row.id) < Number(cursor)) : 0
    const items = rows.slice(from, from + clientPageSize)
    const hasMore = from + items.length < rows.length
    return Response.json({ items, hasMore, nextCursor: hasMore ? items.at(-1).id : undefined })
  })
  async function createInvite() {
    await click(button("创建邀请码"))
    await input(document.getElementById("registrationInviteMaxUses"), "2")
    await click(button("创建"))
    await settle()
  }
  const oldBoundary = rows[clientPageSize - 1].id
  await click(button("下一页"))
  await settle()
  assert.deepEqual(reads, ["", oldBoundary])
  const start = reads.length
  await createInvite()
  assert.equal(visibleCodes()[0], "TEST-1001")
  const afterCreate = reads.slice(start)
  t.diagnostic("invite list GETs after creating from history=" + afterCreate.length)
  assert.deepEqual(afterCreate, [""])
  assert.equal(
    client.getQueryState(["admin", "registration-invites", oldBoundary]).isInvalidated,
    true
  )
  await createInvite()
  assert.equal(visibleCodes()[0], "TEST-1002")
  assert.deepEqual(reads.slice(start), ["", ""])
  const newBoundary = rows[clientPageSize - 1].id
  await click(button("下一页"))
  await settle()
  assert.equal(reads.at(-1), newBoundary)
  assert.equal(visibleCodes()[0], rows[clientPageSize].code)
})

const copyButtons = () => [...document.querySelectorAll('[aria-label="复制邀请码"]')]
const deleteButton = () => document.querySelector('[aria-label="删除邀请码"]')
const pageKey = ["admin", "registration-invites", ""]

test("copy and removal recheck usage and grants even before the refreshed row renders", async (t) => {
  const row = makeRow(1)
  const revised = { ...row, revision: "changed", usedCount: 1, remainingUses: 1 }
  const writes = []
  const client = await mount(t, (url, init) => {
    if (init.method === "DELETE") {
      writes.push(url.pathname)
      return Response.json({ ok: true })
    }
    return Response.json({ items: writes.length ? [] : [row], hasMore: false })
  })
  const copy = t.mock.fn(() => true)
  document.execCommand = copy
  t.after(() => {
    delete document.execCommand
  })
  await click(copyButtons()[0])
  assert.equal(copy.mock.callCount(), 1)
  const oldCopy = copyButtons()[0]
  await act(async () => {
    client.setQueryData(pageKey, { items: [revised], hasMore: false })
    oldCopy.click()
    await delay(20)
  })
  assert.equal(copy.mock.callCount(), 1)
  await click(deleteButton())
  const confirm = button("删除")
  await act(async () => {
    client.setQueryData(pageKey, {
      items: [
        {
          ...revised,
          revision: "new-grant",
          permissionGroupIds: ["team"],
          permissionGroups: [{ id: "team", name: "Team" }],
        },
      ],
      hasMore: false,
    })
    confirm.click()
    await delay(20)
  })
  assert.equal(writes.length, 0)
  assert.ok(!button("删除") || button("删除").disabled)
  if (button("取消")) await click(button("取消"))
  await click(deleteButton())
  await click(button("删除"))
  await settle()
  assert.deepEqual(writes, ["/api/admin/registration-invites/1"])
  assert.equal(visibleCodes().length, 0)
})

test("exhausted invites and grants with missing groups are not offered for copying", async (t) => {
  const items = [
    { ...makeRow(1), usedCount: 2, remainingUses: 0 },
    {
      ...makeRow(2),
      permissionGroupIds: ["team"],
      permissionGroups: [{ id: "team", name: "Team" }],
      unavailableGroupIds: ["team"],
    },
    makeRow(3),
  ]
  await mount(t, () => Response.json({ items, hasMore: false }))
  assert.deepEqual(
    copyButtons().map((node) => node.disabled),
    [true, true, false]
  )
})

test("typing a new invite skips existing rows and closed group options", async (t) => {
  HTMLElement.prototype.scrollIntoView = () => {}
  const { adminApi } = await import("@/lib/admin-api")
  let dates = 0
  let names = 0
  const items = Array.from({ length: clientPageSize }, (_, i) => ({
    ...makeRow(i),
    get createdAt() {
      dates++
      return "2026-01-01T00:00:00Z"
    },
  }))
  const groups = Array.from({ length: 100 }, (_, i) => ({
    id: "group-" + i,
    get name() {
      names++
      return "Group " + i
    },
  }))
  t.mock.method(adminApi, "registrationInvites", async () => ({ items, hasMore: false }))
  const directory = t.mock.method(adminApi, "permissionGroups", async () => ({
    items: [
      { id: "pg_super_admin", name: "Super" },
      { id: "pg_regular_user", name: "Regular" },
      ...groups,
    ],
  }))
  const create = t.mock.method(adminApi, "createRegistrationInvite", async () => makeRow(1))
  await mount(t, () => {
    throw new Error("Unexpected request")
  })
  assert.equal(directory.mock.callCount(), 0)
  assert.ok(dates >= clientPageSize)
  await click(button("创建邀请码"))
  await settle()
  assert.equal(directory.mock.callCount(), 1)
  dates = names = 0
  const start = performance.now()
  for (const text of ["D", "DE", "DEM", "DEMO"])
    await input(document.getElementById("registrationInviteCode"), text)
  await input(document.getElementById("registrationInviteMaxUses"), "3")
  t.diagnostic(JSON.stringify({ ms: Math.round(performance.now() - start), dates, names }))
  assert.deepEqual({ dates, names }, { dates: 0, names: 0 })
  await click(button("取消"))
  await click(button("创建邀请码"))
  assert.equal(document.getElementById("registrationInviteCode").value, "DEMO")
  await act(async () => {
    document
      .querySelector("[role=dialog] [role=combobox]")
      .dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  })
  const options = [...document.querySelectorAll("[role=option]")]
  assert.equal(options.length, groups.length + 1)
  assert.ok(!options.some((el) => ["Super", "Regular"].includes(el.textContent)))
  await click(options.find((el) => el.textContent === "Group 99"))
  await click(button("创建"))
  await settle()
  assert.equal(create.mock.callCount(), 1)
  assert.deepEqual(create.mock.calls[0].arguments[0], {
    code: "DEMO",
    maxUses: 3,
    permissionGroupIds: ["group-99"],
  })
  await click(button("创建邀请码"))
  assert.equal(document.getElementById("registrationInviteCode").value, "")
  assert.equal(document.getElementById("registrationInviteMaxUses").value, "1")
})

const groupKey = ["admin", "permission-groups"]
const team = { id: "team", name: "Team", permissions: ["mail.access"], limits: { maxMailboxes: 1 } }
async function chooseTeam() {
  await act(async () => {
    document
      .getElementById("registrationInviteGroup")
      .dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  })
  await click(
    [...document.querySelectorAll("[role=option]")].find((el) => el.textContent === team.name)
  )
}
async function createDialog(t) {
  HTMLElement.prototype.scrollIntoView = () => {}
  const { adminApi } = await import("@/lib/admin-api")
  t.mock.method(adminApi, "permissionGroups", async () => ({ items: [team] }))
  const create = t.mock.method(adminApi, "createRegistrationInvite", async () => makeRow(1))
  const client = await mount(t, () => Response.json({ items: [], hasMore: false }))
  await click(button("创建邀请码"))
  await settle()
  await input(document.getElementById("registrationInviteMaxUses"), "4")
  await chooseTeam()
  return { client, create }
}

test("invite grants require reselection after a same-ID permission or quota change", async (t) => {
  const { client, create } = await createDialog(t)
  for (const changed of [
    { ...team, permissions: ["mail.access", "mail.messages.send"] },
    { ...team, limits: { maxMailboxes: 2 } },
  ]) {
    await act(async () => {
      client.setQueryData(groupKey, { items: [changed] })
      await delay(20)
    })
    assert.ok(button("创建").disabled)
    await click(button("创建"))
    assert.equal(create.mock.callCount(), 0)
    assert.equal(document.getElementById("registrationInviteMaxUses").value, "4")
    await chooseTeam()
  }
  await click(button("创建"))
  assert.equal(create.mock.callCount(), 1)
  assert.deepEqual(create.mock.calls[0].arguments[0].permissionGroupIds, [team.id])
})

test("a changed grant between submit and mutation dispatch cannot create an invite", async (t) => {
  const { client, create } = await createDialog(t)
  await act(async () => {
    button("创建").click()
    client.setQueryData(groupKey, { items: [{ ...team, permissions: [] }] })
  })
  assert.equal(create.mock.callCount(), 0)
  assert.equal(document.getElementById("registrationInviteMaxUses").value, "4")
})

test("invite creation tolerates changes to member count without changing the selected group", async (t) => {
  const { client, create } = await createDialog(t)
  await act(async () => {
    client.setQueryData(groupKey, { items: [{ ...team, userCount: 12 }] })
    button("创建").click()
  })
  assert.equal(create.mock.callCount(), 1)
})

test("an invite consumed between confirm and dispatch is not deleted", async (t) => {
  const row = makeRow(1)
  let writes = 0
  const client = await mount(t, (_, init) => {
    if (init.method === "DELETE") {
      writes++
      return Response.json({ ok: true })
    }
    return Response.json({ items: [row], hasMore: false })
  })
  await click(deleteButton())
  await act(async () => {
    button("删除").click()
    client.setQueryData(pageKey, {
      items: [{ ...row, revision: "next", usedCount: 1, remainingUses: 1 }],
      hasMore: false,
    })
  })
  assert.equal(writes, 0)
})

test("switching accounts discards the open invite draft and suppresses a queued submit", async (t) => {
  const { startAuthSession } = await import("@/lib/auth-session")
  const { client, create } = await createDialog(t)
  await act(async () => {
    button("创建").click()
    startAuthSession(client)
    client.setQueryData(groupKey, { items: [team] })
  })
  assert.equal(create.mock.callCount(), 0)
  assert.equal(document.getElementById("registrationInviteMaxUses"), null)
})
