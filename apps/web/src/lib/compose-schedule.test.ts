import type { ScheduleSendPayload } from "./api-types"
import assert from "node:assert/strict"
import { test } from "node:test"
import { ComposeDeliveryInterrupted, guardComposeDelivery } from "./compose-delivery"
import { ApiError } from "./ui-errors"
import {
  submitScheduledBatch,
  ScheduleRollbackError,
  relativeScheduledTime,
  scheduledTimeFeedback,
  validateScheduledLocalTime,
} from "./compose-schedule"

test("scheduled local times must be valid, more than a minute ahead, and within one year", () => {
  const now = new Date(2026, 0, 1, 10, 0, 0, 0).getTime()
  assert.deepEqual(validateScheduledLocalTime("2026-01-01T10:01", now), {
    ok: false,
    reason: "past",
  })
  assert.equal(validateScheduledLocalTime("2026-01-01T10:02", now).ok, true)
  assert.equal(validateScheduledLocalTime("2027-01-01T10:00", now).ok, true)
  assert.deepEqual(validateScheduledLocalTime("2027-01-01T10:01", now), {
    ok: false,
    reason: "too-far",
  })
  assert.deepEqual(validateScheduledLocalTime("2026-02-30T10:00", now), {
    ok: false,
    reason: "invalid",
  })
  assert.deepEqual(validateScheduledLocalTime("", now), { ok: false, reason: "invalid" })
})

test("schedule feedback includes local offset, elapsed duration and the strict one-minute cutoff", (t) => {
  const prior = process.env.TZ
  process.env.TZ = "Asia/Kathmandu"
  t.after(() => {
    if (prior === undefined) delete process.env.TZ
    else process.env.TZ = prior
  })
  const now = new Date(2026, 0, 1, 10, 0).getTime()
  const value = "2026-01-02T11:02"
  const preview = scheduledTimeFeedback(value, now)
  assert.ok(preview.ok)
  assert.equal(preview.message, "周五（UTC+05:45），约 1 天 1 小时 2 分钟后发送。")
  const target = preview.date.getTime()
  assert.equal(scheduledTimeFeedback(value, target - 60_001).ok, true)
  const expired = scheduledTimeFeedback(value, target - 60_000)
  assert.ok(!expired.ok)
  assert.equal(expired.reason, "past")
  assert.ok(expired.message.includes("超过 1 分钟"))
  assert.equal(scheduledTimeFeedback("", now).ok, false)
  assert.equal(scheduledTimeFeedback("2027-01-02T11:02", now).ok, false)
})

test("nonexistent daylight-saving wall-clock times are rejected instead of normalized", (t) => {
  const prior = process.env.TZ
  process.env.TZ = "America/New_York"
  t.after(() => {
    if (prior === undefined) delete process.env.TZ
    else process.env.TZ = prior
  })
  const now = new Date(2026, 0, 1, 0, 0).getTime()
  assert.deepEqual(validateScheduledLocalTime("2026-03-08T02:30", now), {
    ok: false,
    reason: "invalid",
  })
  assert.equal(validateScheduledLocalTime("2026-03-08T03:30", now).ok, true)
})

test("relative presets keep the second repeated hour and never round earlier than requested", (t) => {
  const prior = process.env.TZ
  process.env.TZ = "America/New_York"
  t.after(() => {
    if (prior === undefined) delete process.env.TZ
    else process.env.TZ = prior
  })
  for (const [start, minutes, step, expected] of [
    ["2026-11-01T00:25:42-04:00", 120, 1, "2026-11-01T01:26"],
    ["2026-11-01T01:50:00-04:00", 30, 1, "2026-11-01T01:20"],
    ["2026-11-01T01:28:01-04:00", 30, 5, "2026-11-01T01:00"],
  ] as const) {
    const now = Date.parse(start)
    const { value, instant } = relativeScheduledTime(minutes, now, step)
    assert.equal(value, expected)
    assert.ok(instant >= now + minutes * 60_000)
    const result = validateScheduledLocalTime(value, now, instant)
    assert.ok(result.ok)
    assert.equal(result.date.getTimezoneOffset(), 300)
    const feedback = scheduledTimeFeedback(value, now, instant)
    assert.ok(feedback.ok)
    assert.ok(feedback.message.includes("UTC-05:00"))
    assert.equal(feedback.date.getTime(), instant)
    if (minutes === 120) {
      assert.equal(feedback.message, "周日（UTC-05:00），约 2 小时 1 分钟后发送。")
    }
    assert.equal(result.date.getTime(), instant)
    assert.deepEqual(validateScheduledLocalTime(value, instant, instant), {
      ok: false,
      reason: "past",
    })
    assert.equal(validateScheduledLocalTime("2026-11-01T03:00", now, instant).ok, false)
  }
})

