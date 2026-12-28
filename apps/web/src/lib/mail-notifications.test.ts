import assert from "node:assert/strict"
import { test } from "node:test"
import type { MailMessage } from "./api-types"
import { inboxArrivals } from "./mail-notifications"

function row(id: string, time: string, mailboxId = "box") {
  return {
    id,
    receivedAt: "2026-12-01T" + time,
    mailboxId,
    folder: "Inbox",
    from: "sender@example.org",
    subject: id,
    snippet: "",
    isRead: false,
    isStarred: false,
  } as MailMessage
}

test("new inbox arrivals compare instants through trimmed zeros and sub-millisecond precision", () => {
  let previous = inboxArrivals([row("a", "00:00:00Z")], "box")
  assert.deepEqual(previous.arrivals, [])
  for (const time of ["00:00:00.1Z", "00:00:00.100000001Z", "00:00:00.10000001Z", "00:00:01Z"]) {
    const message = row(time.replaceAll(":", "").replace(".", ""), time)
    previous = inboxArrivals([message], "box", previous.state)
    assert.deepEqual(previous.arrivals, [message])
    assert.deepEqual(inboxArrivals([message], "box", previous.state).arrivals, [])
  }
})

test("same-time deliveries notify once, even across empty, stale or unrelated probes", () => {
  const first = row("a", "08:00:00.5+08:00")
  const second = row("b", "00:00:00.500Z")
  const older = row("old", "00:00:00Z")
  const initial = inboxArrivals([], "box")
  const loaded = inboxArrivals([first], "box", initial.state)
  assert.deepEqual(loaded.arrivals, [first])
  const stale = inboxArrivals([older, row("other", "13:00:00Z", "other")], "box", loaded.state)
  assert.deepEqual(stale.arrivals, [])
  const next = inboxArrivals([first, second, older], "box", stale.state)
  assert.deepEqual(next.arrivals, [second])
  assert.deepEqual(inboxArrivals([second, first], "box", next.state).arrivals, [])
})

test("inbox probes ignore malformed, unrelated and duplicate rows without advancing the clock", () => {
  const first = row("a", "00:00:00Z")
  const initial = inboxArrivals([first], "box")
  const later = row("later", "12:00:00Z")
  const next = row("b", "01:00:00Z")
  const batch = [
    { ...later, id: "invalid/id" },
    { ...later, externalAccountId: "remote" },
    { ...later, folder: "Sent" },
    { ...later, fromName: 5 },
    { ...later, receivedAt: null },
    next,
    next,
  ] as MailMessage[]
  const result = inboxArrivals(batch, "box", initial.state)
  assert.deepEqual(result.arrivals, [next])
  assert.deepEqual(inboxArrivals([later], "box", result.state).arrivals, [later])
  assert.deepEqual(
    inboxArrivals([null] as unknown as MailMessage[], "box", result.state).state,
    result.state
  )
  assert.deepEqual(inboxArrivals({} as MailMessage[], "box", result.state).state, result.state)
})

test("only real RFC3339 instants can advance the arrival watermark", () => {
  const first = row("first", "00:00:00Z")
  const previous = inboxArrivals([first], "box").state
  const malformed = [
    "9999",
    "2099-01-01T00:00:00",
    "2099-01-01T24:00:00Z",
    "2099-02-29T10:00:00Z",
    "2100-02-29T10:00:00+03:00",
    "2099-01-01T00:00:00.1234567890Z",
    "2099-01-01T12:00:00+25:30",
  ].map((receivedAt, i) => ({ ...first, id: "bad" + i, receivedAt }))
  const result = inboxArrivals(malformed, "box", previous)
  assert.deepEqual(result, { state: previous, arrivals: [] })
  const leap = { ...first, id: "leap", receivedAt: "2028-02-29T00:00:00.000000001+01:00" }
  const arrival = inboxArrivals([leap], "box", result.state)
  assert.deepEqual(arrival.arrivals, [leap])
  assert.equal(arrival.state.latest, BigInt(Date.parse("2028-02-28T23:00:00Z")) * 1000000n + 1n)
})
