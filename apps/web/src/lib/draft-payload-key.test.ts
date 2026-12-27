import assert from "node:assert/strict"
import { test } from "node:test"
import type { DraftPayload } from "./api-types"
import { draftPayloadKey, draftPayloadKeyEquals } from "./draft-payload-key"

const basePayload: DraftPayload = {
  mailboxId: "mailbox-1",
  to: ["reader@example.com"],
  cc: [],
  bcc: [],
  subject: "Update",
  text: "Body",
  html: "<p>Body</p>",
}

test("draft payload comparison detects a changed sender address", () => {
  const original = draftPayloadKey({ ...basePayload, from: "team@example.com" }, "draft-1")
  const changed = draftPayloadKey({ ...basePayload, from: "owner@example.com" }, "draft-1")

  assert.equal(draftPayloadKeyEquals(changed, original), false)
})

test("draft payload comparison treats an omitted sender as the default sender", () => {
  const omitted = draftPayloadKey(basePayload, "draft-1")
  const empty = draftPayloadKey({ ...basePayload, from: "" }, "draft-1")

  assert.equal(draftPayloadKeyEquals(empty, omitted), true)
})

test("draft snapshots detect equal-length body edits and changes in delivery headers", () => {
  const saved = draftPayloadKey(basePayload, "draft")
  assert.equal(draftPayloadKeyEquals(saved, null), false)
  assert.equal(draftPayloadKeyEquals(draftPayloadKey(basePayload, "copy"), saved), false)
  for (const change of [
    { text: "Edit" },
    { html: "<b>Body</b>" },
    { subject: "update" },
    { mailboxId: "other" },
    { clientToken: "created" },
    { inReplyTo: "parent" },
    { references: "thread" },
    { to: ["other@example.com"] },
    { cc: basePayload.to },
    { bcc: basePayload.to },
  ]) {
    const changed = draftPayloadKey({ ...basePayload, ...change }, "draft")
    assert.equal(draftPayloadKeyEquals(changed, saved), false, JSON.stringify(change))
  }
})

test("draft snapshots preserve address order and duplicates across edits and token rotation", () => {
  const payload = { ...basePayload, clientToken: "old", bcc: ["a@x.com", "b@x.com", "a@x.com"] }
  const saved = draftPayloadKey(payload, "id")
  const copy = {
    ...payload,
    bcc: [...payload.bcc],
    clientToken: "new",
    inReplyTo: "",
    references: "",
  }
  assert.ok(draftPayloadKeyEquals(draftPayloadKey(copy, "id"), saved))
  payload.bcc.sort()
  assert.equal(draftPayloadKeyEquals(draftPayloadKey(payload, "id"), saved), false)
  copy.bcc.pop()
  assert.equal(draftPayloadKeyEquals(draftPayloadKey(copy, "id"), saved), false)
})
