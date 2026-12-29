import assert from "node:assert/strict"
import { test } from "node:test"
import { buildMailSearchQuery, parseMailSearchDraft } from "./mail-list-search"
import { mailBodyFindTerm, mailListPatterns, mailSearchFlags } from "./mail-search"
import { MAX_SEARCH_QUERY_LENGTH } from "./mail-pagination"

test("advanced search keeps typed phrases scoped and feeds local highlights and flag filters", () => {
  const draft = parseMailSearchDraft('is:unread -subject:old "from:literal"')
  draft.from = "  Blue　Mail "
  draft.subject = "Plan  A"
  draft.body = "budget is:read"
  draft.filename = "2026 Q1.pdf"
  draft.filetype = ".pdf"
  const query =
    'from:"Blue　Mail" subject:"Plan  A" body:"budget is:read" filename:"2026 Q1.pdf" filetype:.pdf is:unread -subject:old "from:literal"'
  assert.deepEqual(buildMailSearchQuery(draft), { query })
  assert.deepEqual(parseMailSearchDraft(query), { ...draft, from: "Blue　Mail" })
  assert.deepEqual(mailSearchFlags(query), { read: true, starred: false })
  assert.equal(mailBodyFindTerm(query, true), "budget is:read")
  const patterns = mailListPatterns(query, true)
  assert.deepEqual("Plan  A old from:literal".match(patterns.subject!), ["Plan  A", "from:literal"])
  assert.deepEqual("Blue　Mail Plan  A".match(patterns.sender!), ["Blue　Mail"])
})

test("editing one field retains repeated, negative, invalid, unknown and unfinished conditions", () => {
  const rest =
    'from:B -from:C filetype:*.gz on:2025-02-29 before:bad custom:1 "two  words" "unfinished'
  const draft = parseMailSearchDraft('FROM:A TO:"Team List" participant:x label:Work ' + rest)
  assert.equal(draft.keywords, rest)
  draft.from = "E"
  const query = 'from:E to:"Team List" participant:x label:Work ' + rest
  assert.deepEqual(buildMailSearchQuery(draft), { query })
  assert.deepEqual(parseMailSearchDraft(query), draft)
  assert.deepEqual(buildMailSearchQuery(parseMailSearchDraft("")), { query: "" })
})

test("inclusive UTC dates survive leap days, year changes, single days and repeated edits", () => {
  for (const [start, end, query] of [
    ["2024-02-28", "2024-02-29", "after:2024-02-28 before:2024-03-01"],
    ["", "2026-12-31", "before:2027-01-01"],
    ["0001-01-01", "", "after:0001-01-01"],
    ["2026-05-10", "2026-05-10", "on:2026-05-10"],
  ]) {
    const draft = { ...parseMailSearchDraft(""), start, end }
    assert.deepEqual(buildMailSearchQuery(draft), { query })
    assert.deepEqual(parseMailSearchDraft(query), draft)
  }
})

test("invalid or oversized drafts never produce a truncated or misinterpreted request", () => {
  const terms = Array.from({ length: 64 }, (_, i) => String(i)).join(" ")
  const draft = parseMailSearchDraft(terms)
  assert.deepEqual(buildMailSearchQuery({ ...draft, keywords: terms + " 0" }), {
    query: terms + " 0",
  })
  for (const change of [
    { start: "2026-02-29" },
    { end: "9999-12-31" },
    { start: "2026-05-02", end: "2026-05-01" },
    { filetype: "*.pdf" },
    { subject: 'a" is:starred' },
    { keywords: '""' },
    { keywords: "x".repeat(MAX_SEARCH_QUERY_LENGTH), from: "a" },
    { keywords: terms, body: "test" },
  ])
    assert.ok("error" in buildMailSearchQuery({ ...parseMailSearchDraft(""), ...change }))
})

