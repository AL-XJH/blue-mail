import assert from "node:assert/strict"
import { test } from "node:test"
import {
  composeSignatureText,
  messageComposeMailboxId,
  resolveComposeMailboxId,
} from "./compose-types"

test("cached signatures require current permission and the selected sender or global scope", () => {
  const work = { mailboxId: "work", content: "Work signature", isDefault: true }
  const global = { ...work, mailboxId: "", content: "Global" }
  assert.equal(composeSignatureText("work", true, work), work.content)
  assert.equal(composeSignatureText("other", true, global), global.content)
  assert.equal(composeSignatureText("other", true, work), "")
  assert.equal(composeSignatureText("work", true, { ...work, isDefault: false }), "")
  for (const signature of [work, global]) {
    assert.equal(composeSignatureText("work", false, signature), "")
    assert.equal(composeSignatureText(undefined, true, signature), "")
  }
})

const sendable = [{ id: "primary" }, { id: "work" }]

test("reply from an aggregate view prefers the original message's sendable mailbox", () => {
  assert.equal(resolveComposeMailboxId(sendable, "", "work"), "work")
  assert.equal(resolveComposeMailboxId(sendable, "primary", "work"), "primary")
})

test("shared or missing mailboxes are never selected as senders", () => {
  assert.equal(resolveComposeMailboxId(sendable, "", "shared"), "primary")
  assert.equal(resolveComposeMailboxId(sendable, "removed", "work"), "work")
  assert.equal(resolveComposeMailboxId([], "removed", "shared"), undefined)
})

test("an external reply or forward uses the linked sender even with another sidebar mailbox", () => {
  const source = { mailboxId: "work", externalAccountId: "imap" }
  const account = { id: "imap", mailboxId: "work" }
  assert.equal(messageComposeMailboxId(sendable, "primary", source, account), "work")
  assert.equal(messageComposeMailboxId(sendable, "", source, account), "work")
  assert.equal(messageComposeMailboxId(sendable, "primary", { mailboxId: "work" }, null), "primary")
  for (const unavailable of [
    null,
    undefined,
    { ...account, id: "other" },
    { ...account, mailboxId: "primary" },
  ]) {
    assert.throws(
      () => messageComposeMailboxId(sendable, "primary", source, unavailable),
      /发件邮箱/
    )
  }
  assert.throws(
    () => messageComposeMailboxId([sendable[0]], "primary", source, account),
    /发件邮箱/
  )
  assert.throws(
    () => messageComposeMailboxId(sendable, "primary", { mailboxId: "work" }, undefined),
    /发件邮箱/
  )
})
