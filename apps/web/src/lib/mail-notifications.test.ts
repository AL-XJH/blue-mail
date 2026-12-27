import assert from "node:assert/strict"
import { test } from "node:test"
import { inboxArrivals } from "./mail-notifications"

function row(id: string, time: string, mailboxId = "box") {
  return { id, receivedAt: "2026-12-01T" + time, mailboxId }
}

test("new inbox arrivals compare instants through trimmed zeros and sub-millisecond precision", () => {
  let previous = inboxArrivals([row("a", "00:00:00Z")], "box")
  assert.deepEqual(previous.arrivals, [])
  for (const time of ["00:00:00.1Z", "00:00:00.100000001Z", "00:00:00.10000001Z", "00:00:01Z"]) {
    const message = row(time, time)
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