test("size filters round-trip without consuming duplicate, excluded or literal terms", () => {
  const rest = 'larger:3K -smaller:1G "smaller:4" attachment-larger:1.5MB larger:2TB'
  const draft = parseMailSearchDraft(
    'LARGER:"2 KB" smaller:1m ATTACHMENT-LARGER:5MB attachment-smaller:512 ' + rest
  )
  assert.equal(draft.larger, "2 KB")
  assert.equal(draft.smaller, "1m")
  assert.equal(draft["attachment-larger"], "5MB")
  assert.equal(draft["attachment-smaller"], "512")
  assert.equal(draft.keywords, rest)
  const query = 'larger:"2 KB" smaller:1m attachment-larger:5MB attachment-smaller:512 ' + rest
  assert.deepEqual(buildMailSearchQuery(draft), { query })
  assert.deepEqual(parseMailSearchDraft(query), draft)
  assert.equal(mailBodyFindTerm(query, true), "smaller:4")
})

test("size fields check exclusive whole-byte bounds and int64 overflow before applying", () => {
  const empty = parseMailSearchDraft("")
  for (const [field, value] of [
    ["larger", "-1"],
    ["larger", "1.5 MB"],
    ["attachment-larger", "2GB is:unread"],
    ["smaller", "0"],
    ["attachment-smaller", "0B"],
    ["attachment-smaller", "8589934592 GB"],
    ["larger", "9223372036854775808"],
    ["larger", "\uFEFF2K"],
    ["smaller", "1".repeat(20000)],
  ]) {
    const result = buildMailSearchQuery({ ...empty, [field]: value })
    assert.ok("error" in result && result.field === field, value.slice(0, 24))
  }
  for (const smaller of ["1023", "1024", "1025"]) {
    const result = buildMailSearchQuery({ ...empty, larger: "1KB", smaller })
    assert.ok("error" in result && result.field === "smaller")
  }
  assert.deepEqual(buildMailSearchQuery({ ...empty, larger: "1KB", smaller: "1026" }), {
    query: "larger:1KB smaller:1026",
  })
  assert.deepEqual(
    buildMailSearchQuery({ ...empty, larger: "9007199254740993", smaller: "9007199254740995" }),
    {
      query: "larger:9007199254740993 smaller:9007199254740995",
    }
  )
})

test("recipient scopes remain independent when editing a saved search", () => {
  const rest = '-cc:other bcc:again "cc:literal" is:read'
  const draft = parseMailSearchDraft('TO:team CC:"Blue List" BCC:user+tag@example.org ' + rest)
  assert.equal(draft.to, "team")
  assert.equal(draft.cc, "Blue List")
  assert.equal(draft.bcc, "user+tag@example.org")
  assert.equal(draft.keywords, rest)
  draft.cc = "other group"
  draft.bcc = ""
  assert.deepEqual(buildMailSearchQuery(draft), { query: 'to:team cc:"other group" ' + rest })
  draft.bcc = 'test" is:starred'
  const invalid = buildMailSearchQuery(draft)
  assert.ok("error" in invalid && invalid.field === "bcc")
})

test("exclusive byte minimums must leave a representable message or attachment size", () => {
  const empty = parseMailSearchDraft("")
  for (const field of ["larger", "attachment-larger"] as const) {
    const result = buildMailSearchQuery({ ...empty, [field]: "9223372036854775807" })
    assert.ok("error" in result && result.field === field)
    assert.deepEqual(buildMailSearchQuery({ ...empty, [field]: "9223372036854775806" }), {
      query: field + ":9223372036854775806",
    })
  }
  assert.deepEqual(buildMailSearchQuery({ ...empty, smaller: "9223372036854775807" }), {
    query: "smaller:9223372036854775807",
  })
  assert.deepEqual(
    buildMailSearchQuery({ ...empty, "attachment-larger": "2KB", "attachment-smaller": "1KB" }),
    { query: "attachment-larger:2KB attachment-smaller:1KB" }
  )
})
