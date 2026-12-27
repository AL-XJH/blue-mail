import assert from "node:assert/strict"
import { test } from "node:test"
import { createMailSearch, senderSearchQuery } from "./mail-search"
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
