import assert from "node:assert/strict"
import { test } from "node:test"
import { splitEmails } from "./compose-recipients"
import {
  planMailDeletion,
  selectedBulkFolder,
  allowMessageSender,
  distinctReplyTo,
  extractAddress,
  filterMailAttachments,
  indexMailAttachments,
  inlineImageSources,
  mailLabelMembership,
  readerAddressInput,
  replyRecipients,
  replySelfAddresses,
  sameEmailAddress,
  selectedSenderDraft,
} from "./mail-format"

test("bulk restore actions follow selected rows across folders in starred and label results", () => {
  const rows = ["Inbox", "Archive", "Archives", "Spam", "Junk", "Trash", "回收站"].map(
    (folder) => ({ id: folder, folder })
  )
  assert.equal(selectedBulkFolder(rows, ["Archive", "Archives"]), "Archive")
  assert.equal(selectedBulkFolder(rows, ["Spam", "Junk"]), "Spam")
  assert.equal(selectedBulkFolder(rows, ["Trash"]), "Trash")
  for (const ids of [
    [],
    ["回收站"],
    ["Inbox"],
    ["Trash", "Archive"],
    ["Spam", "Inbox"],
    ["Archive", "missing"],
  ]) {
    assert.equal(selectedBulkFolder(rows, ids), "")
  }
})

test("attachment filters match literal filename terms in any order and retain delivery order", () => {
  const msg = { id: "mail", externalAccountId: "external" }
  const files = ["报告 [Q1].ＰＤＦ", "报告 [Q2].pdf", "报告 [q1].csv", "报告 [q1].pdf"].map(
    (filename, i) => ({
      filename,
      id: String(i),
      messageId: msg.id,
      contentType: "application/octet-stream",
      sizeBytes: 1,
      createdAt: "",
    })
  )
  assert.deepEqual(filterMailAttachments(msg, files, "  .PDF　[q1]  报告 "), {
    matches: [files[0], files[3]],
    invalidCount: 0,
    total: 4,
  })
  assert.deepEqual(filterMailAttachments(msg, files, "   ").matches, files)
  assert.deepEqual(filterMailAttachments(msg, files, ".*").matches, [])
})

test("repeated filename searches only index verified files in this message snapshot", () => {
  const msg = { id: "mail" }
  const file = {
    filename: "邮件 Ａ.PDF",
    messageId: msg.id,
    id: "a",
    contentType: "application/pdf",
    sizeBytes: 8,
    createdAt: "",
  }
  const valid = { ...file, id: "b" }
  const other = { ...file, messageId: "other", id: "c" }
  const index = indexMailAttachments(msg, [file, valid, other, { ...file, filename: "other" }])
  assert.equal(index.invalidCount, 3)
  assert.deepEqual(index.match("a.pdf 邮件"), [valid])
  assert.deepEqual(index.match("other"), [])
  assert.deepEqual(index.match(""), [valid])
  assert.deepEqual(indexMailAttachments({ id: "other" }, [file, valid, other]).match("pdf"), [
    other,
  ])
})

test("attachment filters keep metadata warnings visible even without a match", () => {
  const file = {
    filename: "report.pdf",
    id: "a",
    messageId: "mail",
    contentType: "application/pdf",
    sizeBytes: 1,
    createdAt: "",
  }
  const files = [file, { ...file, messageId: "other" }, { ...file, id: ".." }]
  for (const query of ["", "pdf", "absent"]) {
    assert.deepEqual(filterMailAttachments({ id: "mail" }, files, query), {
      total: 1,
      invalidCount: 2,
      matches: query === "absent" ? [] : [file],
    })
  }
})

test("invalid image metadata cannot break the reader or hide valid sibling images", () => {
  const image = {
    id: "1.2",
    messageId: "m",
    filename: "photo.png",
    contentId: " Photo ",
    contentType: "image/png; name=photo.png",
    sizeBytes: 3,
    createdAt: "",
  }
  const attachments = [
    null,
    { ...image, id: "2", contentId: 42 },
    { ...image, id: "3", contentType: {} },
    { ...image, id: "\ud800" },
    image,
  ] as unknown as (typeof image)[]
  const message = { id: "m", externalAccountId: "imap", attachments }
  const href = "/api/mail/external-accounts/imap/attachments/m/1.2?inline=1"
  assert.deepEqual({ ...inlineImageSources(message) }, { Photo: href, photo: href })
  // A broken optional CID does not prevent a normal download.
  assert.deepEqual(filterMailAttachments(message, attachments, ""), {
    matches: [attachments[1], image],
    invalidCount: 3,
    total: 2,
  })
  for (const externalAccountId of ["..", "\udc00"]) {
    const invalid = { ...message, externalAccountId }
    assert.deepEqual({ ...inlineImageSources(invalid) }, {})
    assert.equal(filterMailAttachments(invalid, attachments, "").total, 0)
  }
})

