import assert from "node:assert/strict"
import { test } from "node:test"
import { signatureChanges, signatureCopy } from "../src/lib/signature-copy.ts"

const source = Object.freeze({
  id: "original",
  mailboxId: "work",
  name: "Work",
  content: "Regards,\n李",
  isDefault: true,
})

test("a signature copy retains the mailbox and text but never the default or original ID", () => {
  const draft = signatureCopy(source, [source])
  assert.deepEqual(draft, {
    id: null,
    name: "Work（副本）",
    mailboxId: "work",
    content: source.content,
    isDefault: false,
  })
  assert.equal(signatureCopy({ ...source, mailboxId: "" }, []).mailboxId, "")
})

test("numbering accounts for names outside the current page and case differences", () => {
  const items = Array.from({ length: 24 }, (_, i) => ({ ...source, name: String(i) }))
  items.push({ ...source, name: "work（副本）" }, { ...source, name: "WORK（副本 2）" })
  assert.equal(signatureCopy(source, items).name, "Work（副本 3）")
})

test("copy numbers fit even an 80-code-point source without splitting emoji", () => {
  const original = { ...source, name: "💌".repeat(80) }
  const items = [original]
  for (let n = 1; n <= 12; n++) {
    const copy = signatureCopy(original, items)
    assert.equal(Array.from(copy.name).length, 80)
    assert.equal(copy.name.isWellFormed(), true)
    assert.ok(copy.name.endsWith(n === 1 ? "（副本）" : "（副本 " + n + "）"))
    items.push(copy)
  }
})

test("a text edit never sends the previous default or mailbox back to the server", () => {
  assert.deepEqual(signatureChanges(source, { ...source, content: "Updated" }), {
    content: "Updated",
  })
  const latest = { ...source, mailboxId: "other", isDefault: false }
  const patch = signatureChanges(source, { ...source, name: "New" })
  assert.deepEqual({ ...latest, ...patch }, { ...latest, name: "New" })
})

test("explicit false and global binding survive partial updates, textarea normalization does not dirty text", () => {
  const original = { ...source, content: "a\r\nb" }
  assert.deepEqual(
    signatureChanges(original, { ...source, content: "a\nb", isDefault: false, mailboxId: "" }),
    {
      isDefault: false,
      mailboxId: "",
    }
  )
  assert.deepEqual(signatureChanges(source, signatureCopy(source, [])), {
    name: "Work（副本）",
    isDefault: false,
  })
})
