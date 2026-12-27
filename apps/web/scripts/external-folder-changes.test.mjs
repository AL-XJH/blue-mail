import assert from "node:assert/strict"
import { test } from "node:test"
import {
  externalFolderChanges,
  externalFolderLimit,
  isExternalInbox,
  sameFolderNames,
} from "../src/lib/external-folder-changes.ts"

const inbox = { name: "INBOX" }
const a = { name: "a", hidden: true }
const b = { name: "b", hidden: true }
const folders = [inbox, a, b]

test("reordering hidden folders leaves visibility untouched, undo produces no writes", () => {
  assert.deepEqual(externalFolderChanges(folders, [b, a, inbox]), {
    order: ["b", "a", "INBOX"],
    hidden: undefined,
    hiddenCount: 2,
  })
  assert.deepEqual(externalFolderChanges(folders, [{ ...inbox, hidden: false }, a, b]), {
    order: undefined,
    hidden: undefined,
    hiddenCount: 2,
  })
})

test("visibility can be cleared, exchanged or changed together with order", () => {
  const shown = { ...b, hidden: false }
  assert.deepEqual(externalFolderChanges([inbox, b], [inbox, shown]).hidden, [])
  assert.deepEqual(externalFolderChanges([a, shown], [{ ...a, hidden: false }, b]).hidden, ["b"])
  assert.deepEqual(externalFolderChanges(folders, [shown, a, inbox]), {
    order: ["b", "a", "INBOX"],
    hidden: ["a"],
    hiddenCount: 1,
  })
})

test("visibility-only edits never submit a full order beyond the API limit", () => {
  const all = Array.from({ length: externalFolderLimit + 1 }, (_, i) => ({ name: String(i) }))
  const edited = [...all]
  edited[0] = { ...all[0], hidden: true }
  assert.deepEqual(externalFolderChanges(all, edited), {
    order: undefined,
    hidden: ["0"],
    hiddenCount: 1,
  })
})

test("inbox is recognized by role or normalized remote name", () => {
  for (const item of [inbox, { name: " 收件箱 " }, { name: "Other", role: "Inbox" }]) {
    assert.equal(isExternalInbox(item), true)
  }
  assert.equal(isExternalInbox({ name: "INBOX/Child" }), false)
})

test("write receipts must echo the exact submitted folder list", () => {
  for (const receipt of [undefined, null, {}, ["a"], ["b", "a"], ["a", "b", "c"]]) {
    assert.equal(sameFolderNames(receipt, ["a", "b"]), false)
  }
  assert.equal(sameFolderNames([], []), true)
  assert.equal(sameFolderNames(["a", "b"], ["a", "b"]), true)
})
