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
