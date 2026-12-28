import { DraftRevision } from "./draft-revision"
import type { DraftPayload } from "./api-types"
import assert from "node:assert/strict"
import { test } from "node:test"
import { ApiError } from "./ui-errors"
import { resolveMissingAttachments } from "./compose-types"
import {
  confirmedDraftReplacement,
  draftAttachmentTarget,
  isIncompleteDraftCopy,
  prepareDraftAttachments,
  prepareDraftSave,
  removeDraftFiles,
  savePreparedDraft,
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

test("undo removes only one namesake and restores the untouched draft snapshot without upload", async () => {
  const other = new File(["different"], original.name)
  const files = [original, other, added]
  const change = removeDraftFiles(files, 1)!
  assert.equal(change.removed[0], other)
  assert.equal(change.remaining[0], original)
  assert.equal(change.remaining[1], added)
  const restored = change.undo(change.remaining)!
  assert.equal(restored, files)
  assert.equal(restored[1], other)
  assert.deepEqual(await prepareDraftAttachments(restored, files, true, encode), { saved: true })
  assert.equal(change.undo([...change.remaining, other]), undefined)
  assert.equal(change.undo([]), undefined)
  for (const index of [-1, 0.5, 3, NaN]) assert.equal(removeDraftFiles(files, index), undefined)
  assert.equal(removeDraftFiles([], "all"), undefined)
})

test("undo after clearing and saving attachments reuploads exact contents in order", async () => {
  const files = [added, original]
  const change = removeDraftFiles(files, "all")!
  assert.deepEqual(change.remaining, [])
  assert.equal(change.removed, files)
  assert.deepEqual(await prepareDraftAttachments(change.remaining, files, false, encode), {
    saved: true,
    attachments: [],
  })
  const restored = change.undo(change.remaining)!
  assert.deepEqual(await prepareDraftAttachments(restored, change.remaining, false, encode), {
    saved: true,
    attachments: [await encode(added), await encode(original)],
  })
  assert.deepEqual(await prepareDraftAttachments(change.remaining, files, true, encode), {
    saved: false,
  })
})

test("oversized forwarded groups preserve the body without encoding or replacing server files", async () => {
  let reads = 0
  const read = (file: File) => {
    reads++
    return encode(file)
  }
  const previous = [original]
  for (const files of [Array<File>(21).fill(added), [{ size: 45 * 1024 * 1024 } as File, added]]) {
    const result = await prepareDraftAttachments(files, previous, false, read)
    assert.deepEqual(result, { saved: false, overLimit: true })
  }
  assert.deepEqual(await prepareDraftAttachments(previous, previous, false, read, 1), {
    saved: true,
  })
  assert.deepEqual(await prepareDraftAttachments([added], previous, false, read, 1), {
    saved: false,
    overLimit: true,
  })
  assert.equal(reads, 0)
  const retry = await prepareDraftAttachments([added], previous, false, read, added.size)
  assert.deepEqual(retry, { saved: true, attachments: [await encode(added)] })
  assert.equal(reads, 1)
})

const draftText = {
  mailboxId: "box",
  to: [],
  cc: [],
  bcc: [],
  text: "keep this",
  html: "",
  subject: "subject",
  clientToken: "draft-token",
}
const savedText = {
  ...draftText,
  id: "draft",
  folder: "Drafts",
  bodyText: draftText.text,
  imapModseq: 12,
}
const tooBig = new ApiError(413, "encoded draft too large")

test("a 413 retries just the draft text with the same token or revision and confirms preserved IDs", async () => {
  const prepared = await prepareDraftAttachments([added], undefined, false, encode)
  for (const id of ["", "draft"]) {
    const revision = id ? new DraftRevision(11, ["existing"]) : new DraftRevision()
    const base = id ? { ...draftText, baseModseq: 11 } : draftText
    const requests: DraftPayload[] = []
    const result = await savePreparedDraft(base, prepared, (payload) => {
      requests.push(payload)
      return revision.save(
        async () => {
          if (payload.attachments) throw tooBig
          const existing = {
            id: "existing",
            messageId: "draft",
            filename: "one.txt",
            sizeBytes: 3,
            contentType: "text/plain",
            createdAt: "",
          }
          return { ...savedText, attachments: id ? [existing] : [] }
        },
        payload,
        id
      )
    })
    assert.deepEqual(requests, [{ ...base, attachments: prepared.attachments }, base])
    assert.equal("attachments" in requests[1], false)
    assert.equal(revision.confirmedVersion, 12)
    assert.deepEqual(result.prepared, { saved: false, overLimit: true })
    assert.equal(confirmedDraftReplacement(id, result.prepared), false)
    assert.equal(prepared.saved, true)
  }
})

test("a text-only fallback cannot confirm another window's changed attachment set", async () => {
  const revision = new DraftRevision(11, ["existing"])
  const prepared = await prepareDraftAttachments([added], undefined, false, encode)
  await assert.rejects(
    savePreparedDraft(draftText, prepared, (payload) =>
      revision.save(
        async () => {
          if (payload.attachments) throw tooBig
          return savedText
        },
        payload,
        "draft"
      )
    ),
    /附件/
  )
  assert.equal(revision.requiresCopy, true)
})

test("autosave never loops on 413 or bypasses a conflict, canceled save, or empty upload", async () => {
  const upload = await prepareDraftAttachments([added], undefined, false, encode)
  for (const [base, prepared, error, expected] of [
    [draftText, upload, tooBig, 2],
    [draftText, upload, new ApiError(409, "conflict"), 1],
    [draftText, upload, new TypeError("connection lost"), 1],
    [draftText, upload, new ApiError(403, "permission"), 1],
    [draftText, await prepareDraftAttachments([], [added], false, encode), tooBig, 1],
    [draftText, { saved: false }, tooBig, 1],
    [{ ...draftText, subject: "", text: "" }, upload, tooBig, 1],
  ] as const) {
    let calls = 0
    await assert.rejects(
      savePreparedDraft(base, prepared, async () => {
        calls++
        throw error
      }),
      error
    )
    assert.equal(calls, expected)
  }
  let permitted = true
  let writes = 0
  await assert.rejects(
    savePreparedDraft(draftText, upload, async () => {
      if (!permitted) throw new Error("closed")
      writes++
      permitted = false
      throw tooBig
    }),
    /closed/
  )
  assert.equal(writes, 1)
})

const body: DraftPayload = {
  ...draftText,
  subject: "note",
  text: "edited",
  html: "",
  baseModseq: 7,
}

test("a rejected MIME upload can save the body at the original version without replacing files", async () => {
  const revision = new DraftRevision(7, ["original"])
  const prepared = await prepareDraftAttachments([added], [original], false, encode)
  const calls: DraftPayload[] = []
  const result = await savePreparedDraft(body, prepared, (payload) => {
    calls.push(payload)
    return revision.save(
      async () => {
        if (payload.attachments) throw new ApiError(413, "too large")
        return {
          ...body,
          id: "draft",
          mailboxId: "box",
          folder: "Drafts",
          bodyText: body.text,
          imapModseq: 8,
          attachments: [
            {
              id: "original",
              createdAt: "",
              messageId: "draft",
              filename: original.name,
              sizeBytes: original.size,
              contentType: "text/plain",
            },
          ],
        }
      },
      payload,
      "draft"
    )
  })
  assert.deepEqual(calls, [{ ...body, attachments: [await encode(added)] }, body])
  assert.equal(revision.confirmedVersion, 8)
  assert.equal(result.saved.bodyText, body.text)
  assert.deepEqual(result.prepared, { saved: false, overLimit: true })
  assert.equal(confirmedDraftReplacement("draft", result.prepared), false)
})

test("body fallback is bounded, checks access again and never retries uncertain or empty uploads", async () => {
  const upload = await prepareDraftAttachments([added], undefined, false, encode)
  for (const status of [403, 409, 413, 500]) {
    for (const prepared of [upload, { saved: true, attachments: [] }, { saved: false }]) {
      let checks = 0
      const retry = status === 413 && prepared === upload
      await assert.rejects(
        savePreparedDraft(body, prepared, async () => {
          if (++checks === 2) throw new Error("access revoked")
          throw new ApiError(status, "rejected")
        }),
        (error) =>
          retry
            ? error instanceof Error && error.message === "access revoked"
            : error instanceof ApiError && error.status === status
      )
      assert.equal(checks, retry ? 2 : 1)
    }
  }
})

test("delivery encoding is reusable only for the exact file snapshot after draft protections", async () => {
  const files = [original]
  const delivery = { files, attachments: [await encode(original)] }
  let reads = 0
  const read = async (file: File) => {
    reads++
    return encode(file)
  }
  const prepare = (current: File[], saved?: File[], missing = false, limit = 0) =>
    prepareDraftAttachments(current, saved, missing, read, limit, delivery)
  assert.deepEqual(await prepare(files, files), { saved: true })
  assert.deepEqual(await prepare(files, undefined, true), { saved: false })
  assert.deepEqual(await prepare(files, undefined, false, 1), { saved: false, overLimit: true })
  assert.equal((await prepare(files)).attachments, delivery.attachments)
  assert.equal(reads, 0)
  const namesake = new File(["two"], original.name)
  assert.deepEqual((await prepare([namesake])).attachments, [await encode(namesake)])
  assert.equal(reads, 1)
  assert.deepEqual(
    (await prepareDraftAttachments(files, undefined, false, read)).attachments,
    delivery.attachments
  )
  assert.equal(reads, 2)
})
