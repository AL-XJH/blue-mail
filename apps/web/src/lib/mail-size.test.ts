import assert from "node:assert/strict"
import { test } from "node:test"
import { planAttachmentAdditions } from "./mail-size.js"

test("consecutive attachment intake uses the files accepted by the prior event", () => {
  const first = { name: "first", size: 5 }
  const second = { name: "second", size: 4 }
  const third = { name: "third", size: 4 }
  const limits = { maxCount: 3, maxFileBytes: 8, maxTotalBytes: 12 }

  const initial = planAttachmentAdditions([], [first], limits)
  const next = planAttachmentAdditions(initial.files, [second], limits)
  const last = planAttachmentAdditions(next.files, [third], limits)

  assert.deepEqual(initial.files, [first])
  assert.deepEqual(next.files, [first, second])
  assert.deepEqual(last.files, [first, second])
  assert.equal(last.blockedByTotal, 1)
})

test("consecutive attachment intake enforces count and per-file limits", () => {
  const first = { name: "first", size: 2 }
  const second = { name: "second", size: 2 }
  const tooLarge = { name: "large", size: 9 }
  const limits = { maxCount: 1, maxFileBytes: 8, maxTotalBytes: 20 }

  const initial = planAttachmentAdditions([], [first], limits)
  const next = planAttachmentAdditions(initial.files, [second, tooLarge], limits)

  assert.deepEqual(next.files, [first])
  assert.equal(next.blockedByCount, 1)
  assert.equal(next.blockedBySize, 1)
})
