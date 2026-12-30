import assert from "node:assert/strict"
import { test } from "node:test"
import {
  currentMailMenuRow,
  isMailRouteId,
  mailDeepLinkStatus,
  mailPageSelections,
  markMailPageRead,
  planMailRead,
  mailReaderNeighbors,
  mailRowSelectionAction,
  readerThreadWindow,
  threadUnread,
  nextUnreadOnPage,
  finishBulkSelection,
  matchesBulkReceipt,
  submitMailDeletion,
  toggleMailSelection,
} from "./mail-selection"

test("partial bulk results keep failures open and selected, and drop missing messages", () => {
  const submitted = { ids: ["ok", "failed", "gone", "hidden"] }
  const ids = ["ok", "failed", "gone"]
  const receipt = { failed: ["failed"], missing: ["gone"] }
  const result = finishBulkSelection(submitted, ids, receipt, "bulk")
  assert.deepEqual([...result.completed], ["ok", "gone"])
  assert.deepEqual(result.selection(submitted), { ids: ["failed"] })
  const failed = { id: "failed" }
  const gone = { id: "gone" }
  const ok = { id: "ok" }
  assert.equal(result.reader(failed, failed), failed)
  assert.equal(result.reader(gone, gone), null)
  assert.equal(result.reader(ok, ok), null)
  for (const change of ["star", "read"] as const) {
    const flags = finishBulkSelection(submitted, ids, receipt, change)
    assert.equal(flags.reader(ok, ok), ok)
    assert.equal(flags.reader(failed, failed), failed)
    assert.equal(flags.reader(gone, gone), null)
    assert.deepEqual(flags.selection(submitted), { ids: ["failed"] })
  }
})

test("late bulk results leave a new reader and a subsequent selection untouched", () => {
  const submitted = { ids: ["a"] }
  const result = finishBulkSelection(submitted, submitted.ids, { failed: [], missing: [] }, "bulk")
  const current = { ids: ["b"], anchor: "b" }
  assert.equal(result.selection(current), current)
  const started = { id: "a" }
  const reopened = { id: "a" }
  const other = { id: "b" }
  assert.equal(result.reader(reopened, started), reopened)
  assert.equal(result.reader(other, started), other)
  assert.equal(result.reader(null, started), null)
  assert.deepEqual(result.selection(submitted), { ids: [] })
})

test("a same-page selection change keeps new picks and does not restore an unchecked failure", () => {
  const submitted = { ids: ["ok", "failed", "gone"] }
  const result = finishBulkSelection(
    submitted,
    submitted.ids,
    { failed: ["failed"], missing: ["gone"] },
    "star"
  )
  assert.deepEqual(result.selection({ ids: ["ok", "gone", "new"], anchor: "new" }), {
    ids: ["new"],
    anchor: "new",
  })
  assert.deepEqual(result.selection({ ids: ["failed", "gone"], anchor: "gone" }), {
    ids: ["failed"],
  })
})

const page = new Set(["a", "b", "c", "d", "e"])

test("page selections use visible order, count overlapping flags and exclude hidden rows", () => {
  const a = { id: "a", isRead: false, isStarred: true, hasAttachments: true }
  const b = { id: "b", isRead: true, isStarred: false, hasAttachments: true }
  const c = { id: "c", isRead: false, isStarred: false, hasAttachments: false }
  const selected = ["b", "hidden"]
  const choices = mailPageSelections([c, b, a, b], selected)
  assert.deepEqual(choices, {
    all: ["c", "b", "a"],
    read: ["b"],
    unread: ["c", "a"],
    starred: ["a"],
    attachments: ["b", "a"],
    inverse: ["c", "a"],
  })
  assert.deepEqual(selected, ["b", "hidden"])
  assert.deepEqual(mailPageSelections([a, b, c], choices.inverse).inverse, ["b"])
  assert.deepEqual(mailPageSelections([a, b, c], choices.all).inverse, [])
  assert.deepEqual(mailPageSelections([], selected).inverse, [])
})

