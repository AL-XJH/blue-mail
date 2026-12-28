import assert from "node:assert/strict"
import { test } from "node:test"
import {
  contactSuggestions,
  deduplicateVisibleRecipients,
  draftRecipientInput,
  filterReviewedRecipients,
  groupBccInput,
  keepComposerOnEscape,
  recipientKey,
  isPlausibleRecipient,
  prepareDraftRecipients,
  messageRecipientCount,
  MAX_RECIPIENTS_PER_MESSAGE,
  normalizeRecipientPaste,
  recipientSelectionRange,
  reviewRecipients,
  moveReviewedRecipient,
  removeReviewedRecipient,
  removeVisibleBccCopies,
  currentRecipientSegment,
  selectedRecipientSegment,
  insertSuggestedRecipient,
  replaceCurrentRecipient,
  splitEmails,
  uniqueRecipients,
  visibleBccAddresses,
  scheduledRecipientPayloads,
  separateRecipientPayloads,
  MAX_SCHEDULED_BATCH_ROWS,
} from "./compose-recipients"

const contact = {
  id: "1",
  email: "person@example.org",
  name: "alias@example.com",
  note: "",
  createdAt: "",
}

test("review filtering matches literal terms beyond page one and retains original ranges", () => {
  const fields = {
    to: Array.from({ length: 58 }, (_, i) => i + "@example.org").join(", "),
    cc: '"[Team], West" <bo+sales@example.org>',
    bcc: "broken@",
  }
  const rows = reviewRecipients(fields)
  assert.equal(filterReviewedRecipients(rows, " ", false), rows)
  const matches = filterReviewedRecipients(rows, " +SALES  [team] ", false)
  assert.equal(matches.length, 1)
  assert.equal(matches[0], rows[58])
  assert.deepEqual(removeReviewedRecipient(fields, matches[0]), { ...fields, cc: "" })
  assert.deepEqual(filterReviewedRecipients(rows, "broken", false), [rows[59]])
  assert.deepEqual(filterReviewedRecipients(rows, ".*", false), [])
})

test("duplicate filtering includes the original, with identity determined before name filtering", () => {
  const rows = reviewRecipients({
    to: "Sales <İ@example.org>, other@example.org",
    cc: "i@example.org",
    bcc: "Private <I@example.org>, invalid <i@example.org>tail",
  })
  assert.deepEqual(filterReviewedRecipients(rows, "", true), [rows[0], rows[2], rows[3]])
  assert.deepEqual(filterReviewedRecipients(rows, "sales i@", true), [rows[0]])
  assert.deepEqual(filterReviewedRecipients(rows, "other", true), [])
})

test("review removes just the selected occurrence, preserving other copies and unfinished input", () => {
  const fields = {
    to: '  "👋, Sales" <a@example.org> ； a@example.org,  a@example.org 、 broken@ ',
    cc: "a@example.org",
    bcc: "  ; <一，二@example.org> ,  ",
  }
  const rows = reviewRecipients(fields)
  for (const [index, selected] of rows.entries()) {
    const result = removeReviewedRecipient(fields, selected)
    assert.ok(result)
    assert.deepEqual(
      reviewRecipients(result).map(({ address, range }) => [range.name, address]),
      rows.filter((_, i) => i !== index).map(({ address, range }) => [range.name, address])
    )
  }
  assert.deepEqual(removeReviewedRecipient(fields, rows[1]), {
    ...fields,
    to: '  "👋, Sales" <a@example.org> ； a@example.org 、 broken@ ',
  })
  assert.deepEqual(removeReviewedRecipient(fields, rows[5]), { ...fields, bcc: "" })
})

test("review refuses stale selections even if their text still matches part of an address", () => {
  const fields = { to: "a@example.org", cc: "", bcc: "" }
  const [selected] = reviewRecipients(fields)
  assert.equal(removeReviewedRecipient({ ...fields, to: "b@example.org" }, selected), null)
  assert.equal(removeReviewedRecipient({ ...fields, to: "a@example.org.cn" }, selected), null)
})

test("moving to Bcc removes all public copies and selects the chosen display name", () => {
  const address = '"Sales, 👋" <İ@example.org>'
  const fields = {
    to: "i@example.org、<一；二@example.org>",
    cc: "sales@example.org; " + address,
    bcc: "Secret <I@example.org>, hidden@example.org",
  }
  const selected = reviewRecipients(fields)[3]
  const moved = moveReviewedRecipient(fields, selected, "bcc")
  assert.ok(moved)
  assert.deepEqual(moved.fields, {
    to: "<一；二@example.org>",
    cc: "sales@example.org",
    bcc: "hidden@example.org, " + address,
  })
  assert.equal(moved.range.name, "bcc")
  assert.equal(moved.fields.bcc.slice(moved.range.start, moved.range.end), address)
  assert.equal(
    reviewRecipients(moved.fields).some((row) => row.duplicate),
    false
  )
})

