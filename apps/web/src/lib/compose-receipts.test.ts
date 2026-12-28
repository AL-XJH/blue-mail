import assert from "node:assert/strict"
import { test } from "node:test"
import {
  matchesComposeMailbox,
  matchesDraft,
  matchesSchedule,
  matchesSentMessage,
} from "./compose-receipts"

const sent = { id: "mail_1", mailboxId: "box" }
test("a missing or unrelated send response cannot confirm delivery", () => {
  for (const result of [null, undefined, { ...sent, id: "  " }, { ...sent, mailboxId: "another" }])
    assert.equal(matchesComposeMailbox(result, "box"), false)
  assert.equal(matchesComposeMailbox(sent, "box"), true)
})

test("only a matching draft with a usable version can advance the save baseline", () => {
  const draft = { ...sent, folder: "Drafts", imapModseq: 0 }
  assert.equal(matchesDraft(draft, "box"), true)
  assert.equal(matchesDraft(draft, "box", "mail_1"), true)
  for (const result of [
    null,
    { ...draft, id: "mail_2" },
    { ...draft, folder: "Trash" },
    { ...draft, imapModseq: -1 },
    { ...draft, imapModseq: NaN },
  ])
    assert.equal(matchesDraft(result, "box", "mail_1"), false)
})

test("only a live schedule for the same time and draft can confirm a row", () => {
  const payload = {
    mailboxId: "box",
    to: ["a@example.org"],
    draftId: "draft",
    subject: "  明天开会  ",
    text: "  hello\t\nworld  ",
    html: "",
    sendAt: "2030-01-01T10:00:00.000Z",
  }
  const row = {
    ...payload,
    id: "sched_1",
    subject: "明天开会",
    snippet: "hello world",
    sendAt: "2030-01-01T10:00:00Z",
    status: "pending" as const,
  }
  assert.equal(matchesSchedule(row, payload), true)
  assert.equal(matchesSchedule({ ...row, status: "sending" }, payload), true)
  assert.equal(matchesSchedule(undefined, payload), false)
  assert.equal(matchesSchedule({ ...row, subject: "已修改" }, payload), false)
  assert.equal(matchesSchedule({ ...row, snippet: "changed" }, payload), false)
  assert.equal(
    matchesSchedule({ ...row, subject: "(no subject)" }, { ...payload, subject: " " }),
    true
  )
  const long = "📨".repeat(159) + "  end"
  assert.equal(
    matchesSchedule(
      { ...row, subject: payload.subject, snippet: "📨".repeat(159) + " …" },
      { ...payload, text: long }
    ),
    true
  )
  assert.equal(matchesSchedule(row, { ...payload, text: "", html: "<p>hello world</p>" }), true)
  assert.equal(matchesSchedule({ ...row, status: "canceled" }, payload), false)
  assert.equal(matchesSchedule({ ...row, draftId: undefined }, payload), false)
  assert.equal(matchesSchedule({ ...row, sendAt: "2030-01-01T10:01:00Z" }, payload), false)
})

test("immediate send receipts must match each recipient field after server normalization", () => {
  const payload = {
    mailboxId: "box",
    to: ["Alice <Alice@EXAMPLE.ORG>", "alice@example.org"],
    cc: [],
    bcc: ["b@example.org"],
  }
  const result = { ...sent, to: ["Alice@example.org"], cc: [], bcc: payload.bcc }
  assert.ok(matchesSentMessage(result, payload))
  assert.ok(matchesSentMessage({ ...result, bcc: undefined }, { ...payload, bcc: [] }))
  assert.equal(matchesSentMessage({ ...result, bcc: undefined }, payload), false)
  assert.equal(matchesSentMessage({ ...result, to: payload.bcc }, payload), false)
  assert.equal(matchesSentMessage({ ...result, cc: payload.bcc, bcc: [] }, payload), false)
  assert.equal(matchesSentMessage(undefined, payload), false)
})

test("only single URL-safe message IDs can authorize follow-up operations", () => {
  for (const id of [".", "..", " mail", "mail/2", "mail?query", "mail#part", "mail%20"]) {
    assert.equal(matchesComposeMailbox({ ...sent, id }, "box"), false)
  }
  assert.ok(matchesComposeMailbox({ ...sent, id: "mail_a-0_B" }, "box"))
})
