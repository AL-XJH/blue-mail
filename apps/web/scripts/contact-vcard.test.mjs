import assert from "node:assert/strict"
import { test } from "node:test"
import { contactsToVCard } from "../src/lib/contact-vcard.ts"

const person = { email: "one@example.org", name: "王,五;\\", note: "private" }

test("each contact gets its own card without private notes by default", () => {
  const cards = contactsToVCard([person, { email: "two@example.org", name: "", note: "" }])
  assert.equal(
    cards,
    "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:王\\,五\\;\\\\\r\nEMAIL:one@example.org\r\nEND:VCARD\r\n" +
      "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:two@example.org\r\nEMAIL:two@example.org\r\nEND:VCARD\r\n"
  )
  assert.equal(contactsToVCard([]), "")
})

test("multiline notes cannot add properties or forge another card", () => {
  const note = "a\r\nEND:VCARD\rBEGIN:VCARD\nEMAIL:b@example.org\u0000"
  const cards = contactsToVCard([{ ...person, note }], true)
  assert.ok(
    cards.endsWith("NOTE:a\\nEND:VCARD\\nBEGIN:VCARD\\nEMAIL:b@example.org\r\nEND:VCARD\r\n")
  )
})

test("continuation space counts toward the byte limit and UTF-8 stays intact", () => {
  const name = "中".repeat(24) + "🌟aé中".repeat(45)
  const cards = contactsToVCard([{ ...person, name }])
  const lines = cards.split("\r\n")
  assert.equal(Buffer.byteLength(lines[2]), 75)
  for (const line of lines) {
    assert.ok(Buffer.byteLength(line) <= 75)
    assert.equal(Buffer.from(line).toString(), line)
  }
  assert.equal(cards.replaceAll("\r\n ", "").split("\r\n")[2], "FN:" + name)
})