test("individual moves keep unrelated inputs intact and reject stale or incomplete edits", () => {
  const fields = { to: "a@b.org", cc: "  A <c@d.org>；  ", bcc: "<、e@f.org>" }
  const selected = reviewRecipients(fields)[2]
  const moved = moveReviewedRecipient(fields, selected, "to")
  assert.ok(moved)
  assert.deepEqual(moved.fields, { to: "a@b.org, <、e@f.org>", cc: fields.cc, bcc: "" })
  assert.equal(moveReviewedRecipient(fields, selected, "bcc"), null)
  assert.equal(moveReviewedRecipient(moved.fields, selected, "cc"), null)
  assert.equal(moveReviewedRecipient({ ...fields, bcc: "<、x@y.org>" }, selected, "cc"), null)
  assert.equal(moveReviewedRecipient({ ...fields, to: '"partial' }, selected, "to"), null)
})

test("recipient correction selects the entire invalid token in the first affected field", () => {
  const fields = {
    to: '"pending@, sales" <ok@example.org>',
    cc: "王明 <a@example.org>；   pending@ 、second@",
    bcc: 'pending@,  "Team, 👋" <broken@>  ; b@example.org',
  }
  const { invalid } = prepareDraftRecipients({
    to: splitEmails(fields.to),
    cc: splitEmails(fields.cc),
    bcc: splitEmails(fields.bcc),
  })
  assert.equal(invalid, "pending@")
  const at = fields.cc.indexOf("pending@")
  assert.deepEqual(recipientSelectionRange(fields, invalid), {
    name: "cc",
    start: at,
    end: at + "pending@".length,
  })
  const broken = '"Team, 👋" <broken@>'
  const range = recipientSelectionRange(fields, broken)
  assert.equal(range?.name, "bcc")
  assert.equal(fields.bcc.slice(range?.start, range?.end), broken)
  assert.equal(recipientSelectionRange(fields, "missing"), undefined)
})

test("preflight checks the entire address including DNS and UTF-8 limits", () => {
  for (const address of [
    "小明 <名字+test@xn--mail-3va.org>",
    "O'Neil <o'neil@example.org>",
    '"Sales, \\"<HQ>\\"" <a@example.org>',
    "a@" + "b".repeat(63) + ".com",
    "邮".repeat(104) + "@abc.org",
  ])
    assert.equal(isPlausibleRecipient(address), true, address)
  for (const address of [
    "a@-bad.org",
    "a@bad-.org",
    "a@bad_domain.org",
    "a@x..org",
    "a@@x.org",
    ".a@x.org",
    "a..b@x.org",
    "a.@x.org",
    "Name <a@x.org>junk",
    "<a@x.org><b@y.org>",
    '"Name <a@x.org>',
    "a@x.org\r\nBcc: <b@y.org>",
    "a@" + "b".repeat(64) + ".com",
    "邮".repeat(105) + "@abc.org",
    "a@" + Array(4).fill("b".repeat(63)).join("."),
  ])
    assert.equal(isPlausibleRecipient(address), false, address)
})

test("moving a group to Bcc keeps existing names first and round-trips quoted addresses", () => {
  const fields = {
    to: splitEmails('"West, Team" <A@example.org>；<一，二@example.org>'),
    cc: splitEmails("a@example.org、B <b@example.org>, i@example.org"),
    bcc: splitEmails('"原有, 密送" <İ@example.org>, C@example.org, B@EXAMPLE.org'),
  }
  const result = groupBccInput(prepareDraftRecipients(fields))
  assert.ok(result)
  assert.equal(result.visibleCount, 4)
  const bcc = splitEmails(result.value)
  assert.deepEqual(bcc, [...fields.bcc, ...fields.to])
  assert.equal(groupBccInput(prepareDraftRecipients({ to: [], cc: [], bcc })), null)
})

test("group Bcc requires two distinct visible addresses and complete input in every field", () => {
  const fields = { to: ["a@example.org"], cc: ["b@example.org"], bcc: ["c@example.org"] }
  for (const key of ["to", "cc", "bcc"] as const) {
    const pending = { ...fields, [key]: [...fields[key], "unfinished@"] }
    assert.equal(groupBccInput(prepareDraftRecipients(pending)), null)
  }
  const duplicate = { ...fields, cc: ["A@example.org"] }
  assert.equal(groupBccInput(prepareDraftRecipients(duplicate)), null)
  assert.equal(groupBccInput(prepareDraftRecipients({ ...fields, cc: [] })), null)
})

