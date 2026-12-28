import { QueryClient } from "@tanstack/react-query"
import { startAuthSession } from "./auth-session"
import assert from "node:assert/strict"
import { test } from "node:test"
import {
  eligibleDeliveryTasks,
  finishDeliverySelection,
  runDeliveryTasks,
} from "./mail-delivery-tasks"

const failed = { id: "a", status: "failed" as const, mailboxId: "box" }
const api = {
  retrySendQueue: async (id: string) => ({ ...failed, id, status: "queued" as const }),
  cancelSendQueue: async (id: string) => ({ ...failed, id, status: "canceled" as const }),
  cancelScheduledSend: async () => ({ ok: true }),
}

test("only eligible queue rows reach a retry or cancellation confirmation", () => {
  const items = [
    failed,
    { ...failed, id: "b", retryable: false },
    { ...failed, id: "c", status: "sending" as const },
    { ...failed, id: "d", status: "queued" as const },
  ]
  assert.deepEqual(eligibleDeliveryTasks(items, "retry"), [failed])
  assert.deepEqual(eligibleDeliveryTasks(items, "cancel"), [failed, items[1], items[3]])
  const pending = { ...failed, status: "pending" as const }
  assert.deepEqual(eligibleDeliveryTasks([pending, items[2], failed], "cancelSchedule"), [
    pending,
    failed,
  ])
})

test("retry limits concurrency, continues after errors and preserves later selections", async () => {
  let active = 0
  let max = 0
  const items = Array.from({ length: 20 }, (_, i) => ({ ...failed, id: String(i) }))
  const result = await runDeliveryTasks(items, "retry", {
    ...api,
    retrySendQueue: async (id) => {
      max = Math.max(max, ++active)
      await Promise.resolve()
      active--
      if (id === "1") throw new Error("conflict")
      if (id === "7") return { ...failed, id, mailboxId: "other", status: "queued" }
      return { ...failed, id, status: id === "9" ? "delivered" : "sending" }
    },
  })
  assert.equal(max, 4)
  assert.equal(result.failed, 2)
  const submitted = items.map((item) => item.id)
  assert.deepEqual(finishDeliverySelection(submitted, submitted, result.completed), ["1", "7"])
  const later = ["2"]
  assert.equal(finishDeliverySelection(later, submitted, result.completed), later)
})

test("a mismatched task or negative cancellation receipt cannot confirm success", async () => {
  const result = await runDeliveryTasks([failed], "cancel", {
    ...api,
    cancelSendQueue: () => api.cancelSendQueue("other"),
  })
  assert.equal(result.failed, 1)
  const scheduled = await runDeliveryTasks([failed], "cancelSchedule", {
    ...api,
    cancelScheduledSend: async () => ({ ok: false }),
  })
  assert.equal(scheduled.failed, 1)
  assert.equal((await runDeliveryTasks([failed], "cancelSchedule", api)).failed, 0)
})

test("malformed task IDs never reach a retry or cancel endpoint", async () => {
  let calls = 0
  const unexpected = async () => {
    calls++
    return assert.fail()
  }
  for (const action of ["cancelSchedule", "cancel", "retry"] as const) {
    const result = await runDeliveryTasks([{ ...failed, id: "other/row" }], action, {
      retrySendQueue: unexpected,
      cancelSendQueue: unexpected,
      cancelScheduledSend: unexpected,
    })
    assert.equal(result.failed, 1)
  }
  assert.equal(calls, 0)
})

test("a delayed batch confirmation cannot issue requests in the next account", async () => {
  for (const action of ["retry", "cancel", "cancelSchedule"] as const) {
    const selected = eligibleDeliveryTasks([failed], action)
    startAuthSession(new QueryClient())
    let calls = 0
    const unexpected = async () => {
      calls++
      return assert.fail()
    }
    const result = await runDeliveryTasks(selected, action, {
      retrySendQueue: unexpected,
      cancelSendQueue: unexpected,
      cancelScheduledSend: unexpected,
    })
    assert.equal(calls, 0)
    assert.equal(result.failed, 1)
    assert.equal(result.completed.size, 0)
    assert.equal(
      (await runDeliveryTasks(eligibleDeliveryTasks([failed], action), action, api)).failed,
      0
    )
  }
})

test("switching account during a batch discards late receipts and skips the remaining rows", async () => {
  const selected = eligibleDeliveryTasks(
    Array.from({ length: 8 }, (_, i) => ({ ...failed, id: String(i) })),
    "cancelSchedule"
  )
  const requested: string[] = []
  const pending = runDeliveryTasks(selected, "cancelSchedule", {
    ...api,
    cancelScheduledSend: async (id) => {
      requested.push(id)
      return { ok: true }
    },
  })
  startAuthSession(new QueryClient())
  const result = await pending
  assert.deepEqual(requested, ["0", "1", "2", "3"])
  assert.equal(result.completed.size, 0)
  assert.equal(result.failed, 8)
})