test("shift selects a reversed range and preserves unrelated selections", () => {
  const initial = toggleMailSelection({ ids: ["e"] }, page, "c", true, false)
  const range = toggleMailSelection(initial, page, "a", true, true)
  assert.deepEqual(new Set(range.ids), new Set(["a", "b", "c", "e"]))
  assert.equal(range.anchor, "c")
  assert.deepEqual(initial.ids, ["e", "c"])
})

test("shift can clear a range after unchecking a row", () => {
  const initial = toggleMailSelection({ ids: [...page] }, page, "b", false, false)
  assert.deepEqual(toggleMailSelection(initial, page, "d", false, true).ids, ["a", "e"])
})

test("a refresh uses the current order and a missing anchor starts a new range", () => {
  const initial = { ids: ["b", "stale"], anchor: "b" }
  const refreshed = new Set(["b", "new", "d", "a"])
  assert.deepEqual(toggleMailSelection(initial, refreshed, "d", true, true).ids, ["b", "new", "d"])
  assert.deepEqual(toggleMailSelection(initial, new Set(["a", "c", "d"]), "d", true, true), {
    ids: ["d"],
    anchor: "d",
  })
  assert.equal(toggleMailSelection(initial, page, "missing", true, true), initial)
})

test("partial bulk receipts must account for every submitted ID exactly once", () => {
  const ids = ["a", "b", "c"]
  const partial = { ok: false, updated: 1, failed: ["b"], missing: ["c"] }
  assert.equal(matchesBulkReceipt(ids, partial), true)
  for (const receipt of [
    undefined,
    { ...partial, ok: true },
    { ...partial, updated: 2 },
    { ...partial, missing: ["b"] },
    { ...partial, failed: ["other"] },
  ])
    assert.equal(matchesBulkReceipt(ids, receipt), false)
})

test("the context menu follows auto-read and label edits while keeping the same target", () => {
  const scope = {}
  const message = { id: "a", folder: "Inbox", mailboxId: "box", isRead: false }
  const menu = { scope, message }
  const current = { ...message, isRead: true, labels: ["work"] }
  assert.equal(currentMailMenuRow(menu, scope, [current]), current)
  assert.equal(currentMailMenuRow(menu, scope, [], current), current)
  assert.equal(currentMailMenuRow(menu, scope, [], { ...current, id: "b" }), undefined)
  assert.equal(currentMailMenuRow(menu, {}, [current]), undefined)
  assert.equal(currentMailMenuRow(menu, scope, []), undefined)
  for (const changed of [{ mailboxId: "other" }, { externalAccountId: "a" }, { folder: "Trash" }]) {
    assert.equal(currentMailMenuRow(menu, scope, [{ ...current, ...changed }], current), undefined)
  }
})

test("filtered readers keep the closest surviving neighbors and use fresh row data", () => {
  const scope = {}
  const anchor = { scope, id: "b", order: ["a", "b", "c", "d"] }
  const first = { id: "a", isStarred: false }
  const last = { id: "d", isStarred: true }
  const rows = [{ id: "new", isStarred: false }, first, last]
  const neighbors = mailReaderNeighbors(rows, "b", scope, anchor)
  assert.equal(neighbors.previousMessage, first)
  assert.equal(neighbors.nextMessage, last)
  assert.deepEqual(mailReaderNeighbors([last], "b", scope, anchor), {
    previousMessage: undefined,
    nextMessage: last,
  })
  assert.deepEqual(mailReaderNeighbors(rows, "b", {}, anchor), {})
  assert.deepEqual(mailReaderNeighbors(rows, "c", scope, anchor), {})
  assert.deepEqual(mailReaderNeighbors(rows, "b", scope, { ...anchor, order: ["a", "d"] }), {})
})

test("reader navigation follows live sorting and stops at page boundaries", () => {
  const scope = {}
  const anchor = { scope, id: "b", order: ["a", "b", "c"] }
  const rows = [{ id: "b" }, { id: "c" }, { id: "a" }]
  assert.deepEqual(mailReaderNeighbors(rows, "b", scope, anchor), {
    previousMessage: undefined,
    nextMessage: rows[1],
  })
  assert.deepEqual(mailReaderNeighbors(rows, "a", scope), {
    previousMessage: rows[1],
    nextMessage: undefined,
  })
  assert.deepEqual(mailReaderNeighbors(rows, null, scope), {})
  assert.deepEqual(mailReaderNeighbors([], "b", scope, anchor), {})
})

