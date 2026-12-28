import assert from "node:assert/strict"
import { test } from "node:test"
import {
  matchesComposeMailbox,
  matchesDraft,
  matchesDraftContent,
  matchesSchedule,
  matchesSentMessage,
} from "./compose-receipts"

const sent = { id: "mail_1", mailboxId: "box" }

test("MIME subjects and literal query markers cannot bypass receipt checks", () => {
  const payload = {
    mailboxId: "box",
    to: ["a@example.org"],
    cc: [],
    bcc: [],
    text: "note",
    html: "",
    attachments: [],
  }
  const result = { ...sent, to: payload.to, cc: [], bodyText: payload.text }
  for (const [subject, decoded] of [
    ["value=?", "value=?"],
    ["Re: =?UTF-8?B?QQ==?= =?utf-8?Q?_B?=", "Re: A B"],
    ["=?UTF-8?Q?_A_?=", " A "],
  ]) {
    const request = { ...payload, subject }
    for (const actual of [subject, decoded, "other"]) {
      const receipt = { ...result, subject: actual }
      assert.equal(matchesSentMessage({ ...receipt, folder: "Sent" }, request), actual !== "other")
      assert.equal(
        matchesDraftContent({ ...receipt, folder: "Drafts", imapModseq: 1 }, request),
        actual !== "other"
      )
    }
  }
})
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
    subject: "  Hello  ",
    text: "message",
    html: "",
    attachments: [],
  }
  const result = {
    ...sent,
    folder: "Sent",
    subject: "  Hello  ",
    bodyText: "message",
    to: ["Alice@example.org"],
    cc: [],
    bcc: payload.bcc,
  }
  assert.ok(matchesSentMessage(result, payload))
  for (const change of [
    { folder: "Drafts" },
    { subject: "different" },
    { bodyText: "unrelated" },
    { bodyText: undefined },
    { to: ["other@example.org, <alice@example.org>"] },
    { bcc: ["<b@example.org> trailing"] },
  ]) {
    assert.equal(matchesSentMessage({ ...result, ...change }, payload), false)
  }
  assert.ok(
    matchesSentMessage({ ...result, subject: "(no subject)" }, { ...payload, subject: " " })
  )
  assert.ok(
    matchesSentMessage({ ...result, subject: "A" }, { ...payload, subject: "=?UTF-8?B?QQ==?=" })
  )
  assert.ok(matchesSentMessage(result, { ...payload, text: "", html: "<p>message</p>" }))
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

test("sent details must account for every attachment while the server fallback has no file metadata", () => {
  const payload = {
    mailboxId: "box",
    to: ["a@example.org"],
    cc: [],
    bcc: [],
    subject: "note",
    text: "body",
    html: "",
    attachments: ["YQ==", "YmM="].map((contentBase64) => ({
      filename: "a.txt",
      contentType: "text/plain",
      contentBase64,
    })),
  }
  const first = {
    id: "a",
    filename: "a.txt",
    messageId: sent.id,
    sizeBytes: 1,
    contentType: "text/plain",
    createdAt: "",
  }
  const second = { ...first, id: "b", sizeBytes: 2 }
  const result = {
    ...sent,
    to: payload.to,
    cc: [],
    subject: payload.subject,
    bodyText: payload.text,
    folder: "Sent",
    imapUid: 10,
    imapModseq: 13,
    hasAttachments: true,
    attachments: [second, first],
  }
  assert.ok(matchesSentMessage(result, payload))
  for (const attachments of [
    undefined,
    [],
    [first],
    [first, first],
    [first, { ...second, messageId: "other" }],
    [first, { ...second, sizeBytes: 3 }],
    [first, { ...second, filename: "b.txt" }],
  ]) {
    assert.equal(matchesSentMessage({ ...result, attachments }, payload), false)
  }
  assert.equal(matchesSentMessage(result, { ...payload, attachments: [] }), false)
  const noDetails = { ...result, attachments: undefined, hasAttachments: false }
  assert.equal(matchesSentMessage(noDetails, payload), false)
  assert.ok(matchesSentMessage({ ...noDetails, imapUid: 0, imapModseq: 0 }, payload))
})
