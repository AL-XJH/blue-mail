import assert from "node:assert/strict"
import { test } from "node:test"
import {
  createMailSearch,
  mailBodyFindTerm,
  mailBodyFindTerms,
  mailListPatterns,
  mailSearchPattern,
  senderSearchQuery,
} from "./mail-search"
import { mailPageActionsReady, MAX_SEARCH_QUERY_LENGTH } from "./mail-pagination"

test("sender search uses the full From mailbox as a literal keyword", () => {
  assert.equal(senderSearchQuery('"Alias <fake@example.org>" <a+b@example.org>'), "a+b@example.org")
  assert.equal(senderSearchQuery("Team <、sales@example.org>"), "、sales@example.org")
  const max = "a".repeat(MAX_SEARCH_QUERY_LENGTH - "@example.org".length) + "@example.org"
  assert.equal(senderSearchQuery(max), max)
  for (const from of ["", "Name only", "<a@b.org c@d.org>", "x" + max]) {
    assert.equal(senderSearchQuery(from), undefined)
  }
})

test("typing updates the input immediately but changes the list snapshot only twice", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] })
  const search = createMailSearch("")
  const snapshots: (string | undefined)[] = []
  const stop = search.subscribe(() => {
    const input = search.getListInput()
    if (!snapshots.length || snapshots.at(-1) !== input) snapshots.push(input)
  })
  for (const text of ["b", "bl", "blu", "blue"]) {
    search.setInput(text)
    t.mock.timers.tick(299)
    assert.equal(search.getInput(), text)
    assert.equal(search.getRequest(), "")
    assert.equal(search.getListInput(), undefined)
    assert.equal(
      mailPageActionsReady(
        search.getListInput(),
        "",
        {},
        {
          isPlaceholderData: false,
          isError: false,
          isFetchNextPageError: false,
        }
      ),
      false
    )
  }
  t.mock.timers.tick(1)
  assert.equal(search.getRequest(), "blue")
  assert.deepEqual(snapshots, [undefined, "blue"])
  stop()
})

test("reverting, clearing and detaching the input never apply an obsolete term", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] })
  const search = createMailSearch("saved")
  const stop = search.subscribe(() => {})
  const detachInput = search.subscribe(() => {})
  search.setInput("old")
  search.setInput("saved")
  assert.equal(search.getListInput(), "saved")
  search.setInput("pending")
  detachInput()
  search.setInput("")
  t.mock.timers.tick(300)
  assert.equal(search.getRequest(), "")
  search.setInput("x".repeat(500))
  assert.equal(search.getInput().length, MAX_SEARCH_QUERY_LENGTH)
  stop()
  t.mock.timers.tick(500)
  assert.equal(search.getRequest(), "")
  const remounted = search.subscribe(() => {})
  t.mock.timers.tick(300)
  assert.equal(search.getRequest(), search.getInput())
  remounted()
})

test("IME candidates pause pending requests without persisting partial input", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] })
  const search = createMailSearch("old")
  const stop = search.subscribe(() => {})
  search.setInput("A")
  search.setComposition("A")
  search.setComposition("Azhong")
  t.mock.timers.tick(800)
  assert.equal(search.getEditingInput(), "Azhong")
  assert.equal(search.getInput(), "A")
  assert.equal(search.getRequest(), "old")
  assert.equal(search.getListInput(), undefined)
  search.setInput("A中")
  t.mock.timers.tick(300)
  assert.equal(search.getRequest(), "A中")
  assert.equal(search.getListInput(), "A中")
  stop()
})

test("unmounting during composition restores the last committed term and debounce", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] })
  const search = createMailSearch("")
  const stop = search.subscribe(() => {})
  search.setInput("saved")
  search.setComposition("savedpin")
  search.cancelComposition()
  assert.equal(search.getEditingInput(), "saved")
  t.mock.timers.tick(300)
  assert.equal(search.getRequest(), "saved")
  search.setComposition("savedpin")
  search.setInput("")
  search.cancelComposition()
  assert.equal(search.getEditingInput(), "")
  stop()
})

test("Enter flushes the current term once and explicit clear cancels stale timers", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] })
  const search = createMailSearch("")
  const requests: string[] = []
  const stop = search.subscribe(() => requests.push(search.getRequest()))
  search.setInput("new")
  search.setInput("new", true)
  search.setInput("new", true)
  assert.equal(search.getListInput(), "new")
  search.setInput("later")
  search.setInput("", true)
  assert.equal(search.getListInput(), "")
  t.mock.timers.tick(800)
  assert.deepEqual(requests, ["", "new", "new", ""])
  stop()
})