test("a non-array attachment listing does not interrupt message rendering", () => {
  const attachments = {} as unknown as []
  const message = { id: "m", attachments }
  assert.deepEqual({ ...inlineImageSources(message) }, {})
  assert.deepEqual(filterMailAttachments(message, attachments, ""), {
    matches: [],
    invalidCount: 1,
    total: 0,
  })
})

test("mixed selections isolate the confirmed trash messages, including external mirrors", () => {
  const rows = [
    { id: "1", folder: "Inbox" },
    { id: "2", folder: "Trash" },
    { id: "3", folder: "外部 · Work · Deleted Items" },
    { id: "4", folder: "账单 · 已删除" },
  ]
  assert.deepEqual(planMailDeletion(rows, ["1", "2", "3", "4"]), {
    permanent: ["2", "3"],
    move: ["1", "4"],
  })
  assert.deepEqual(planMailDeletion(rows, ["3", "3"]), { permanent: ["3"], move: [] })
  assert.deepEqual(planMailDeletion(rows, ["4", "gone"]), { permanent: [], move: ["4"] })
})

const self = replySelfAddresses("Me <ME@example.org>", "alias@example.org")

test("reader address copies round-trip through compose without splitting UTF-8 mailboxes", () => {
  const addresses = [
    "、sales@example.org",
    "一，二@example.org",
    "a；b@example.org",
    "c@example.org",
  ]
  const copied = readerAddressInput(addresses)
  assert.ok(copied)
  assert.deepEqual(splitEmails(copied).map(extractAddress), addresses)
  assert.equal(readerAddressInput([addresses[0]]), "<、sales@example.org>")
  assert.equal(readerAddressInput([addresses[3]]), addresses[3])
})

test("reader refuses ambiguous addresses instead of expanding one item into two recipients", () => {
  assert.equal(readerAddressInput([]), undefined)
  for (const invalid of [
    "",
    "<a@b.org>",
    "a@b.org c@d.org",
    "a@b.org、c@d.org",
    "a@b.org\r\nBcc: c@d.org",
  ]) {
    assert.equal(readerAddressInput(["first@example.org", invalid]), undefined)
  }
})

test("quoted, commented and MIME-encoded display names cannot redirect a reply", () => {
  for (const replyTo of [
    '"Team, \\"West\\" <old@example.org>" <actual@example.org>',
    "=?UTF-8?Q?=3Cold=40example.org=3E?= <actual@example.org>",
    "Team (formerly (HQ) <old@example.org>) <actual@example.org>",
    "actual@example.org (formerly <old@example.org>)",
    "actual@example.org, Other <old@example.org>",
  ]) {
    assert.equal(extractAddress(replyTo), "actual@example.org")
    assert.equal(distinctReplyTo(replyTo, "sender@example.org"), "actual@example.org")
    const mail = { from: "sender@example.org", replyTo, to: ["me@example.org"], cc: [replyTo] }
    assert.deepEqual(replyRecipients(mail, self, true), { to: "actual@example.org", cc: "" })
  }
})

test("reader shows only a distinct and usable Reply-To mailbox", () => {
  const sender = "sender@example.org"
  for (const header of [
    undefined,
    "",
    "Team <SENDER@EXAMPLE.ORG >",
    "Team",
    "<broken",
    "<<a@b.org>>",
  ]) {
    assert.equal(distinctReplyTo(header, sender), undefined)
  }
  assert.equal(
    distinctReplyTo("Support <Sales+Team@example.org>", sender),
    "Sales+Team@example.org"
  )
})

test("reply to a sent message with only Cc promotes one visible recipient", () => {
  const sent = {
    from: "me@example.org",
    to: ["ALIAS@example.org"],
    cc: ["Ann <Ann@example.org>", "ann@example.org", "Bob@example.org"],
    bcc: ["hidden@example.org"],
  }
  assert.deepEqual(replyRecipients(sent, self, false), { to: "Ann@example.org", cc: "" })
  assert.deepEqual(replyRecipients(sent, self, true), {
    to: "Ann@example.org",
    cc: "Bob@example.org",
  })
  assert.deepEqual(replyRecipients({ ...sent, cc: [] }, self, true), {
    to: sent.from,
    cc: "",
  })
})