test("visible deduplication preserves the first display name, To priority and order", () => {
  const fields = {
    to: splitEmails('"West, Team" <A@example.org>；<一，二@example.org> a@example.org'),
    cc: splitEmails("B <b@example.org>、A@example.org, B@example.org, c@example.org"),
    bcc: ["private@example.org", "b@example.org"],
  }
  const original = structuredClone(fields)
  const next = deduplicateVisibleRecipients(fields)
  assert.deepEqual(next, {
    to: ['"West, Team" <A@example.org>', "<一，二@example.org>"],
    cc: ["B <b@example.org>", "c@example.org"],
    removed: 3,
  })
  assert.deepEqual(fields, original)
  assert.ok(next)
  assert.equal(deduplicateVisibleRecipients(next), null)
  assert.deepEqual(splitEmails(next.to.join(", ")), next.to)
  assert.deepEqual(visibleBccAddresses({ ...next, bcc: fields.bcc }), ["b@example.org"])
})

test("visible deduplication keeps Cc-only addresses in Cc and waits for complete entries", () => {
  const cc = ["A@example.org", "a@example.org"]
  assert.deepEqual(deduplicateVisibleRecipients({ to: [], cc }), {
    to: [],
    cc: [cc[0]],
    removed: 1,
  })
  for (const invalid of ["pending@", "Name <a@example.org>extra", "<a@example.org"]) {
    assert.equal(deduplicateVisibleRecipients({ to: [invalid], cc }), null)
    assert.equal(deduplicateVisibleRecipients({ to: cc, cc: [invalid] }), null)
  }
})

test("Bcc visibility checks actual addresses across To and Cc, once per recipient", () => {
  const payload = {
    to: ['"alias@example.org" <a@example.org>'],
    cc: ["Bob <B@example.org>", "a@example.org"],
    bcc: ["alias@example.org", " b@example.org ", "A <A@example.org>", "B@example.org"],
  }
  const original = structuredClone(payload)
  assert.deepEqual(visibleBccAddresses(payload), ["b@example.org", "a@example.org"])
  assert.deepEqual(payload, original)
  assert.deepEqual(visibleBccAddresses({ ...payload, bcc: [] }), [])
  assert.deepEqual(visibleBccAddresses({ ...payload, to: [], cc: [] }), [])
})

test("keep only Bcc removes all valid visible copies without dropping unfinished addresses", () => {
  const to = 'A <a@example.org>；"Team, A" <team@example.org> A@example.org, pending@'
  const cc = "a@example.org、bad <a@example.org>extra, b@example.org"
  const bcc = "Secret <A@example.org>, a@example.org, broken <b@example.org>extra"
  const { fields } = prepareDraftRecipients({
    to: splitEmails(to),
    cc: splitEmails(cc),
    bcc: splitEmails(bcc),
  })
  const exposed = visibleBccAddresses(fields)
  assert.deepEqual(exposed, ["a@example.org"])
  const nextTo = removeVisibleBccCopies(to, exposed)
  const nextCc = removeVisibleBccCopies(cc, exposed)
  assert.equal(nextTo, '"Team, A" <team@example.org>, pending@')
  assert.equal(nextCc, "bad <a@example.org>extra, b@example.org")
  assert.equal(removeVisibleBccCopies(nextCc, exposed), nextCc)
  const untouched = '"a@example.org" <b@example.org>； '
  assert.equal(removeVisibleBccCopies(untouched, exposed), untouched)
  assert.equal(removeVisibleBccCopies("a@example.org, A <A@example.org>", exposed), "")
})

test("single-message limit counts duplicates once per header, separately sent rows once overall", () => {
  const payload = {
    to: Array.from({ length: 99 }, (_, i) => "p" + i + "@example.org"),
    cc: ["A <p0@example.org>", "P0@example.org"],
    bcc: [] as string[],
  }
  assert.equal(messageRecipientCount(payload), MAX_RECIPIENTS_PER_MESSAGE)
  payload.bcc.push("p0@example.org")
  assert.equal(messageRecipientCount(payload), 101)
  assert.equal(uniqueRecipients(payload).length, 99)
})

test("a partial autosave keeps valid fields and warns until all skipped recipients are fixed", () => {
  const payload = { to: ["a@example.org"], cc: ["pending@", "b@example.org"], bcc: ["incomplete"] }
  const partial = prepareDraftRecipients(payload)
  assert.deepEqual(partial.fields, { to: payload.to, cc: ["b@example.org"], bcc: [] })
  assert.equal(partial.invalid, "pending@")
  assert.equal(payload.cc[0], "pending@")
  payload.cc[0] += "example.org"
  assert.equal(prepareDraftRecipients(payload).invalid, "incomplete")
  payload.bcc[0] += "@example.org"
  assert.deepEqual(prepareDraftRecipients(payload), { fields: payload, invalid: undefined })
  assert.equal(partial.invalid, "pending@")
})

test("draft and contact addresses preserve punctuation inside UTF-8 local parts", () => {
  for (const email of ["、sales@example.org", "一，二@example.org", "一；二@example.org"]) {
    const restored = draftRecipientInput([email, "next@example.org"])
    const to = splitEmails(restored)
    assert.deepEqual(to.map(recipientKey), [email, "next@example.org"])
    assert.equal(prepareDraftRecipients({ to, cc: [], bcc: [] }).invalid, undefined)
    for (const name of ["", email, "Sales"]) {
      const chosen = replaceCurrentRecipient("sa", { ...contact, name, email })
      assert.deepEqual(splitEmails(chosen).map(recipientKey), [email])
    }
  }
})