test("mark current page read submits only unique unread IDs in one scoped request", async () => {
  const rows = Array.from({ length: 50 }, (_, index) => ({
    id: String(index),
    isRead: index >= 40,
    isStarred: true,
    hasAttachments: false,
  }))
  const ids = mailPageSelections([...rows, rows[0]], []).unread
  let calls = 0
  const result = await markMailPageRead(
    ids,
    async (submitted, action, account) => {
      calls++
      assert.deepEqual(
        submitted,
        rows.slice(0, 40).map((row) => row.id)
      )
      assert.equal(action, "read")
      assert.equal(account, "local-imap")
      return { ok: false, updated: 38, missing: ["2"], failed: ["1"] }
    },
    "local-imap"
  )
  assert.equal(calls, 1)
  assert.deepEqual(result, { count: 38, remaining: 2 })
})

test("mark current page read skips empty pages and never counts missing or unknown IDs as read", async () => {
  const missing = { ok: true, updated: 0, missing: ["gone"], failed: [] }
  assert.deepEqual(await markMailPageRead([], async () => assert.fail()), {
    count: 0,
    remaining: 0,
  })
  assert.deepEqual(await markMailPageRead(["gone"], async () => missing), {
    count: 0,
    remaining: 1,
  })
  await assert.rejects(
    markMailPageRead(["a"], async () => missing),
    /无法确认批量操作结果/
  )
  await assert.rejects(
    markMailPageRead(["a"], async () => {
      throw new Error("offline")
    }),
    /offline/
  )
})

test("external links wait for account ownership before selecting a reader", () => {
  const accounts = [{ id: "ximap_1", mailboxId: "work" }]
  const link = (state: typeof accounts | undefined | null) =>
    mailDeepLinkStatus("work", "msg_1", "ximap_1", state)
  assert.equal(link(undefined), "pending")
  assert.equal(link(null), "invalid")
  assert.equal(link([]), "invalid")
  assert.equal(link([{ id: "ximap_1", mailboxId: "other" }]), "invalid")
  assert.equal(link([{ id: "ximap_2", mailboxId: "work" }]), "invalid")
  assert.equal(link(accounts), "ready")
  assert.equal(mailDeepLinkStatus("work", "SU5CT1gANQ", "ximap_1", accounts), "ready")
  assert.equal(mailDeepLinkStatus("work", "msg_a-B_1", "", undefined), "ready")
})

test("mail link and restored account identifiers must be single route segments", () => {
  for (const value of ["", ".", "..", "a/b", "a%2fb", "a?b", "a#b", "a\\b", " a", "a\n"]) {
    assert.equal(isMailRouteId(value), false)
    assert.equal(mailDeepLinkStatus("box", value, "", undefined), "invalid")
    if (value) assert.equal(mailDeepLinkStatus("box", "msg_1", value, undefined), "invalid")
  }
})

test("soft deletion stays a move even when the server already sees the row in Trash", async () => {
  const plan = { move: ["stale", "other"], permanent: ["confirmed", "gone"] }
  const result = await submitMailDeletion(plan, async (ids, action) => {
    if (action === "delete") {
      assert.deepEqual(ids, ["confirmed", "gone"])
      return { ok: true, updated: 1, missing: ["gone"], failed: [] }
    }
    assert.deepEqual(ids, ["stale", "other"])
    return { ok: false, updated: 1, missing: [], failed: ["stale"], error: "already there" }
  })
  assert.deepEqual(result, {
    ok: false,
    updated: 2,
    missing: ["gone"],
    failed: ["stale"],
    error: "already there",
  })
})