test("reply-all prefers Reply-To and deduplicates across and within To and Cc", () => {
  const mail = {
    from: "sender@example.org",
    replyTo: "Support <Help@example.org>",
    to: ["help@example.org", "a@example.org", "A@example.org"],
    cc: ["me@example.org", "A@example.org", "b@example.org", "B@example.org"],
  }
  assert.deepEqual(replyRecipients(mail, self, true), {
    to: "Help@example.org, a@example.org",
    cc: "b@example.org",
  })
  assert.deepEqual(replyRecipients(mail, self, false), { to: "Help@example.org", cc: "" })
})

test("mail addresses compare case-insensitively after trimming", () => {
  assert.equal(sameEmailAddress(" Person@Example.org ", "person@example.org"), true)
  assert.equal(sameEmailAddress("person@example.org", "other@example.org"), false)
})

test("label membership matches exact IDs or normalized names across mailboxes", () => {
  const hasLabel = mailLabelMembership([{ id: "work", name: " Team ", color: "blue" }])
  assert.ok(hasLabel({ id: "work", name: "Renamed" }))
  assert.ok(hasLabel({ id: "other", name: "TEAM" }))
  assert.ok(!hasLabel({ id: "other", name: "Teams" }))
  assert.ok(!mailLabelMembership(undefined)({ id: "work", name: "Team" }))
})

test("one reply target cannot expand into multiple compose recipients", () => {
  for (const separator of [" ", "\t", "，", "、", "；", ",", ";"]) {
    const replyTo = "Support <one@example.org" + separator + "two@example.org>"
    const mail = { from: "sender@example.org", replyTo, to: ["me@example.org"], cc: [] }
    assert.equal(distinctReplyTo(replyTo, mail.from), undefined)
    for (const all of [false, true]) {
      assert.throws(() => replyRecipients(mail, self, all), /回复地址/)
    }
  }
})

test("reply-all validates each included To and Cc entry without blocking a plain reply", () => {
  const sender = "sender@example.org"
  for (const field of ["to", "cc"]) {
    const mail = { from: sender, to: [], cc: [], [field]: ["one@example.org two@example.org"] }
    assert.deepEqual(replyRecipients(mail, self, false), { to: sender, cc: "" })
    assert.throws(() => replyRecipients(mail, self, true), /回复地址/)
  }
})

test("reply preserves a single UTF-8 address containing compose separators in its local part", () => {
  const mail = {
    from: "sender@example.org",
    replyTo: "Sales <一，二@example.org>",
    to: ["me@example.org", "、team@example.org"],
    cc: ["一，二@example.org", "一；二@example.org"],
  }
  assert.equal(distinctReplyTo(mail.replyTo, mail.from), "<一，二@example.org>")
  assert.deepEqual(replyRecipients(mail, self, false), { to: "<一，二@example.org>", cc: "" })
  assert.deepEqual(replyRecipients(mail, self, true), {
    to: "<一，二@example.org>, <、team@example.org>",
    cc: "<一；二@example.org>",
  })
})

test("reply-all detects self and duplicates without losing a distinct final sigma", () => {
  const mail = {
    from: "ΟΣ@example.org",
    to: ["οσ@example.org", "i@example.org"],
    cc: ["ος@example.org"],
  }
  assert.deepEqual(replyRecipients(mail, replySelfAddresses("İ@example.org"), true), {
    to: mail.from,
    cc: mail.cc[0],
  })
})

test("allowing a sender never creates a global rule or uses a display name", async () => {
  const owned = [{ id: "box" }]
  const message = { mailboxId: "box", from: "", fromName: "other@example.org" }
  let calls = 0
  const create = async () => {
    calls++
    return assert.fail()
  }
  await assert.rejects(allowMessageSender(message, owned, create), /发件人/)
  for (const mailboxId of [undefined, "", "shared"]) {
    const row = { ...message, mailboxId, from: "sender@example.org" }
    await assert.rejects(allowMessageSender(row, owned, create), /邮箱/)
  }
  assert.equal(calls, 0)
})

test("allow sender validates both address and mailbox in the operation receipt", async () => {
  const owned = [{ id: "box" }]
  const message = { mailboxId: "box", from: '"Alias <other@example.org>" <Sender@example.org>' }
  const rule = { id: "r", mailboxId: "box", email: "sender@example.org", reason: "", createdAt: "" }
  const result = await allowMessageSender(message, owned, async (request) => {
    assert.deepEqual(request, { mailboxId: "box", email: "Sender@example.org", reason: "" })
    return rule
  })
  assert.equal(result, rule)
  for (const change of [{ id: "" }, { mailboxId: "" }, { email: "other@example.org" }]) {
    await assert.rejects(
      allowMessageSender(message, owned, async () => ({ ...rule, ...change })),
      /白名单/
    )
  }
})

