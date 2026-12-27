import assert from "node:assert/strict"
import { test } from "node:test"
import { DraftRevision } from "./draft-revision"
import { cleanupSentDraft } from "./draft-cleanup"

const draft = { id: "d", mailboxId: "box", folder: "Drafts", imapModseq: 2 }

test("delivery cannot delete a newer, moved, unrelated or newly scheduled draft", async () => {
  let deleted = 0
  const api = {
    message: async () => draft,
    deleteDraft: async () => {
      deleted++
      return { ok: true }
    },
  }
  for (const latest of [
    { ...draft, imapModseq: 3 },
    { ...draft, folder: "Trash" },
    { ...draft, id: "other" },
    { ...draft, mailboxId: "other" },
  ]) {
    assert.equal(
      await cleanupSentDraft("d", "box", 2, { ...api, message: async () => latest }),
      false
    )
  }
  const item = { mailboxId: "box", draftId: "d", status: "pending" as const }
  for (const items of [[item], Array(200).fill({ ...item, draftId: "other" })]) {
    assert.equal(await cleanupSentDraft("d", "box", 2, api, async () => ({ items })), false)
  }
  assert.equal(
    await cleanupSentDraft("d", "box", 2, api, async () => {
      throw new Error("offline")
    }),
    false
  )
  assert.equal(deleted, 0)
})

test("cleanup waits for both checks and treats a missing delete receipt as unconfirmed", async () => {
  const calls: string[] = []
  let release!: (result: { items: never[] }) => void
  const pending = new Promise<{ items: never[] }>((resolve) => {
    release = resolve
  })
  const api = {
    message: async (id: string, options: { markRead: false }) => {
      assert.equal(options.markRead, false)
      calls.push("read:" + id)
      return draft
    },
    deleteDraft: async (id: string) => {
      calls.push("delete:" + id)
      return { ok: true }
    },
  }
  const task = cleanupSentDraft("d", "box", 2, api, () => pending)
  await Promise.resolve()
  assert.deepEqual(calls, [])
  release({ items: [] })
  assert.equal(await task, true)
  assert.deepEqual(calls, ["read:d", "delete:d"])
  assert.equal(
    await cleanupSentDraft("d", "box", 2, { ...api, deleteDraft: async () => ({ ok: false }) }),
    false
  )
})

test("an invalid schedule status cannot authorize deleting a sent draft", async () => {
  let deleted = false
  const api = {
    message: async () => draft,
    deleteDraft: async () => {
      deleted = true
      return { ok: true }
    },
  }
  const items = [{ mailboxId: "box", status: "canceled" as const }]
  assert.equal(await cleanupSentDraft("d", "box", 2, api, async () => ({ items })), false)
  assert.equal(deleted, false)
})

test("an unresolved overwrite cannot delete the other editor's version", async () => {
  const calls: string[] = []
  const api = {
    message: async () => {
      calls.push("read")
      return draft
    },
    deleteDraft: async () => {
      calls.push("delete")
      return { ok: true }
    },
  }
  const revision = new DraftRevision(1)
  revision.markConflict()
  assert.equal(revision.planSave(), null)
  const override = revision.planSave(draft.imapModseq)
  assert.deepEqual(override, { baseModseq: 2 })
  assert.equal(revision.conflicted, true)
  // 超时无回执、响应串到另一封草稿都不能解除冲突。
  for (const result of [undefined, { ...draft, id: "another" }]) {
    assert.equal(revision.confirm(result, "box", "d"), false)
    assert.equal(revision.planSave(), null)
    assert.equal(await cleanupSentDraft("d", "box", revision.confirmedVersion, api), false)
  }
  assert.deepEqual(calls, [])
  const saved = { ...draft, imapModseq: 3 }
  assert.equal(revision.confirm(saved, "box", "d"), true)
  assert.equal(revision.conflicted, false)
  assert.deepEqual(revision.planSave(), { baseModseq: 3 })
  assert.equal(
    await cleanupSentDraft("d", "box", revision.confirmedVersion, {
      ...api,
      message: async () => saved,
    }),
    true
  )
  assert.deepEqual(calls, ["delete"])
})

test("an uncertain schedule prevents autosave, overwrite and sent-draft cleanup until saved as a copy", async () => {
  const original = new DraftRevision(2)
  original.protectSchedule()
  assert.equal(original.scheduleProtected, true)
  assert.equal(original.planSave(), null)
  assert.equal(original.planSave(3), null)
  assert.equal(original.confirm(draft, "box", "d"), false)
  let calls = 0
  const cleaned = await cleanupSentDraft("d", "box", original.confirmedVersion, {
    message: async () => {
      calls++
      return draft
    },
    deleteDraft: async () => {
      calls++
      return { ok: true }
    },
  })
  assert.equal(cleaned, false)
  assert.equal(calls, 0)
  const copy = new DraftRevision()
  assert.deepEqual(copy.planSave(), { baseModseq: undefined })
  assert.equal(copy.confirm({ ...draft, id: "copy" }, "box", ""), true)
  assert.equal(original.planSave(), null)
})

test("another editor saving during the schedule lookup prevents draft deletion", async () => {
  let version = 2
  let deleted = false
  const task = cleanupSentDraft(
    "d",
    "box",
    2,
    {
      message: async () => ({ ...draft, imapModseq: version }),
      deleteDraft: async () => {
        deleted = true
        return { ok: true }
      },
    },
    async () => {
      await Promise.resolve()
      version++
      return { items: [] }
    }
  )
  assert.equal(await task, false)
  assert.equal(deleted, false)
})

for (const revokedDuring of ["schedules", "version"]) {
  test("cleanup stops after losing draft access during " + revokedDuring, async () => {
    let allowed = true
    let reads = 0
    let deletes = 0
    const cleaned = await cleanupSentDraft(
      "d",
      "box",
      2,
      {
        message: async () => {
          reads++
          allowed = false
          return draft
        },
        deleteDraft: async () => {
          deletes++
          return { ok: true }
        },
      },
      async () => {
        if (revokedDuring === "schedules") allowed = false
        return { items: [] }
      },
      () => allowed
    )
    assert.equal(cleaned, false)
    assert.equal(reads, revokedDuring === "schedules" ? 0 : 1)
    assert.equal(deletes, 0)
  })
}
