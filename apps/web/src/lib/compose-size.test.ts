import assert from "node:assert/strict"
import { test } from "node:test"
import { composeSizeProblem } from "./compose-size"
import { estimatedMIMEBytes, MAX_TOTAL_ATTACHMENT_BYTES } from "./mail-size"

const body = { text: "这是预览 🐳", html: "<p>这是预览 🐳</p>" }

test("forwarded file warnings update as the user fixes each limit", () => {
  const oversized = { size: MAX_TOTAL_ATTACHMENT_BYTES }
  const files = [oversized, { size: 2 }, { size: 3 }]
  assert.deepEqual(composeSizeProblem([...files, ...Array(19).fill({ size: 0 })], body, 2, 100), {
    kind: "count",
    excess: 2,
  })
  assert.deepEqual(composeSizeProblem(files, body, 2, 100), { kind: "file-size", excess: 2 })
  assert.deepEqual(composeSizeProblem(files, body, 0, 100), { kind: "total-size", excess: 5 })
  assert.equal(composeSizeProblem(files.slice(1), body, 3, 100000), null)
})

test("encoded size accounts for the UTF-8 body and attachment line wraps even when raw bytes fit", () => {
  const files = [{ size: 58 }]
  const limit = estimatedMIMEBytes(files, body.text, body.html)
  assert.equal(composeSizeProblem(files, body, 58, limit), null)
  assert.deepEqual(composeSizeProblem(files, body, 58, limit - 1), {
    kind: "message-size",
    excess: 1,
  })
  assert.equal(composeSizeProblem([{ size: 57 }], body, 58, limit - 1), null)
  assert.equal(composeSizeProblem(files, { text: "", html: "" }, 58, limit - 1), null)
})
