import assert from "node:assert/strict"
import { test } from "node:test"
import {
  addedDraftFileNames,
  draftFilenameError,
  filenameStemEnd,
  renameDraftFile,
} from "./draft-file-name"
import { prepareDraftAttachments } from "./draft-attachments"
import { resolveMissingAttachments } from "./compose-types"

const file = new File(["content"], "image.png", { type: "image/png", lastModified: 1234 })

test("renaming the second of two screenshots changes only that draft upload", async () => {
  const other = new File(["another"], file.name, { type: file.type })
  const files = [other, file]
  const next = renameDraftFile(files, 1, file, "  新截图.png ")!
  assert.equal(next[0], other)
  assert.equal(next[1].type, file.type)
  assert.equal(next[1].lastModified, file.lastModified)
  assert.equal(file.name, "image.png")
  const draft = await prepareDraftAttachments(next, files, false, async (item) => ({
    filename: item.name,
    contentType: item.type,
    contentBase64: btoa(await item.text()),
  }))
  assert.deepEqual(
    draft.attachments?.map((item) => [item.filename, atob(item.contentBase64)]),
    [
      ["image.png", "another"],
      ["新截图.png", "content"],
    ]
  )
  assert.equal(renameDraftFile(next, 1, file, "stale.png"), undefined)
  assert.equal(renameDraftFile(next, 1, next[1], "新截图.png"), next)
  assert.equal(renameDraftFile(next, 1, next[1], file.name)?.[1], file)
})

test("renames cannot count existing attachments or unrelated uploads as replacements", () => {
  const missing = ["lost.png", "lost.png"]
  const originals = new Set([file])
  const other = new File(["different"], "other.png")
  const first = renameDraftFile([file, other], 0, file, "lost.png")!
  const second = renameDraftFile(first, 1, other, "lost.png")!
  assert.deepEqual(
    resolveMissingAttachments(missing, addedDraftFileNames(second, originals)),
    missing
  )
  const replacement = new File(["found"], "lost.png")
  const third = renameDraftFile([...second, replacement], 2, replacement, "found.png")!
  const fourth = renameDraftFile(third, 2, third[2], "found-again.png")!
  assert.deepEqual(resolveMissingAttachments(missing, addedDraftFileNames(fourth, originals)), [
    "lost.png",
  ])
})

test("filename validation preserves extensions and checks the UTF-8 storage boundary", () => {
  for (const bad of [
    "",
    ".",
    "..",
    "a/b.png",
    "a\\b.png",
    "a\u202eb.png",
    "\nfile.png",
    "a\0.png",
    "x\ud800.png",
    "a.exe",
    ".png",
    "图".repeat(66) + ".png",
  ]) {
    assert.ok(draftFilenameError(file, bad))
    assert.equal(renameDraftFile([file], 0, file, bad), undefined)
  }
  assert.equal(draftFilenameError(file, "图".repeat(65) + "a.png"), "")
  assert.equal(filenameStemEnd("archive.tar.gz"), "archive.tar".length)
  assert.equal(filenameStemEnd(".env"), 4)
  assert.equal(filenameStemEnd("LICENSE"), 7)
  assert.equal(draftFilenameError(new File([], "LICENSE"), "说明"), "")
})