test("restoring draft recipients refuses to split or merge stored entries", () => {
  assert.equal(draftRecipientInput(undefined), "")
  assert.equal(draftRecipientInput(['"A, B" <a@example.org>']), '"A, B" <a@example.org>')
  for (const entry of ["a@example.org b@example.org", "a@example.org、b@example.org", '"A']) {
    assert.throws(() => draftRecipientInput([entry, "c@example.org"]), /草稿收件人/)
  }
})

test("an email-like contact name never becomes a second recipient", () => {
  const value = replaceCurrentRecipient("first@example.com, ali", contact)
  assert.deepEqual(splitEmails(value), [
    "first@example.com",
    '"alias@example.com" <person@example.org>',
  ])
  assert.equal(currentRecipientSegment(value).text.trim(), "")
})

test("quoted @ signs, escapes and separators belong to the display name", () => {
  const value = replaceCurrentRecipient("ali", { ...contact, name: 'Sales@HQ, "West"\\Team' })
  const address = value.slice(0, -2)
  assert.deepEqual(splitEmails(address + " next@example.org；last@example.org"), [
    address,
    "next@example.org",
    "last@example.org",
  ])
  assert.equal(currentRecipientSegment('"alias@example.com" <pe').start, 0)
  assert.deepEqual(splitEmails("a@example.org b@example.org"), ["a@example.org", "b@example.org"])
})

test("scheduled batch preflight counts exactly the rows sent across To, Cc and Bcc", () => {
  const payload = {
    to: Array.from({ length: 49 }, (_, i) => `p${i}@example.org`),
    cc: ["Person <P0@example.org>", "other@example.org"],
    bcc: ["Other <other@EXAMPLE.ORG>"],
    subject: "test",
    text: "hi",
    html: "",
    attachments: [],
  }
  const sendAt = "2030-01-01T10:00:00Z"
  const rows = scheduledRecipientPayloads(payload, true, "token", "draft", sendAt)
  assert.equal(rows.length, MAX_SCHEDULED_BATCH_ROWS)
  assert.deepEqual(
    rows.map((row) => row.to[0]),
    uniqueRecipients(payload)
  )
  assert.ok(rows.every((row) => !row.cc.length && !row.bcc.length))
  payload.bcc.push("new@example.org")
  assert.ok(uniqueRecipients(payload).length > MAX_SCHEDULED_BATCH_ROWS)
  assert.equal(scheduledRecipientPayloads(payload, false, "token", "draft", sendAt).length, 1)
})

test("partial success skips normalized addresses only on separate retries", () => {
  const payload = {
    to: ["Alice <A@example.org>"],
    cc: ["b@example.org"],
    bcc: ["a@example.org"],
    subject: "test",
    text: "hi",
    html: "",
    attachments: [],
  }
  const sent = new Set(["a@example.org"])
  const retry = separateRecipientPayloads(payload, true, "token", sent)
  assert.deepEqual(
    retry.map((item) => item.to),
    [["b@example.org"]]
  )
  assert.deepEqual(separateRecipientPayloads(payload, false, "token", sent), [payload])
  sent.add("b@example.org")
  assert.deepEqual(separateRecipientPayloads(payload, true, "token", sent), [])
})

test("suggestions keep the best late matches and stable ties without completed recipients", () => {
  const people = [
    ["Other", "a@example.test"],
    ["X Example", "b@test.org"],
    ["Example B", "c@test.org"],
    ["Example A", "d@test.org"],
    ["Example A", "e@test.org"],
    ["Example A", "f@test.org"],
    ["Example C", "g@test.org"],
  ].map(([name, email]) => ({ ...contact, name, email }))
  const value = '"Already, added" <D@test.org>, example'
  assert.deepEqual(contactSuggestions(people, value, 0), [])
  assert.deepEqual(contactSuggestions(people, value, 1), [people[4]])
  assert.deepEqual(contactSuggestions(people, value, 3), [people[4], people[5], people[2]])
  assert.deepEqual(contactSuggestions(people, value), [
    people[4],
    people[5],
    people[2],
    people[6],
    people[1],
    people[0],
  ])
})

test("suggestions show a repeated email once and keep its best matching contact", () => {
  const people = [
    { ...contact, id: "name-match", name: "Alice Example", email: "ALICE@example.org" },
    { ...contact, id: "email-match", name: "Other Person", email: "alice@example.org" },
    { ...contact, id: "distinct", name: "Alice Another", email: "another@example.org" },
  ]
  assert.deepEqual(
    contactSuggestions(people, "alice").map((item) => item.id),
    ["distinct", "name-match"]
  )
})

