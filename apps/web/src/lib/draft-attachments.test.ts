import assert from "node:assert/strict"
import { test } from "node:test"
import { resolveMissingAttachments } from "./compose-types"
import {
  confirmedDraftReplacement,
  draftAttachmentTarget,
  isIncompleteDraftCopy,
  prepareDraftAttachments,
  prepareDraftSave,
} from "./draft-attachments"

const original = new File(["one"], "one.txt")
const added = new File(["two"], "two.txt")
const encode = async (file: File) => ({
  filename: file.name,
  contentBase64: btoa(await file.text()),
  contentType: "text/plain",
})

for (const change of ["close", "revoke", "remove sender", "switch session"] as const) {
  test("draft attachment encoding is discarded after " + change, async () => {
    let state = { open: true, canManageDrafts: true, senderId: "box", session: 1 }
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    const pending = prepareDraftSave(
      () => state,
      1,
      "box",
      () =>
        prepareDraftAttachments([added], undefined, false, async (file) => {
          await gate
          return encode(file)
        })
    )
    if (change === "close") state = { ...state, open: false }
    if (change === "revoke") state = { ...state, canManageDrafts: false }
    if (change === "remove sender") state = { ...state, senderId: "" }
    if (change === "switch session") state = { ...state, session: 2 }
    release()
    assert.equal(await pending, undefined)
  })
}

test("a draft save prepares attachments when the original sender and permission stay valid", async () => {
  const prepared = { attachments: [await encode(added)], saved: true }
  assert.deepEqual(
    await prepareDraftSave(
      () => ({ open: true, canManageDrafts: true, senderId: "box", session: 1 }),
      1,
      "box",
      async () => prepared
    ),
    prepared
  )
})

test("an incomplete draft keeps server originals when adding or removing other files", async () => {
  const saved = [original]
  assert.deepEqual(await prepareDraftAttachments(saved, saved, true, encode), { saved: true })
  for (const files of [[original, added], [], [added]]) {
    assert.deepEqual(await prepareDraftAttachments(files, saved, true, encode), { saved: false })
  }
})

test("leaving a saved copy or forward warns only while source attachments are missing", () => {
  for (const source of ["draft", undefined]) {
    assert.equal(isIncompleteDraftCopy(source, "", true), false)
    assert.equal(isIncompleteDraftCopy(source, "copy", true), true)
    assert.equal(isIncompleteDraftCopy(source, "copy", false), false)
  }
  assert.equal(isIncompleteDraftCopy("draft", "draft", true), false)
})

test("copies and recreated drafts keep usable files without clearing missing-file warnings", async () => {
  const files = [original, added]
  for (const id of ["", "copy", "draft"]) {
    const target = draftAttachmentTarget("draft", id)
    const prepared = await prepareDraftAttachments(
      files,
      id ? [original] : undefined,
      !!target,
      encode
    )
    if (id === "draft") assert.deepEqual(prepared, { saved: false })
    else
      assert.deepEqual(prepared, { saved: true, attachments: await Promise.all(files.map(encode)) })
    assert.equal(confirmedDraftReplacement(target, prepared), false)
  }
})

test("a complete replacement can clear all files and encoding failures preserve originals", async () => {
  assert.deepEqual(await prepareDraftAttachments([], [original], false, encode), {
    attachments: [],
    saved: true,
  })
  assert.deepEqual(await prepareDraftAttachments([added], undefined, false, encode), {
    attachments: [await encode(added)],
    saved: true,
  })
  const result = await prepareDraftAttachments(
    [original, added],
    [original],
    false,
    async (file) => {
      if (file === added) throw new Error("file moved")
      return encode(file)
    }
  )
  assert.deepEqual(result, { saved: false })
})

test("removing a saved replacement writes the deletion even when it was removed during save", async () => {
  const initial = [original]
  const missing = [added.name]
  const submitted = [...initial, added]
  const gaps = resolveMissingAttachments(missing, [added.name])
  const prepared = await prepareDraftAttachments(submitted, initial, gaps.length > 0, encode)
  const current = [original]
  const beforeReceipt = await prepareDraftAttachments(current, initial, true, encode)
  assert.equal(beforeReceipt.saved, false)
  const replaced = confirmedDraftReplacement("draft", prepared)
  assert.equal(replaced, true)
  assert.deepEqual(await prepareDraftAttachments(current, submitted, !replaced, encode), {
    attachments: [await encode(original)],
    saved: true,
  })
  assert.equal(confirmedDraftReplacement(undefined, prepared), false)
})

test("saving only the body or failing to encode a replacement preserves missing originals", async () => {
  const initial = [original]
  const unchanged = await prepareDraftAttachments(initial, initial, true, encode)
  assert.equal(confirmedDraftReplacement("draft", unchanged), false)
  const failed = await prepareDraftAttachments([original, added], initial, false, async () => {
    throw new Error("file unavailable")
  })
  assert.equal(confirmedDraftReplacement("draft", failed), false)
})
