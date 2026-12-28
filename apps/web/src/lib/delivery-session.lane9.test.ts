// node --import ./scripts/dom/setup.mjs --test src/lib/delivery-session.lane9.test.ts
import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient } from "@tanstack/react-query"
import { api } from "./api"
import { authSessionGeneration, startAuthSession } from "./auth-session"
import {
  eligibleDeliveryTasks,
  finishDeliverySelection,
  runDeliveryTasks,
} from "./mail-delivery-tasks"
import { ApiError } from "./ui-errors"

const items = Array.from({ length: 8 }, (_, index) => ({
  id: "job-" + index,
  mailboxId: "box",
  status: "failed" as const,
}))

// fetch 已返回响应头，读取正文时才切换账号。请求层必须丢弃旧回执，
// 队列调度也必须停下，否则后续请求会在新账号下发出。
for (const action of ["retry", "cancel", "cancelSchedule"] as const) {
  test(
    action + " discards late success bodies and stops the rest of the batch on account change",
    async (t) => {
      const client = new QueryClient()
      t.after(() => client.clear())
      const selected = eligibleDeliveryTasks(items, action)
      const submitted = selected.map((item) => item.id)
      const reads: string[] = []
      const paths: string[] = []
      let release!: () => void
      const resume = new Promise<void>((resolve) => {
        release = resolve
      })
      t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
        paths.push(init.method + " " + path)
        const job = items[paths.length - 1]
        const body =
          action === "cancelSchedule"
            ? { ok: true }
            : { ...job, status: action === "retry" ? "delivered" : "canceled" }
        const response = Response.json(body)
        const read = response.text.bind(response)
        response.text = async () => {
          reads.push(job.id)
          await resume
          return read()
        }
        return response
      })
      const pending = runDeliveryTasks(selected, action, api)
      try {
        await t.waitFor(() => reads.length === 4, { timeout: 2000 })
        startAuthSession(client)
      } finally {
        release()
      }
      const result = await pending
      assert.deepEqual(
        paths,
        submitted.slice(0, 4).map((id) => {
          if (action === "retry") return "POST /api/mail/send-queue/" + id + "/retry"
          if (action === "cancel") return "DELETE /api/mail/send-queue/" + id
          return "DELETE /api/mail/schedule-send/" + id
        })
      )
      assert.ok(result.firstError instanceof ApiError)
      assert.equal(result.firstError.status, 401)
      assert.equal(result.failed, submitted.length)
      assert.equal(result.completed.size, 0)
      assert.deepEqual(finishDeliverySelection(submitted, submitted, result.completed), submitted)
    }
  )
}

test("a 401 with a valid session only fails the affected retry and preserves later selections", async (t) => {
  const generation = authSessionGeneration()
  const selected = items.map((item) => item.id)
  const paths: string[] = []
  t.mock.method(globalThis, "fetch", async (path: string) => {
    paths.push(path)
    const id = path.split("/").at(-2)
    if (id === "job-1")
      return Response.json(
        { error: "operation denied" },
        { status: 401, headers: { "X-BlueMail-Session": "valid" } }
      )
    return Response.json({ id, mailboxId: "box", status: "sending" })
  })
  const result = await runDeliveryTasks(items, "retry", api)
  assert.equal(authSessionGeneration(), generation)
  assert.deepEqual(
    paths,
    selected.map((id) => "/api/mail/send-queue/" + id + "/retry")
  )
  assert.equal(result.failed, 1)
  assert.ok(result.firstError instanceof ApiError)
  assert.equal(result.firstError.status, 401)
  assert.deepEqual(finishDeliverySelection(selected, selected, result.completed), ["job-1"])
  const later = ["job-5"]
  assert.equal(finishDeliverySelection(later, selected, result.completed), later)
})