test("mixed deletion waits for both groups and rejects swapped receipt IDs", async () => {
  const plan = { move: ["inbox"], permanent: ["trash"] }
  let finished = false
  await assert.rejects(
    submitMailDeletion(plan, async (_, action) => {
      if (action === "delete") {
        await new Promise((resolve) => setTimeout(resolve, 5))
        finished = true
      }
      return {
        ok: false,
        updated: 0,
        missing: [],
        failed: [action === "trash" ? "trash" : "inbox"],
      }
    }),
    /无法确认/
  )
  assert.ok(finished)
})

test("next unread loops within the page, skipping read mail, drafts and the open message", () => {
  const scope = {}
  const first = { id: "a", isRead: false, folder: "Inbox" }
  const last = { ...first, id: "e" }
  const rows = [
    first,
    { ...first, id: "b" },
    { ...first, id: "c", isRead: true },
    { ...first, id: "d", folder: "Drafts" },
    last,
  ]
  assert.equal(nextUnreadOnPage(rows, "b", scope), last)
  assert.equal(nextUnreadOnPage(rows, "e", scope), first)
  assert.equal(nextUnreadOnPage(rows.slice(1, 4), "b", scope), undefined)
  assert.equal(nextUnreadOnPage(rows, "off-page", scope), undefined)
})

test("next unread after auto-read respects the anchor scope and current flags", () => {
  const scope = {}
  const anchor = { scope, id: "a", order: ["a", "b", "c"] }
  const incoming = { id: "new", isRead: false, folder: "Inbox" }
  const last = { ...incoming, id: "c" }
  const rows = [incoming, { ...incoming, id: "b", isRead: true }, last]
  assert.equal(nextUnreadOnPage(rows, "a", scope, anchor), last)
  assert.equal(nextUnreadOnPage([incoming], "a", scope, anchor), incoming)
  assert.equal(nextUnreadOnPage(rows, "a", {}, anchor), undefined)
})

test("thread preview stays chronological around the reader and fills from either end", () => {
  const items = Array.from({ length: 9 }, (_, i) => ({
    id: String(i),
    folder: i === 3 ? "Drafts" : "INBOX",
  }))
  const preview = (id: string) => readerThreadWindow(items, id, 4).rows.map((row) => row.id)
  assert.deepEqual(preview("0"), ["1", "2", "3", "4"])
  assert.deepEqual(preview("1"), ["0", "2", "3", "4"])
  assert.deepEqual(preview("4"), ["2", "3", "5", "6"])
  assert.deepEqual(preview("8"), ["4", "5", "6", "7"])
  const { rows, remaining } = readerThreadWindow(items, "4", 4)
  assert.equal(remaining, 4)
  assert.equal(rows[1], items[3])
  assert.equal(rows[1].folder, "Drafts")
})

test("expanding a long conversation keeps the current neighbors and never repeats the reader", () => {
  const items = Array.from({ length: 61 }, (_, i) => ({ id: String(i) }))
  for (const { id } of items) {
    let previous: typeof items = []
    for (const limit of [4, 14, 24, 34, 44, 54, 64]) {
      const { rows, remaining } = readerThreadWindow(items, id, limit)
      assert.equal(rows.length, Math.min(limit, 60))
      assert.equal(remaining, 60 - rows.length)
      assert.equal(
        rows.some((row) => row.id === id),
        false
      )
      assert.deepEqual(
        rows.filter((row) => previous.includes(row)),
        previous
      )
      previous = rows
    }
    assert.deepEqual(
      previous,
      items.filter((row) => row.id !== id)
    )
  }
  assert.deepEqual(readerThreadWindow(items, "missing", 4), { rows: [], remaining: 0 })
  assert.deepEqual(readerThreadWindow([items[0]], "0", 4), { rows: [], remaining: 0 })
})

