import assert from "node:assert/strict"
import { test } from "node:test"
import { attachmentPreviewPolicy, prepareAttachmentPreview } from "./mail-attachment-preview"
import { MAX_TEXT_PREVIEW_BYTES } from "./mail-text-preview"

test("composer preview reads the selected namesake and never fetches or uploads it", async () => {
  let calls = 0
  const request = async () => {
    calls++
    return new Response()
  }
  for (const text of ["first", "第二份 <script>"]) {
    const file = new File([text], "文档.txt")
    const result = await prepareAttachmentPreview(file, new AbortController().signal, request)
    assert.equal(result.kind, "text")
    assert.equal(new TextDecoder().decode(result.bytes), text)
  }
  assert.equal(calls, 0)
})

test("the same type and size rules guard preview triggers and file reads", async () => {
  const signal = new AbortController().signal
  for (const file of [
    new File(["<svg/>"], "file.jpg", { type: "image/svg+xml" }),
    new File(["%PDF-x"], "file.pdf", { type: "text/html" }),
    new File(["x"], "file.zip"),
    new File([new Uint8Array(MAX_TEXT_PREVIEW_BYTES + 1)], "file.pdf", { type: "text/plain" }),
  ]) {
    const { previewable, tooLarge } = attachmentPreviewPolicy(file)
    assert.ok(!previewable || tooLarge)
    await assert.rejects(prepareAttachmentPreview(file, signal), /不支持预览/)
  }
  const image = { name: "test.png", type: "", size: 25 * 1024 * 1024 }
  assert.equal(attachmentPreviewPolicy(image).tooLarge, false)
  assert.equal(attachmentPreviewPolicy({ ...image, size: image.size + 1 }).tooLarge, true)
})

test("local image and PDF previews force allowed MIME and validate the PDF header", async () => {
  const signal = new AbortController().signal
  for (const [name, data, mime] of [
    ["scan.pdf", "leading bytes %PDF-1.4", "application/pdf"],
    ["photo.JPG", "image bytes", "image/jpeg"],
  ]) {
    const file = new File([data], name, { type: "application/octet-stream" })
    const result = await prepareAttachmentPreview(file, signal)
    assert.ok(result.kind !== "text")
    assert.equal(result.kind, name === "scan.pdf" ? "pdf" : "image")
    assert.equal(result.blob.type, mime)
    assert.equal(await result.blob.text(), data)
  }
  await assert.rejects(prepareAttachmentPreview(new File(["hello"], "scan.pdf"), signal), /PDF/)
})

test("remote previews still require a complete download and respect cancellation", async () => {
  const source = { href: "/attachment", name: "draft.txt", type: "text/plain", size: 3 }
  const options = { headers: { "Content-Disposition": "attachment" } }
  const controller = new AbortController()
  const read = (data: string) =>
    prepareAttachmentPreview(source, controller.signal, async () => new Response(data, options))
  await assert.rejects(read("ab"), /大小/)
  const result = await read("abc")
  assert.equal(result.kind, "text")
  assert.equal(new TextDecoder().decode(result.bytes), "abc")
  const pending = prepareAttachmentPreview(new File(["local"], "a.txt"), controller.signal)
  controller.abort()
  await assert.rejects(pending, { name: "AbortError" })
  await assert.rejects(read("abc"), { name: "AbortError" })
})