test("an irrelevant duplicate contact does not hide a matching name", () => {
  const people = [
    { ...contact, id: "irrelevant", name: "Bob", email: "shared@example.org" },
    { ...contact, id: "match", name: "Alice", email: "shared@example.org" },
  ]
  assert.deepEqual(
    contactSuggestions(people, "alice").map((item) => item.id),
    ["match"]
  )
})

test("the best matching contact wins when duplicate records share an email", () => {
  const people = [
    { ...contact, id: "later-name", name: "Other Alice", email: "shared@example.org" },
    { ...contact, id: "best-name", name: "Alice Example", email: "SHARED@example.org" },
  ]
  assert.deepEqual(
    contactSuggestions(people, "alice").map((item) => item.id),
    ["best-name"]
  )
})

test("multiline address paste preserves names, quoting and spreadsheet boundaries", () => {
  assert.equal(
    normalizeRecipientPaste('"West, Sales" <a@example.org>\r\nb@example.org\tc@example.org\n'),
    '"West, Sales" <a@example.org>, b@example.org, c@example.org'
  )
  assert.equal(
    normalizeRecipientPaste('Alice Smith\n<alice@example.org>；\n"Team @ HQ" <t@example.org>'),
    'Alice Smith <alice@example.org>, "Team @ HQ" <t@example.org>'
  )
})

test("shared contact indexes preserve first matching order and isolate edits and recipient fields", () => {
  const people = [
    { ...contact, name: "Bob", email: "shared@test.org" },
    { ...contact, name: "Alice", email: "other@test.org" },
    { ...contact, name: "Alice", email: "SHARED@test.org" },
  ]
  assert.deepEqual(contactSuggestions(people, "ali", 1), [people[1]])
  assert.deepEqual(contactSuggestions(people, "other@test.org, ali"), [people[2]])
  assert.deepEqual(contactSuggestions(people, "bo"), [people[0]])
  const updated = [{ ...people[0], name: "Alice" }, people[1]]
  assert.deepEqual(contactSuggestions(updated, "ali"), updated)
  assert.deepEqual(contactSuggestions(people, "ali"), [people[1], people[2]])
})

test("multiline paste keeps complete recipients on either side of the selection separate", () => {
  const before = '"Team, Sales" <sales@example.org>'
  const after = "next@example.org, last@example.org"
  const pasted = "a@example.org\r\nb@example.org"
  const insertion = normalizeRecipientPaste(pasted, before, after)
  assert.deepEqual(splitEmails(before + insertion + after).map(recipientKey), [
    "sales@example.org",
    "a@example.org",
    "b@example.org",
    "next@example.org",
    "last@example.org",
  ])
  assert.equal(
    normalizeRecipientPaste(pasted, before + ", ", ", " + after),
    "a@example.org, b@example.org"
  )
})

test("paste preserves explicit edge separators and still supports filling part of an address", () => {
  assert.equal(
    normalizeRecipientPaste("\nuser@example.org\t", "old", "tail"),
    ", user@example.org, "
  )
  const partial = normalizeRecipientPaste("example.org\nb@other.org", "a@", "")
  assert.deepEqual(splitEmails("a@" + partial), ["a@example.org", "b@other.org"])
  assert.equal(
    normalizeRecipientPaste("<a@example.org>\nb@other.org", "Alice ", ""),
    "<a@example.org>, b@other.org"
  )
  assert.equal(normalizeRecipientPaste("\r\n\t", "old", "tail"), "")
})

test("a longer contact query can promote hidden results, skipped recipients and other aliases", () => {
  const people = [
    ["Aaron", "a@test.org"],
    ["Albert", "shared@test.org"],
    ["Alice", "SHARED@test.org"],
    ["Alison", "x@test.org"],
    ["Bob", "b@test.org"],
  ].map(([name, email]) => ({ ...contact, name, email }))
  assert.deepEqual(contactSuggestions(people, "shared@test.org, a", 1), [people[0]])
  assert.deepEqual(contactSuggestions(people, "al", 1), [people[1]])
  assert.deepEqual(contactSuggestions(people, "ali"), [people[2], people[3]])
  assert.deepEqual(contactSuggestions(people, "ALIS"), [people[3]])
  assert.deepEqual(contactSuggestions(people, "al"), [people[1], people[3]])
  assert.deepEqual(contactSuggestions(people, "bob"), [people[4]])
})

test("Bcc checks and separate deliveries use the server's simple lowercase mapping", () => {
  for (const [upper, duplicate, distinct] of [
    ["ΟΣ@example.org", "οσ@example.org", "ος@example.org"],
    ["İ@example.org", "i@example.org", "i\u0307@example.org"],
  ]) {
    const fields = { to: [upper, duplicate, distinct], cc: [], bcc: [duplicate] }
    assert.deepEqual(visibleBccAddresses(fields), [duplicate])
    assert.deepEqual(uniqueRecipients(fields), [upper, distinct])
    assert.equal(messageRecipientCount(fields), 3)
    assert.equal(removeVisibleBccCopies(fields.to.join(", "), [duplicate]), distinct)
    const people = [upper, duplicate, distinct].map((email) => ({ ...contact, email }))
    assert.deepEqual(contactSuggestions(people, upper + ", example"), [people[2]])
  }
})

