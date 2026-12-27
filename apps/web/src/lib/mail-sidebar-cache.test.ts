import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient } from "@tanstack/react-query"
import {
  confirmMailFolder,
  confirmMailLabel,
  patchMailSidebar,
  reorderMailLabels,
  requireExternalOrderReceipt,
} from "./mail-sidebar-cache"

test("label drag preserves new arrivals, ignores missing IDs and leaves rollback rows intact", () => {
  const labels = ["a", "b", "c", "new1", "new2"].map((id, index) => ({
    id,
    name: id,
    color: "blue",
    messageCount: 7,
    sortOrder: index + 1,
  }))
  const next = reorderMailLabels(labels, ["a", "c", "removed", "b"])
  assert.deepEqual(
    next.map((label) => label.id),
    ["a", "c", "b", "new1", "new2"]
  )
  assert.equal(next[0], labels[0])
  assert.deepEqual(next[1], { ...labels[2], sortOrder: 2 })
  assert.deepEqual(next[2], { ...labels[1], sortOrder: 4 })
  assert.equal(next[3], labels[3])
  assert.equal(labels[2].sortOrder, 3)
})

test("only confirmed label IDs enter the originating sidebar and renames preserve counts", () => {
  const client = new QueryClient()
  const key = ["labels", "a"]
  const label = { id: "l", mailboxId: "a", name: "Work", color: "blue" }
  const initial = { items: [{ ...label, messageCount: 4 }] }
  client.setQueryData(key, initial)
  for (const invalid of [{ id: "" }, { mailboxId: "b" }, { name: " " }]) {
    assert.throws(() => confirmMailLabel(client, "a", { ...label, ...invalid }))
  }
  assert.throws(() => confirmMailLabel(client, "a", label, "other"))
  assert.deepEqual(client.getQueryData(key), initial)
  const renamed = { ...label, name: "New" }
  confirmMailLabel(client, "a", renamed, label.id)
  const created = { ...label, id: "new" }
  confirmMailLabel(client, "a", created)
  confirmMailLabel(client, "a", created)
  assert.deepEqual(client.getQueryData(key), { items: [{ ...renamed, messageCount: 4 }, created] })
  client.clear()
})

for (const kind of ["labels", "folders"] as const) {
  test(kind + " rollback stays in the submitting mailbox and preserves the snapshot age", () => {
    const client = new QueryClient()
    const first = [kind, "first"] as const
    const other = [kind, "other"]
    const original = { items: ["A", "B"], totalCount: 2 }
    client.setQueryData(first, original, { updatedAt: 100 })
    client.setQueryData(other, { items: ["X"] })
    const otherState = client.getQueryState(other)
    const rollback = patchMailSidebar<string>(client, first, (items) => [...items].reverse())
    assert.deepEqual(client.getQueryData(first), { items: ["B", "A"], totalCount: 2 })
    rollback?.()
    assert.deepEqual(client.getQueryData(first), original)
    assert.equal(client.getQueryState(first)?.dataUpdatedAt, 100)
    assert.equal(client.getQueryState(other), otherState)
  })
}

test("late sidebar failure cannot overwrite a newer edit or resurrect cleared data", () => {
  const client = new QueryClient()
  const key = ["labels", "first"] as const
  client.setQueryData(key, { items: ["A"] })
  const rollback = patchMailSidebar<string>(client, key, (items) => [...items, "temp"])
  client.setQueryData(key, { items: ["A", "new"] })
  rollback?.()
  assert.deepEqual(client.getQueryData(key), { items: ["A", "new"] })
  const stale = patchMailSidebar<string>(client, key, () => [])
  client.clear()
  stale?.()
  assert.equal(client.getQueryData(key), undefined)
})

test("folder receipts supersede stale sidebar reads without moving another mailbox's navigation", async () => {
  const client = new QueryClient()
  const first = ["folders", "a"]
  const other = ["folders", "b"]
  const folder = {
    id: "custom",
    name: "Work",
    role: "work",
    sortOrder: 1,
    unreadCount: 0,
    totalCount: 0,
    uidValidity: 1,
    uidNext: 1,
    highestModseq: 1,
  }
  const initial = { items: [folder] }
  client.setQueryData(first, initial)
  client.setQueryData(other, initial)
  const before = client.getQueryState(other)
  const stale = client.fetchQuery({ queryKey: first, queryFn: async () => initial })
  const settled = Promise.allSettled([stale])
  const renamed = { ...folder, name: "Renamed" }
  confirmMailFolder(client, "a", renamed, folder.id)
  await settled
  assert.deepEqual(client.getQueryData(first), { items: [renamed] })
  assert.equal(client.getQueryState(other), before)
  const created = { ...folder, id: "new" }
  confirmMailFolder(client, "a", created)
  confirmMailFolder(client, "a", created)
  assert.deepEqual(client.getQueryData(first), { items: [renamed, created] })
  assert.throws(() => confirmMailFolder(client, "a", folder, "wrong"))
  assert.throws(() => confirmMailFolder(client, "a", { ...folder, name: " " }))
  assert.deepEqual(client.getQueryData(first), { items: [renamed, created] })
  client.clear()
})

test("an external reorder cannot undo a concurrent account removal or repopulate logout", () => {
  const client = new QueryClient()
  const key = ["mail-external-accounts"] as const
  const sort = () => patchMailSidebar<string>(client, key, (items) => [...items].reverse())
  client.setQueryData(key, { items: ["a", "b"] }, { updatedAt: 100 })
  const undo = sort()
  assert.deepEqual(client.getQueryData(key), { items: ["b", "a"] })
  undo?.()
  assert.deepEqual(client.getQueryData(key), { items: ["a", "b"] })
  assert.equal(client.getQueryState(key)?.dataUpdatedAt, 100)
  const stale = sort()
  client.setQueryData(key, { items: ["b", "new"] })
  stale?.()
  assert.deepEqual(client.getQueryData(key), { items: ["b", "new"] })
  const last = sort()
  client.clear()
  last?.()
  assert.equal(client.getQueryData(key), undefined)
})

test("a filtered or reordered external account receipt does not confirm the optimistic order", () => {
  const ids = ["b", "a"]
  requireExternalOrderReceipt({ ok: true, accountIds: ids }, ids)
  assert.throws(() => requireExternalOrderReceipt(undefined, ids))
  assert.throws(() => requireExternalOrderReceipt({ ok: false, accountIds: ids }, ids))
  for (const accountIds of [["b"], ["a", "b"], ["b", "a", "c"]]) {
    assert.throws(() => requireExternalOrderReceipt({ ok: true, accountIds }, ids))
  }
})
