import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient } from "@tanstack/react-query"
import { startAuthSession } from "./auth-session"
import {
  mailMutationRevisions,
  MailAutoRead,
  MailMutationRevisions,
  mailSessionRevisions,
  requireMailLabelReceipt,
  requireMailMutationReceipt,
} from "./mail-mutation-revisions"

test("label receipts confirm the requested ID and distinguish removing the last label from no reply", () => {
  const label = { id: "l", mailboxId: "box", name: "Team", color: "blue" }
  const applied = { labels: [label] }
  requireMailLabelReceipt(applied, "l", true, "box")
  requireMailLabelReceipt({ labels: [] }, "l", false, "box")
  requireMailLabelReceipt(applied, "other", false)
  assert.throws(() => requireMailLabelReceipt(undefined, "l", false))
  assert.throws(() => requireMailLabelReceipt(applied, "l", false))
  assert.throws(() => requireMailLabelReceipt(applied, "l", true, "another"))
  assert.throws(() => requireMailLabelReceipt(applied, "other", true))
  assert.throws(() => requireMailLabelReceipt({ labels: [{ ...label, id: "" }] }, "l", false))
})

test("a stale message mutation cannot roll back a newer intent", () => {
  const revisions = new MailMutationRevisions()
  const older = revisions.begin("message-1:isRead")
  const newer = revisions.begin("message-1:isRead")

  assert.equal(revisions.isCurrent("message-1:isRead", older), false)
  assert.equal(revisions.isCurrent("message-1:isRead", newer), true)
  assert.equal(revisions.isCurrent("message-2:isRead", older), false)
})

test("released message revisions remain monotonic when a key is reused", () => {
  const revisions = new MailMutationRevisions()
  const flag = revisions.beginFlag("released:isStarred", false)
  flag.settle(true)
  assert.equal(flag.isCurrent(), true)
  flag.release()
  assert.equal(flag.isCurrent(), false)
  const unrelated = revisions.begin("other:isRead")
  const next = revisions.beginFlag("released:isStarred", true)
  assert.equal(next.isCurrent(), true)
  assert.equal(revisions.isCurrent("other:isRead", unrelated), true)
  assert.deepEqual(next.settle(), { value: true, confirmed: false })
  const stale = revisions.beginFlag("released:isStarred", false)
  const current = revisions.beginFlag("released:isStarred", true)
  stale.release()
  assert.equal(current.isCurrent(), true)
})

test("independent message fields have independent mutation revisions", () => {
  const revisions = new MailMutationRevisions()
  const read = revisions.begin("message-1:isRead")
  const star = revisions.begin("message-1:isStarred")

  assert.equal(revisions.isCurrent("message-1:isRead", read), true)
  assert.equal(revisions.isCurrent("message-1:isStarred", star), true)
})

test("writes to one message field run in order and a rejection does not block later writes", async () => {
  const revisions = new MailMutationRevisions()
  const order: string[] = []
  const first = revisions.run("message-1:isRead", async () => {
    order.push("first-start")
    await Promise.resolve()
    order.push("first-end")
    throw new Error("expected failure")
  })
  const second = revisions.run("message-1:isRead", async () => {
    order.push("second")
    return true
  })

  await assert.rejects(first, /expected failure/)
  assert.equal(await second, true)
  assert.deepEqual(order, ["first-start", "first-end", "second"])
})

test("two failed toggles roll back to the initial flag and the next burst takes a fresh snapshot", () => {
  const revisions = new MailMutationRevisions()
  const key = "a:isStarred"
  const first = revisions.beginFlag(key, false)
  const second = revisions.beginFlag(key, true)
  assert.equal(first.settle(), undefined)
  assert.deepEqual(second.settle(), { value: false, confirmed: false })
  const next = revisions.beginFlag(key, true)
  assert.equal(second.isCurrent(), false)
  assert.deepEqual(next.settle(), { value: true, confirmed: false })
})