test("review selects each occurrence in its original field including duplicate Bcc addresses", () => {
  const fields = {
    to: '  "Sales, 👋" <A@example.org> ； a@example.org , a@example.org',
    cc: ' ,,  broken@ 、"Sales, 👋" <B@example.org>',
    bcc: " <a@example.org>；  <一，二@example.org>  ",
  }
  const items = reviewRecipients(fields)
  assert.deepEqual(
    items.map((item) => item.address),
    Object.values(fields).flatMap(splitEmails)
  )
  assert.deepEqual(
    items.map((item) => item.duplicate),
    [false, true, true, false, false, true, false]
  )
  assert.deepEqual(
    items.filter((item) => !item.valid).map((item) => item.address),
    ["broken@"]
  )
  assert.equal(items[2].range.start, fields.to.lastIndexOf("a@example.org"))
  assert.equal(items[5].range.name, "bcc")
  for (const { address, range } of items) {
    assert.equal(fields[range.name].slice(range.start, range.end), address)
  }
})

test("unfinished entries cannot hide valid addresses in recipient review", () => {
  const fields = { to: "a@example.org", cc: "<b@example.org>pending", bcc: "b@example.org" }
  const items = reviewRecipients(fields)
  assert.equal(items[1].valid, false)
  assert.equal(items[2].duplicate, false)
  assert.deepEqual(reviewRecipients({ to: " , ", cc: "", bcc: "；" }), [])
})

test("multiline contact names stay valid in the single-line recipient field", () => {
  const name = 'West, Sales\r\n"Lead"'
  const value = replaceCurrentRecipient("old@example.org, wes", { ...contact, name })
  assert.equal(value.includes("\n"), false)
  const to = splitEmails(value)
  assert.deepEqual(to.map(recipientKey), ["old@example.org", contact.email])
  assert.equal(prepareDraftRecipients({ to, cc: [], bcc: [] }).invalid, undefined)
})

test("invalid contact records cannot interrupt suggestions or add extra recipients", () => {
  const contacts = [
    null,
    { ...contact, email: 5 },
    { ...contact, name: {} },
    { ...contact, email: "extra@example.org, person@example.org" },
    { ...contact, email: "Name <person@example.org>" },
    contact,
  ] as unknown as (typeof contact)[]
  assert.deepEqual(contactSuggestions(contacts, "person"), [contact])
  assert.deepEqual(contactSuggestions({} as typeof contacts, "person"), [])
})

test("Escape dismisses recipient suggestions or review filters before the composer", () => {
  const key = { isComposing: false, keyCode: 27, repeat: false }
  const attributes = new Map([["aria-expanded", "true"]])
  const input = { getAttribute: (name: string) => attributes.get(name) ?? null }
  assert.equal(keepComposerOnEscape(key, input), true)
  attributes.set("aria-expanded", "false")
  assert.equal(keepComposerOnEscape({ ...key, repeat: true }, input), true)
  assert.equal(keepComposerOnEscape(key, input), false)
  attributes.set("data-recipient-filter", "active")
  assert.equal(keepComposerOnEscape(key, input), true)
  attributes.set("data-recipient-filter", "idle")
  assert.equal(keepComposerOnEscape(key, input), false)
  assert.equal(keepComposerOnEscape({ ...key, isComposing: true }), true)
  assert.equal(keepComposerOnEscape({ ...key, keyCode: 229 }), true)
  assert.equal(keepComposerOnEscape(key), false)
})

test("single-line recipient paste separates complete neighbors and keeps original punctuation", () => {
  const left = '"Team, West" <one@example.org>'
  const right = "last@example.org, end@example.org"
  const paste = "two@example.org；  Third Person <three@example.org>"
  assert.equal(normalizeRecipientPaste(paste, left, right), ", " + paste + ", ")
  assert.deepEqual(
    splitEmails(left + normalizeRecipientPaste(paste, left, right) + right).map(recipientKey),
    [
      "one@example.org",
      "two@example.org",
      "three@example.org",
      "last@example.org",
      "end@example.org",
    ]
  )
  assert.equal(normalizeRecipientPaste(paste, left + ", ", right), paste + ", ")
  assert.equal(normalizeRecipientPaste(paste, left, ", " + right), ", " + paste)
  for (const value of [", " + paste + "；", " " + paste + "  ", "、" + paste + ", "]) {
    assert.equal(normalizeRecipientPaste(value, left, right), value)
  }
})