test("modified row clicks and row keys select without repurposing normal activation or cut", () => {
  const plain = { altKey: false, ctrlKey: false, metaKey: false, shiftKey: false }
  for (const key of ["x", "X"]) assert.equal(mailRowSelectionAction({ ...plain, key }), "toggle")
  for (const mod of [{ ctrlKey: true }, { metaKey: true }]) {
    assert.equal(mailRowSelectionAction({ ...plain, ...mod }), "toggle")
    assert.equal(mailRowSelectionAction({ ...plain, ...mod, key: "x" }), undefined)
    assert.equal(mailRowSelectionAction({ ...plain, ...mod, key: " " }), undefined)
  }
  const shift = { ...plain, shiftKey: true }
  assert.equal(mailRowSelectionAction(shift), "range")
  assert.equal(mailRowSelectionAction({ ...shift, key: " " }), "range")
  assert.equal(mailRowSelectionAction({ ...shift, altKey: true }), undefined)
  assert.equal(mailRowSelectionAction(plain), undefined)
  for (const key of ["Enter", " ", "ArrowUp", "Home", "Escape"]) {
    assert.equal(mailRowSelectionAction({ ...plain, key }), undefined)
  }
})

test("conversation unread navigation includes hidden neighbors but skips drafts and this message", () => {
  const items = Array.from({ length: 25 }, (_, i) => ({
    id: String(i),
    folder: i === 12 ? "Drafts" : "Inbox",
    isRead: ![0, 10, 12, 23].includes(i),
  }))
  assert.deepEqual(threadUnread(items, "10"), { count: 2, next: items[23] })
  assert.deepEqual(threadUnread(items, "23"), { count: 2, next: items[0] })
  assert.deepEqual(threadUnread(items, "24"), { count: 3, next: items[0] })
  assert.deepEqual(threadUnread(items, "missing"), { count: 0, next: undefined })
  assert.deepEqual(threadUnread([items[10], items[12]], "10"), { count: 0, next: undefined })
})
test("only an unsearched concrete folder or its unread filter can use read-all", () => {
  const base = {
    view: "folder",
    mailboxId: "box",
    aggregate: false,
    folder: "Inbox",
    query: "",
    filter: "all" as const,
    rows: [
      { id: "unread", isRead: false },
      { id: "read", isRead: true },
    ],
  }
  for (const filter of ["all", "unread"] as const) {
    assert.deepEqual(planMailRead({ ...base, filter }), { mailboxId: "box", folder: "Inbox" })
    assert.deepEqual(planMailRead({ ...base, filter, query: "receipt" }), { ids: ["unread"] })
  }
  for (const filter of ["starred", "attachments"] as const) {
    assert.deepEqual(planMailRead({ ...base, filter }), { ids: ["unread"] })
  }
  for (const view of ["folder", "starred", "label"]) {
    assert.deepEqual(planMailRead({ ...base, view, aggregate: true, mailboxId: "" }), {
      ids: ["unread"],
    })
    assert.equal(planMailRead({ ...base, view, mailboxId: "" }), undefined)
    assert.equal(planMailRead({ ...base, view, query: undefined }), undefined)
    assert.equal(planMailRead({ ...base, view, query: "test", rows: [base.rows[1]] }), undefined)
  }
  assert.equal(planMailRead({ ...base, folder: "" }), undefined)
  assert.equal(planMailRead({ ...base, view: "external" }), undefined)
  assert.equal(planMailRead({ ...base, view: "sendQueue" }), undefined)
})

test("page read submits a fixed set of visible unread IDs after the view changes", async () => {
  for (const view of ["folder", "external", "label", "starred"]) {
    const rows = [
      { id: "a", isRead: false },
      { id: "a", isRead: false },
      { id: "b", isRead: true },
    ]
    const target = planMailRead({
      view,
      mailboxId: "box",
      aggregate: false,
      folder: "Inbox",
      query: "project",
      filter: "starred",
      externalAccountId: "imap",
      rows,
    })
    assert.ok(target && "ids" in target)
    rows[0].id = "other-page"
    rows[2].isRead = false
    const result = await markMailPageRead(
      target.ids,
      async (ids, action, account) => {
        assert.deepEqual(ids, ["a"])
        assert.equal(action, "read")
        assert.equal(account, view === "external" ? "imap" : undefined)
        return { ok: true, updated: 1, missing: [], failed: [] }
      },
      target.externalAccountId
    )
    assert.deepEqual(result, { count: 1, remaining: 0 })
  }
})