test("rapid toggles derive their targets from intent before cache updates settle", () => {
  const revisions = new MailMutationRevisions()
  const key = "a:isStarred"
  const firstTarget = revisions.toggleFlag(key, false)
  const secondTarget = revisions.toggleFlag(key, false)
  assert.equal(firstTarget, true)
  assert.equal(secondTarget, false)

  const first = revisions.beginFlag(key, false)
  const second = revisions.beginFlag(key, false)
  assert.equal(first.settle(firstTarget), undefined)
  assert.deepEqual(second.settle(secondTarget), { value: false, confirmed: true })
})

test("a failed latest write retains the last confirmed value independently per field", () => {
  const revisions = new MailMutationRevisions()
  const first = revisions.beginFlag("a:isRead", true)
  const second = revisions.beginFlag("a:isRead", false)
  const star = revisions.beginFlag("a:isStarred", false)
  assert.equal(first.settle(false), undefined)
  assert.deepEqual(star.settle(true), { value: true, confirmed: true })
  assert.deepEqual(second.settle(), { value: false, confirmed: true })
  assert.deepEqual(revisions.beginFlag("b:isRead", undefined).settle(), {
    value: undefined,
    confirmed: false,
  })
})

test("manual unread on another row cannot re-enable auto-read for the open message", () => {
  const guard = new MailAutoRead()
  guard.select("a")
  guard.suppress("a")
  guard.suppress("b")
  guard.select("a")
  assert.equal(guard.claim("a"), false)
  guard.select("b")
  guard.suppress("a")
  assert.equal(guard.claim("b"), true)
  assert.equal(guard.claim("b"), false)
  guard.select("a")
  assert.equal(guard.claim("a"), true)
})

test("row opening and detail arrival share one auto-read attempt until the reader closes", () => {
  const guard = new MailAutoRead()
  guard.select("a")
  guard.suppress("a")
  guard.select("a")
  assert.equal(guard.claim("a"), false)
  guard.select("")
  assert.equal(guard.claim("a"), false)
  guard.select("a")
  assert.equal(guard.claim("a"), true)
})

test("only matching receipts confirm moves and individual flag changes", () => {
  requireMailMutationReceipt({ ok: true })
  requireMailMutationReceipt({ ok: true, read: false }, "read", false)
  requireMailMutationReceipt({ ok: true, starred: true }, "starred", true)
  for (const result of [null, undefined, { ok: false }]) {
    assert.throws(() => requireMailMutationReceipt(result))
  }
  for (const result of [{ ok: true }, { ok: true, read: true }, { ok: false, read: false }]) {
    assert.throws(() => requireMailMutationReceipt(result, "read", false))
  }
  assert.throws(() => requireMailMutationReceipt({ ok: true, read: true }, "starred", true))
})

test("a mismatched echo cannot advance the rollback baseline for a queued toggle", async () => {
  const revisions = new MailMutationRevisions()
  const key = "a:isRead"
  const first = revisions.beginFlag(key, false)
  const second = revisions.beginFlag(key, true)
  await assert.rejects(
    revisions.run(key, async () => {
      requireMailMutationReceipt({ ok: true, read: false }, "read", true)
    })
  )
  first.settle()
  assert.deepEqual(second.settle(), { value: false, confirmed: false })
})

test("an older receipt does not replace the target of the latest queued toggle", () => {
  const revisions = new MailMutationRevisions()
  const key = "a:isStarred"
  const firstTarget = revisions.toggleFlag(key, false)
  const first = revisions.beginFlag(key, false)
  const secondTarget = revisions.toggleFlag(key, true)
  const second = revisions.beginFlag(key, true)
  assert.equal(secondTarget, false)
  assert.equal(first.settle(firstTarget), undefined)

  const thirdTarget = revisions.toggleFlag(key, false)
  const third = revisions.beginFlag(key, false)
  assert.equal(thirdTarget, true)
  second.settle(secondTarget)
  assert.deepEqual(third.settle(thirdTarget), { value: true, confirmed: true })
})

