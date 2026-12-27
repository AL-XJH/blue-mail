import assert from "node:assert/strict"
import { test } from "node:test"
import {
  externalFolderClearPayload,
  FolderBatchError,
  runFolderBatches,
} from "./mail-folder-batches"

test("clearing an external mirror targets only the account's own local mailbox", () => {
  const account = { id: "external", storageMode: "local" as const, mailboxId: "work" }
  const owned = [{ id: "personal" }, { id: "work" }]
  const folder = "[Gmail]/Trash"
  const payload = externalFolderClearPayload(account, owned, folder)
  account.mailboxId = "personal"
  assert.deepEqual(payload, {
    mailboxId: "work",
    externalAccountId: "external",
    remoteFolder: folder,
  })
  assert.equal(externalFolderClearPayload(account, [owned[1]], folder), null)
  assert.equal(externalFolderClearPayload(account, owned, " "), null)
  for (const invalid of [
    undefined,
    { ...account, id: "" },
    { ...account, mailboxId: "" },
    { ...account, storageMode: "remote" as const },
  ])
    assert.equal(externalFolderClearPayload(invalid, owned, folder), null)
})

test("folder clear reports confirmed deletions on interruption and never retries the failing batch", async () => {
  let calls = 0
  const failure = new Error("timeout")
  await assert.rejects(
    runFolderBatches(
      "clear",
      async () => {
        if (++calls === 2) throw failure
        return { ok: true, cleared: 200, remaining: 99 }
      },
      200
    ),
    (error) =>
      error instanceof FolderBatchError && error.completed === 200 && error.cause === failure
  )
  assert.equal(calls, 2)
})

test("read-all accumulates progress until complete, stalled or capped", async () => {
  const batches = [
    { updated: 500, remaining: 3 },
    { updated: 3, remaining: 0 },
  ]
  assert.deepEqual(await runFolderBatches("read", async () => batches.shift()!, 100), {
    count: 503,
    remaining: 0,
  })
  let calls = 0
  assert.deepEqual(
    await runFolderBatches(
      "read",
      async () => ({ updated: ++calls === 1 ? 2 : 0, remaining: 3 }),
      100
    ),
    { count: 2, remaining: 3 }
  )
  assert.equal(calls, 2)
  assert.deepEqual(await runFolderBatches("read", async () => ({ updated: 2, remaining: 1 }), 3), {
    count: 6,
    remaining: 1,
  })
})

test("clear stops on an unconfirmed batch even if the response requests another deletion", async () => {
  for (const response of [
    undefined,
    null,
    { ok: false, cleared: 1, remaining: 1 },
    { cleared: 1, remaining: 1 },
    { ok: true, updated: 1, remaining: 1 },
    { ok: true, cleared: 1 },
    { ok: true, cleared: 1, remaining: -1 },
    { ok: true, cleared: "1", remaining: 0 },
    { ok: true, cleared: Number.MAX_SAFE_INTEGER, remaining: 0 },
  ]) {
    let calls = 0
    await assert.rejects(
      runFolderBatches(
        "clear",
        async () => {
          if (++calls === 1) return { ok: true, cleared: 200, remaining: 2 }
          return response
        },
        5
      ),
      (error) => error instanceof FolderBatchError && error.completed === 200
    )
    assert.equal(calls, 2)
  }
})

test("read-all rejects wrong action receipts and invalid progress", async () => {
  for (const response of [
    { ok: true, cleared: 1, remaining: 0 },
    { ok: false, updated: 1, remaining: 0 },
    { updated: 0.5, remaining: 1 },
    { updated: 1, remaining: null },
  ]) {
    await assert.rejects(
      runFolderBatches("read", async () => response, 5),
      (error) => error instanceof FolderBatchError && error.completed === 0
    )
  }
})
