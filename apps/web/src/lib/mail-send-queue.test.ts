import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient } from "@tanstack/react-query"
import { startAuthSession } from "./auth-session"
import { prepareQueueClear } from "./mail-send-queue"

const receipt = { ok: true, canceled: 1, cleared: 3, sending: 2 }

test("queue clear posts only to the confirmed mailbox and never falls back to the default", async () => {
  let selected = "other&mailboxId=wrong"
  const clear = prepareQueueClear(selected)
  selected = "new"
  let calls = 0
  const request: typeof fetch = async (path, init) => {
    calls++
    const url = new URL(String(path), "https://example.org")
    assert.equal(url.pathname, "/api/mail/send-queue/clear")
    assert.deepEqual(url.searchParams.getAll("mailboxId"), ["other&mailboxId=wrong"])
    assert.notEqual(url.searchParams.get("mailboxId"), selected)
    assert.equal(init?.method, "POST")
    assert.equal(init?.redirect, "error")
    return Response.json(receipt)
  }
  assert.deepEqual(await clear(() => {}, request), receipt)
  await assert.rejects(prepareQueueClear(" ")(() => {}, request))
  assert.equal(calls, 1)
})

test("queue clear requires valid counts and cannot run a prior session's confirmation", async () => {
  const clear = prepareQueueClear("b")
  for (const result of [
    null,
    { ok: true },
    { ...receipt, ok: false },
    { ...receipt, cleared: -1 },
  ]) {
    await assert.rejects(
      clear(
        () => {},
        async () => Response.json(result)
      )
    )
  }
  let called = false
  startAuthSession(new QueryClient())
  await assert.rejects(
    clear(
      () => {},
      async () => {
        called = true
        return Response.json(receipt)
      }
    )
  )
  assert.equal(called, false)
})