test("list snapshots share server-trimmed queries without rewriting the editing value", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] })
  const search = createMailSearch("　Alice \u0085")
  const stop = search.subscribe(() => {})
  assert.equal(search.getRequest(), "Alice")
  search.setInput(" Alice ")
  assert.equal(search.getEditingInput(), " Alice ")
  assert.equal(search.getListInput(), "Alice")
  search.setInput(" Alice  Bob ")
  assert.equal(search.getListInput(), undefined)
  search.setInput("Alice　")
  t.mock.timers.tick(300)
  assert.equal(search.getRequest(), "Alice")
  search.setInput(" Alice  Bob ", true)
  assert.equal(search.getListInput(), "Alice  Bob")
  assert.equal(search.getInput(), " Alice  Bob ")
  search.setInput("\uFEFF", true)
  assert.equal(search.getListInput(), "\uFEFF")
  search.setInput("　 ", true)
  assert.equal(search.getListInput(), "")
  stop()
})

test("literal highlights preserve source offsets, whitespace semantics and punctuation", () => {
  assert.equal(mailSearchPattern("　 \u0085"), undefined)
  for (const query of [".*+?^$()|{}[]\\", "a+b@example.org", "项目  更新", "🔍", "\uFEFF"]) {
    const pattern = mailSearchPattern("  " + query + "　")!
    const text = "İ" + query.toUpperCase() + " " + query
    assert.deepEqual(
      [...text.matchAll(pattern)].map((hit) => hit.index),
      [1, query.length + 2]
    )
  }
})

function highlights(text: string, pattern?: RegExp) {
  return pattern ? (text.match(pattern) ?? []) : []
}

test("local highlights split unquoted words and keep phrases, punctuation and field scopes", () => {
  const search = mailListPatterns(
    'Plan　subject:"Plan A"\u0085participant:a+b BODY:".* test" Plan',
    true
  )
  const text = "Plan A a+b .* test abc test plan"
  assert.deepEqual(highlights(text, search.subject), ["Plan A", "plan"])
  assert.deepEqual(highlights(text, search.sender), ["Plan", "a+b", "plan"])
  assert.deepEqual(highlights(text, search.snippet), ["Plan", ".* test", "plan"])
  const quoted = mailListPatterns('"from:Alice Smith" -42 -unknown:x subject: "two  words"', true)
  assert.deepEqual(
    highlights("from:alice smith -42 -unknown:x subject: two words two  words", quoted.subject),
    ["from:alice smith", "-42", "-unknown:x", "subject:", "two  words"]
  )
})

test("negative fields and metadata cannot expose an unrelated address or highlight a column", () => {
  const search = mailListPatterns(
    "-from:team -subject:budget -body:secret to:team has:attachment is:read label:budget filename:team",
    true
  )
  assert.deepEqual(search, { sender: undefined, subject: undefined, snippet: undefined })
  const remote = mailListPatterns('  from:team "a b"  ', false)
  assert.deepEqual(highlights('team from:team "a b" a b', remote.sender), ['from:team "a b"'])
})

test("body find prefers explicit terms and ignores exclusions and header filters", () => {
  const query = 'subject:Report team -body:private BODY:"Plan  A" body:other'
  assert.equal(mailBodyFindTerm(query, true), "Plan  A")
  assert.equal(mailBodyFindTerm(query, false), query)
  assert.equal(mailBodyFindTerm('is:unread -body:private "Q1 report" 2026', true), "Q1 report")
  assert.equal(mailBodyFindTerm("from:team subject:budget -body:secret label:reports", true), "")
  assert.equal(mailBodyFindTerm('"body:literal"', true), "body:literal")
})

test("body find choices deduplicate phrases and never offer excluded terms or metadata", () => {
  const q =
    'alpha from:alice body:"Team  A" -body:hidden body:beta alpha beta filetype:pdf "Q4 budget"'
  assert.deepEqual(mailBodyFindTerms(q, true), ["Team  A", "beta", "alpha", "Q4 budget"])
  assert.deepEqual(mailBodyFindTerms(q, false), [q])
  assert.deepEqual(mailBodyFindTerms("is:unread to:sales -subject:FYI", true), [])
})

test("malformed field values fall back to literal webmail hits in the list and reader", () => {
  for (const [filter, literal] of [
    ["is:unlabeled", "is:open"],
    ['-HAS:"inline-image"', '-HAS:"inline"'],
    ["has:eml", "has:images"],
    ["on:yesterday", "on:monday"],
    ["on:2026-02", "on:2026-13"],
    ["after:2028-02-29", "after:2026-02-29"],
    ["before:2026-01-01", "before:2026"],
    ["older_than:1m", "older_than:0m"],
    ['larger:"10 KB"', "larger:10TB"],
    ["attachment-smaller:1G", "attachment-smaller:9223372036854775808"],
    ["filetype:.tar.gz", "filetype:*.gz"],
    ["mime:image/*", "mime:image"],
    ["message-id:<x@example.org>", "message-id:123"],
  ]) {
    const query = filter + " " + literal
    const expected = literal.replaceAll('"', "")
    assert.equal(mailBodyFindTerm(query, true), expected, query)
    for (const pattern of Object.values(mailListPatterns(query, true))) {
      assert.deepEqual(highlights(expected, pattern), [expected], query)
    }
    assert.equal(mailBodyFindTerm(filter, true), "", filter)
    assert.equal(mailListPatterns(filter, true).subject, undefined, filter)
    assert.equal(mailBodyFindTerm(query, false), query)
  }
})