test("native single-line paste remains available for partial edits and existing separators", () => {
  for (const [paste, before, after] of [
    ["example.org", "person@", ""],
    ["two@example.org", "first@example.co", "m"],
    ["two@example.org", "first", "last@example.org"],
    ["two@example.org, unfinished", "first@example.org", ""],
    ["<alice@example.org>", "Alice ", ""],
    ["lower@example.org", "<", ">"],
    ["a@example.org", "", ",b@example.org"],
    ["a@example.org", "one@example.org ", ""],
    ["two@example.org", "one@example.org, ", " three@example.org"],
    [";", "one@example.org", "two@example.org"],
    ["", "a@example.org", ""],
  ])
    assert.equal(normalizeRecipientPaste(paste, before, after), paste)
})

test("multiline paste cannot silently join complete addresses to adjacent fragments", () => {
  const paste = "a@example.org\nb@example.org"
  for (const [before, after] of [
    ["first@example.co", "m"],
    ["unfinished", ""],
    ["", "suffix, last@example.org"],
  ]) {
    const insertion = normalizeRecipientPaste(paste, before, after)
    const to = splitEmails(before + insertion + after)
    assert.deepEqual(to, [
      ...splitEmails(before),
      "a@example.org",
      "b@example.org",
      ...splitEmails(after),
    ])
    assert.ok(prepareDraftRecipients({ to, cc: [], bcc: [] }).invalid)
  }
  const name = '"Sales, West" '
  const named = normalizeRecipientPaste("<a@example.org>\nb@example.org", name)
  assert.deepEqual(splitEmails(name + named), [name + "<a@example.org>", "b@example.org"])
})

test("contact suggestions in the middle exclude recipients on both sides and preserve punctuation", () => {
  const value = '"Doe, John" <JOHN@example.org>；  ali 、Bob <bob@example.org>'
  const start = value.indexOf("ali")
  const segment = selectedRecipientSegment(value, start, start + 3)
  assert.ok(segment)
  const chosen = { ...contact, name: 'Alice, "A"', email: "alice@example.org" }
  const contacts = ["john", "bob"].map((key) => ({
    ...contact,
    name: "Ali",
    email: key + "@example.org",
  }))
  assert.deepEqual(contactSuggestions([...contacts, chosen], value, 6, segment), [chosen])
  const result = insertSuggestedRecipient(value, chosen, segment)
  assert.equal(result.value.slice(result.caret), " 、Bob <bob@example.org>")
  assert.ok(result.value.startsWith(value.slice(0, start)))
  assert.deepEqual(splitEmails(result.value).map(recipientKey), [
    "john@example.org",
    chosen.email,
    "bob@example.org",
  ])
})

test("suggestion selection respects quotes, delimiter boundaries and cross-address selections", () => {
  const value = 'ali, "A, B" <x@example.org>; z'
  assert.deepEqual(selectedRecipientSegment(value, 3), { start: 0, text: "ali" })
  assert.equal(selectedRecipientSegment(value, 4, 10)?.text.trim(), '"A, B" <x@example.org>')
  assert.equal(selectedRecipientSegment(value, 3, 4), undefined)
  assert.equal(selectedRecipientSegment(value, 0, value.length), undefined)
  assert.equal(selectedRecipientSegment(value, value.length + 1), undefined)
  for (const position of [0, value.length]) {
    const segment = selectedRecipientSegment(value, position)
    assert.ok(segment)
    const result = insertSuggestedRecipient(value, contact, segment)
    assert.equal(result.value.slice(result.caret), position ? "" : value.slice(3))
    assert.equal(splitEmails(result.value).length, 3)
    assert.equal(result.value.endsWith(", "), Boolean(position))
  }
})

test("recipient validation blocks invisible direction changes and malformed Unicode across fields", () => {
  const valid = "سلام@example.org"
  assert.ok(isPlausibleRecipient(valid))
  assert.ok(isPlausibleRecipient('"中文名字" <' + valid + ">"))
  for (const control of ["\u202e", "\u2066", "\u061c", "\ud83d", "\u0000"]) {
    const email = "al" + control + "ice@example.org"
    const name = "Team" + control + "HQ"
    const display = '"' + name + '" <alice@example.org>'
    const fields = { to: [valid], cc: [email], bcc: [display] }
    assert.deepEqual(prepareDraftRecipients(fields), {
      fields: { to: [valid], cc: [], bcc: [] },
      invalid: email,
    })
    assert.deepEqual(
      reviewRecipients({ to: valid, cc: email, bcc: display }).map((item) => item.valid),
      [true, false, false]
    )
    assert.deepEqual(
      contactSuggestions(
        [
          { ...contact, email },
          { ...contact, name },
        ],
        "example"
      ),
      []
    )
  }
})