test("single replies stop reading group headers once a non-self target is known", () => {
  const mail = {
    from: "Me <me@example.org>",
    replyTo: "Support <help@example.org>",
    get to(): string[] {
      return assert.fail("Reply-To already provides the only target")
    },
    get cc(): string[] {
      return assert.fail("a To target was available")
    },
  }
  assert.deepEqual(replyRecipients(mail, self, false), { to: "help@example.org", cc: "" })
  const recipients = ["alias@example.org", "Ann <ann@example.org>", "other@example.org"]
  Object.defineProperty(recipients, 2, { get: () => assert.fail("read past the first target") })
  assert.deepEqual(
    replyRecipients(
      {
        from: mail.from,
        to: recipients,
        get cc() {
          return mail.cc
        },
      },
      self,
      false
    ),
    { to: "ann@example.org", cc: "" }
  )
  assert.deepEqual(replyRecipients({ from: mail.from, to: [], cc: recipients }, self, false), {
    to: "ann@example.org",
    cc: "",
  })
})

test("selected senders go only to Bcc in page order with no thread or original recipients", () => {
  const base = {
    id: "a",
    mailboxId: "box",
    externalAccountId: "imap",
    from: '"Display <fake@example.org>" <One+tag@example.org>',
    replyTo: "other@example.org",
    to: ["me@example.org"],
    bcc: ["private@example.org"],
    threadId: "thread",
    bodyText: "sensitive",
  }
  const rows = [
    base,
    { ...base, id: "b", from: "、二@example.org" },
    { ...base, id: "c", from: "one+tag@example.org" },
    { ...base, id: "ignore", from: "unselected@example.org" },
  ]
  const result = selectedSenderDraft(rows, ["c", "b", "a"])!
  assert.deepEqual(result, {
    mailboxId: "box",
    externalAccountId: "imap",
    bcc: "One+tag@example.org, <、二@example.org>",
  })
  assert.deepEqual(splitEmails(result.bcc), ["One+tag@example.org", "<、二@example.org>"])
})

test("bulk compose rejects mixed sender identities, stale selections and malformed addresses", () => {
  const row = { id: "a", mailboxId: "box", from: "a@example.org" }
  const ids = ["a", "b"]
  const other = { ...row, id: "b", from: "b@example.org" }
  for (const change of [
    { mailboxId: "elsewhere" },
    { externalAccountId: "imap" },
    { from: "" },
    { from: "one@example.org two@example.org" },
    { from: "one@example.org, two@example.org" },
    { from: "Display only" },
  ]) {
    assert.throws(() => selectedSenderDraft([row, { ...other, ...change }], ids))
  }
  assert.equal(selectedSenderDraft([row], ids), undefined)
  assert.equal(selectedSenderDraft([row, row, other], ids), undefined)
  assert.equal(selectedSenderDraft([row, { ...other, mailboxId: "" }], ids), undefined)
  assert.equal(selectedSenderDraft([row], []), undefined)
})

test("a self Reply-To on incoming mail cannot redirect a private reply to another To or Cc", () => {
  const incoming = {
    from: "sender@example.org",
    replyTo: "My Alias <ALIAS@example.org>",
    to: ["me@example.org", "other@example.org"],
    cc: ["group@example.org"],
  }
  assert.deepEqual(replyRecipients(incoming, self, false), { to: "ALIAS@example.org", cc: "" })
  assert.deepEqual(replyRecipients({ ...incoming, to: [] }, self, false), {
    to: "ALIAS@example.org",
    cc: "",
  })
  assert.deepEqual(replyRecipients(incoming, self, true), {
    to: "other@example.org",
    cc: "group@example.org",
  })
})

test("a missing or malformed reply target cannot fall back to unrelated recipients", () => {
  for (const source of [
    { from: "" },
    { from: "<broken" },
    { from: "sender@example.org", replyTo: "<broken" },
    { from: "sender@example.org", replyTo: "invalid" },
  ]) {
    for (const all of [true, false]) {
      assert.throws(
        () => replyRecipients({ ...source, to: ["other@example.org"], cc: [] }, self, all),
        /回复地址/
      )
    }
  }
})