test("manual unread reverses an in-flight auto-read even before the cache changes", () => {
  const revisions = new MailMutationRevisions()
  const key = "a:isRead"
  const automatic = revisions.beginFlag(key, false, true)
  const target = revisions.toggleFlag(key, false)
  assert.equal(target, false)
  const manual = revisions.beginFlag(key, false, target)
  assert.equal(automatic.settle(true), undefined)
  assert.deepEqual(manual.settle(), { value: true, confirmed: true })
})

test("a third click during rollback reverses the confirmed value and survives stale release", () => {
  const revisions = new MailMutationRevisions()
  const key = "m:isStarred"
  const first = revisions.beginFlag(key, true, false)
  first.settle(false)
  const second = revisions.beginFlag(key, false, true)
  first.release()
  assert.deepEqual(second.settle(), { value: false, confirmed: true })
  const target = revisions.toggleFlag(key, true)
  assert.equal(target, true)
  const third = revisions.beginFlag(key, false, target)
  second.release()
  assert.deepEqual(third.settle(), { value: false, confirmed: true })
  third.release()
  assert.equal(revisions.toggleFlag(key, true), false)
})

test("a remounted reader serializes a manual unread behind a slow auto-read", async () => {
  const client = new QueryClient()
  const first = mailMutationRevisions(client)
  const key = "m:isRead"
  const automatic = first.beginFlag(key, false, true)
  let finish!: () => void
  const gate = new Promise<void>((resolve) => {
    finish = resolve
  })
  const writes: boolean[] = []
  const reading = first.run(key, async () => {
    await gate
    writes.push(true)
    return automatic.settle(true)
  })
  const next = mailMutationRevisions(client)
  const manual = next.beginFlag(key, true, false)
  const marking = next.run(key, async () => {
    writes.push(false)
    return manual.settle(false)
  })
  await new Promise<void>((resolve) => setImmediate(resolve))
  finish()
  const results = await Promise.all([reading, marking])
  assert.deepEqual(writes, [true, false])
  assert.deepEqual(results, [undefined, { value: false, confirmed: true }])
  assert.notEqual(mailMutationRevisions(new QueryClient()), first)
  manual.release()
})

test("changing sessions discards queued writes and invalidates pending flag receipts", async () => {
  const client = new QueryClient()
  const previous = mailMutationRevisions(client)
  const key = "m:isStarred"
  const old = previous.beginFlag(key, false, true)
  let started!: () => void
  const pending = new Promise<void>((resolve) => {
    started = resolve
  })
  let finish!: () => void
  const gate = new Promise<void>((resolve) => {
    finish = resolve
  })
  const writing = previous.run(key, async () => {
    started()
    await gate
    return old.settle(true)
  })
  await pending
  let submitted = false
  const queued = previous.run(key, async () => {
    submitted = true
  })
  startAuthSession(client)
  const next = mailMutationRevisions(client)
  finish()
  await assert.rejects(queued)
  assert.equal(submitted, false)
  assert.equal(await writing, undefined)
  assert.equal(old.isCurrent(), false)
  assert.equal(next.toggleFlag(key, false), true)
  assert.equal(await next.run(key, async () => "new"), "new")
})

test("a fresh login ignores old receipts for a reused message ID", async () => {
  const client = new QueryClient()
  const session = mailSessionRevisions(client)
  const key = "m:isRead"
  const first = session.beginFlag(key, false, true)
  assert.equal(mailSessionRevisions(client), session)
  assert.notEqual(mailSessionRevisions(new QueryClient()), session)
  startAuthSession(client)
  const next = mailSessionRevisions(client)
  assert.notEqual(next, session)
  assert.equal(first.isCurrent(), false)
  const current = next.beginFlag(key, true, false)
  assert.equal(await next.run(key, async () => false), false)
  assert.equal(first.settle(true), undefined)
  assert.deepEqual(current.settle(false), { value: false, confirmed: true })
  current.release()
})