const makeBatch = (batchId: string) =>
  ["a", "b", "c"].map((name) => ({
    batchId,
    mailboxId: "box",
    sendAt: "2030-01-01T10:00:00Z",
    to: [name + "@example.org"],
    cc: [],
    bcc: [],
    subject: "test",
    html: "",
    text: "hello",
    attachments: [],
  }))
const scheduled = (payload: ScheduleSendPayload) => ({
  ...payload,
  mailboxId: "box",
  id: payload.batchId + "-" + payload.to[0].split("@")[0],
  status: "pending" as const,
  createdAt: "",
  updatedAt: "",
  snippet: payload.text,
})

test("a fully canceled batch retries at the original time without reusing canceled IDs", async () => {
  let token = "first"
  const canceled: string[] = []
  const failure = new ApiError(429, "busy")
  const create = async (payload: ScheduleSendPayload) => {
    const row = scheduled(payload)
    if (canceled.includes(row.id)) throw new ApiError(409, "canceled")
    if (row.id === "first-b") throw failure
    return row
  }
  const submit = () =>
    submitScheduledBatch(
      makeBatch(token),
      create,
      async (id) => {
        canceled.push(id)
        return { ok: true }
      },
      () => {
        token = "second"
      }
    )
  await assert.rejects(submit(), failure)
  assert.deepEqual(canceled, ["first-a"])
  assert.equal((await submit()).length, 3)
})

test("an ambiguous create or cancellation warns and keeps the batch identity", async () => {
  for (const failure of [new Error("timeout"), new ApiError(429, "busy")]) {
    const attempted: string[] = []
    let renewed = false
    await assert.rejects(
      submitScheduledBatch(
        makeBatch("first"),
        async (payload) => {
          if (payload.to[0].startsWith("c")) throw failure
          return scheduled(payload)
        },
        async (id) => {
          attempted.push(id)
          return { ok: !(failure instanceof ApiError && id.endsWith("-a")) }
        },
        () => {
          renewed = true
        }
      ),
      (error) => error instanceof ScheduleRollbackError && error.unconfirmed === 1
    )
    assert.equal(renewed, false)
    assert.equal(attempted.length, 2)
  }
})

test("a repeated ID or another recipient's schedule stops the batch before the next row", async () => {
  for (const duplicate of [true, false]) {
    const batch = makeBatch("batch")
    const first = scheduled(batch[0])
    let attempts = 0
    const canceled: string[] = []
    await assert.rejects(
      submitScheduledBatch(
        batch,
        async (payload) => {
          if (++attempts === 1) return first
          const row = scheduled(payload)
          return duplicate ? { ...row, id: first.id } : { ...row, to: first.to }
        },
        async (id) => {
          canceled.push(id)
          return { ok: true }
        },
        () => assert.fail("uncertain results must keep the same batch ID")
      ),
      (error) => error instanceof ScheduleRollbackError && error.unconfirmed === 1
    )
    assert.equal(attempts, 2)
    assert.deepEqual(canceled, [first.id])
  }
})

test("revoked scheduling access rolls back only submitted rows without an ambiguous create", async () => {
  const state = {
    active: true,
    senderId: "box",
    canSend: true,
    canSchedule: true,
    draftConflict: false,
  }
  const posted: string[] = []
  const canceled: string[] = []
  let renewed = false
  await assert.rejects(
    submitScheduledBatch(
      makeBatch("batch"),
      guardComposeDelivery(
        () => state,
        true,
        async (payload: ScheduleSendPayload) => {
          posted.push(payload.to[0])
          state.canSchedule = false
          return scheduled(payload)
        }
      ),
      async (id) => {
        canceled.push(id)
        return { ok: true }
      },
      () => {
        renewed = true
      }
    ),
    ComposeDeliveryInterrupted
  )
  assert.deepEqual(posted, ["a@example.org"])
  assert.deepEqual(canceled, ["batch-a"])
  assert.equal(renewed, true)
})

test("an invalid schedule ID never becomes a rollback target", async () => {
  const canceled: string[] = []
  await assert.rejects(
    submitScheduledBatch(
      makeBatch("batch"),
      async (payload) => {
        const row = scheduled(payload)
        return row.id === "batch-a" ? row : { ...row, id: "bad/id" }
      },
      async (id) => {
        canceled.push(id)
        return { ok: true }
      },
      () => assert.fail()
    ),
    ScheduleRollbackError
  )
  assert.deepEqual(canceled, ["batch-a"])
})

test("a replay returning edited draft content is neither acknowledged nor canceled", async () => {
  const attempted: string[] = []
  const canceled: string[] = []
  await assert.rejects(
    submitScheduledBatch(
      makeBatch("batch"),
      async (payload) => {
        attempted.push(payload.to[0])
        return { ...scheduled(payload), snippet: "different message" }
      },
      async (id) => {
        canceled.push(id)
        return { ok: true }
      },
      () => assert.fail()
    ),
    ScheduleRollbackError
  )
  assert.deepEqual(attempted, ["a@example.org"])
  assert.deepEqual(canceled, [])
})