test("ranked contact searches reuse results across fields without losing excluded or lower-ranked addresses", () => {
  const people = Array.from({ length: 24 }, (_, i) => ({
    ...contact,
    name: "Team " + String(i).padStart(2, "0"),
    email: i + "@example.org",
  }))
  const search = (count: number, limit = 6) => {
    const prefix = people
      .slice(0, count)
      .map((person) => person.email + ", ")
      .join("")
    return contactSuggestions(people, prefix + "te", limit)
  }
  assert.deepEqual(search(1), people.slice(1, 7))
  assert.deepEqual(contactSuggestions(people, "Team 2"), people.slice(20))
  assert.deepEqual(search(0), people.slice(0, 6))
  assert.deepEqual(search(6), people.slice(6, 12))
  assert.deepEqual(search(9), people.slice(9, 15))
  assert.deepEqual(search(2, 15), people.slice(2, 17))
  assert.deepEqual(search(0, 2), people.slice(0, 2))
  const updated = people.slice(1)
  assert.deepEqual(contactSuggestions(updated, "TE"), updated.slice(0, 6))
})

test("editing a completed recipient updates exclusions while typing in the last segment", () => {
  const people = [
    { ...contact, name: "Team East", email: "east@example.org" },
    { ...contact, name: "Team West", email: "west@example.org" },
  ]
  const east = '"Operations, East" <EAST@example.org>, '
  const west = '"Operations, West" <WEST@example.org>, '
  assert.deepEqual(contactSuggestions(people, east + "te"), [people[1]])
  assert.deepEqual(contactSuggestions(people, east + "team"), [people[1]])
  assert.deepEqual(contactSuggestions(people, west + "team"), [people[0]])
  assert.deepEqual(contactSuggestions(people, "team"), people)
  assert.deepEqual(contactSuggestions(people, east + west + "team"), [])
})

test("pasting complete addresses onto fragments cannot create a different deliverable mailbox", () => {
  for (const [before, paste, after] of [
    ["old", "alice@example.org", ""],
    ["", "alice@example.org", ".net"],
    ["team@example.org, old", "alice@example.org", "suffix, other@example.org"],
    ["left", "alice@example.org； bob@example.org", "right"],
    ["", "alice@example.org", "tail next@example.org"],
  ]) {
    const inserted = normalizeRecipientPaste(paste, before, after)
    const to = splitEmails(before + inserted + after)
    const { fields, invalid } = prepareDraftRecipients({ to, cc: [], bcc: [] })
    assert.ok(invalid, before + inserted + after)
    assert.deepEqual(fields.to, [
      ...splitEmails(before).filter(isPlausibleRecipient),
      ...splitEmails(paste),
      ...splitEmails(after).filter(isPlausibleRecipient),
    ])
  }
})

test("empty contact prefixes survive suffix edits but never hide a shorter query or a refreshed contact", () => {
  const people = [{ ...contact, name: "Anna", email: "first@example.org" }]
  assert.deepEqual(contactSuggestions(people, "annb"), [])
  assert.deepEqual(contactSuggestions(people, "annbc"), [])
  assert.deepEqual(contactSuggestions(people, "ANNBx"), [])
  assert.deepEqual(contactSuggestions(people, "ann"), people)
  assert.deepEqual(contactSuggestions(people, "annb"), [])
  const added = { ...contact, name: "Annbee" }
  assert.deepEqual(contactSuggestions([...people, added], "annbe"), [added])
  assert.deepEqual(contactSuggestions(people, "first@example.org, ann"), [])
  assert.deepEqual(contactSuggestions(people, "ann", 12), people)
})

test("review indexes keep occurrence counts across sorting and isolate edited address sets", () => {
  const fields = {
    to: "Sales <A@example.org>, broken@, broken@",
    cc: "a@example.org",
    bcc: "Private <a@example.org>",
  }
  const rows = reviewRecipients(fields).reverse()
  const [sales] = filterReviewedRecipients(rows, "Sales", true)
  assert.equal(sales.group?.count, 3)
  assert.equal(sales.duplicate, false)
  assert.deepEqual(filterReviewedRecipients(rows, "broken", true), [])
  assert.deepEqual(filterReviewedRecipients(rows, "a@", true), [rows[0], rows[1], sales])
  const edited = reviewRecipients({ ...fields, cc: "", bcc: "" })
  assert.deepEqual(filterReviewedRecipients(edited, "Sales", true), [])
  assert.equal(edited[0].group?.count, 1)
  assert.equal(sales.group?.count, 3)
})

test("a partial paste can complete one address without redirecting the other", () => {
  for (const [left, paste, right] of [
    ["old", "alice@example.org, bob", "@example.org"],
    ["alice@", "example.org； bob@example.org", ".net"],
    ["old", "alice@example.org, unfinished, bob@example.org", ".net"],
  ]) {
    const to = splitEmails(left + normalizeRecipientPaste(paste, left, right) + right)
    const { fields, invalid } = prepareDraftRecipients({ to, cc: [], bcc: [] })
    assert.deepEqual(fields.to, ["alice@example.org", "bob@example.org"])
    assert.ok(invalid)
  }
})
