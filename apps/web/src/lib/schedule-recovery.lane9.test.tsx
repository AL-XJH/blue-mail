// node --import ./scripts/dom/setup.mjs --test src/lib/schedule-recovery.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { ComposeDialog } from "../components/mail-compose-dialog"
import type { DraftPayload, Mailbox, ScheduleSendPayload } from "./api-types"

globalThis.DOMParser = window.DOMParser
window.HTMLElement.prototype.scrollIntoView = () => {}
after(() => window.close())

const mailbox: Mailbox = {
  id: "box",
  address: "writer@example.test",
  userId: "writer",
  domainId: "example",
  localPart: "writer",
  displayName: "Writer",
  quotaMb: 50,
  status: "active",
  createdAt: "2026-01-01T00:00:00Z",
}
const recipients = ["one@example.test", "two@example.test", "blind@example.test"]

async function click(label: string) {
  const button = [...document.querySelectorAll("button")].find((node) => node.textContent === label)
  assert.ok(button && !button.disabled, "missing or disabled: " + label)
  await act(async () => button.click())
}

for (const linked of [true, false]) {
  test(
    linked
      ? "a stale schedule replay protects the original and detects a new schedule on its copy"
      : "a stale schedule replay rolls back only confirmed rows and isolates the next batch on a copy",
    async (t) => {
      const client = new QueryClient({
        defaultOptions: { queries: { gcTime: Infinity, retry: false } },
      })
      const root = createRoot(document.getElementById("root")!)
      t.after(async () => {
        await act(async () => root.unmount())
        client.clear()
      })
      const requests: string[] = []
      const schedules: ScheduleSendPayload[] = []
      const copies: DraftPayload[] = []
      const sent: string[] = []
      const list = "/api/mail/scheduled-sends?mailboxId=box"
      const create = "/api/mail/schedule-send"
      const original = "/api/mail/messages/original?markRead=0"
      const copy = "/api/mail/messages/copy?markRead=0"
      const detail = {
        mailboxId: mailbox.id,
        folder: "Drafts",
        from: mailbox.address,
        isRead: true,
        isStarred: false,
        subject: "Review",
        bodyText: "body",
        to: [recipients[0]],
        cc: [recipients[1]],
        bcc: [recipients[2]],
      }
      t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
        if (path === "/api/public/settings") return Response.json({})
        const method = init.method ?? "GET"
        requests.push(method + " " + path)
        if (path === list)
          return Response.json({
            items:
              linked && copies.length
                ? [{ id: "foreign", mailboxId: mailbox.id, draftId: "copy", status: "pending" }]
                : [],
          })
        if (path === original) return Response.json({ ...detail, id: "original", imapModseq: 7 })
        if (path === copy) return Response.json({ ...detail, id: "copy", imapModseq: 12 })
        if (path === "/api/mail/drafts" && method === "POST") {
          const body: DraftPayload = JSON.parse(String(init.body))
          copies.push(body)
          return Response.json(
            { ...detail, id: "copy", bodyText: body.text, imapModseq: 12 },
            { status: 201 }
          )
        }
        if (path === create && method === "POST") {
          const body: ScheduleSendPayload = JSON.parse(String(init.body))
          schedules.push(body)
          const stale = schedules.length === 2
          return Response.json(
            {
              id: "row-" + schedules.length,
              mailboxId: body.mailboxId,
              draftId: body.draftId,
              subject: body.subject,
              snippet: stale ? "changed elsewhere" : "body",
              to: body.to,
              status: "pending",
              sendAt: body.sendAt,
            },
            { status: stale ? 200 : 201 }
          )
        }
        if (path === create + "/row-1" && method === "DELETE") return Response.json({ ok: true })
        return new Response(null, { status: 500 })
      })
      await act(async () =>
        root.render(
          <QueryClientProvider client={client}>
            <ComposeDialog
              open
              mailbox={mailbox}
              draft={{
                key: "reply",
                id: "original",
                mailboxId: mailbox.id,
                imapModseq: 7,
                subject: detail.subject,
                text: detail.bodyText,
                to: recipients[0],
                cc: recipients[1],
                bcc: recipients[2],
              }}
              canSend
              canSchedule
              canManageDrafts
              canUseContacts={false}
              canManageSignatures={false}
              onOpenChange={() => assert.fail("unexpected close")}
              onSent={(kind, id) => sent.push(kind + "/" + id)}
            />
          </QueryClientProvider>
        )
      )
      await act(async () => document.getElementById("compose-send-separately")!.click())
      await click("定时")
      await click("确认定时")
      const first = [
        "GET " + list,
        "GET " + original,
        "POST " + create,
        "POST " + create,
        "DELETE " + create + "/row-1",
      ]
      assert.deepEqual(requests, first)
      assert.deepEqual(sent, [])
      assert.ok(document.body.textContent!.includes("定时发送结果未确认"))
      assert.deepEqual(
        schedules.map((row) => row.draftId),
        ["original", undefined]
      )
      const oldBatch = schedules[0].batchId
      assert.ok(oldBatch && oldBatch === schedules[1].batchId)
      // 先另存，再排期。上一批的结果不明，不能跳过新草稿的关联检查。
      await click("另存草稿")
      assert.equal(copies.length, 1)
      assert.ok(copies[0].clientToken && copies[0].clientToken !== oldBatch)
      assert.equal("baseModseq" in copies[0], false)
      assert.deepEqual(copies[0].bcc, [recipients[2]])
      await click("定时")
      await click("确认定时")
      await click("继续分别定时发送")
      const next = [...first, "POST /api/mail/drafts", "GET " + list]
      if (linked) {
        assert.deepEqual(requests, next)
        assert.deepEqual(sent, [])
        assert.ok(document.body.textContent!.includes("原草稿已关联定时发送"))
      } else {
        assert.deepEqual(requests, [
          ...next,
          "GET " + copy,
          ...recipients.map(() => "POST " + create),
        ])
        assert.deepEqual(sent, ["scheduled/box"])
        const fresh = schedules.slice(2)
        assert.deepEqual(
          fresh.map((row) => row.draftId),
          ["copy", undefined, undefined]
        )
        assert.ok(fresh[0].batchId && fresh[0].batchId !== oldBatch)
        assert.ok(
          fresh.every((row) => row.batchId === fresh[0].batchId && row.sendAt === fresh[0].sendAt)
        )
      }
      for (const batch of [schedules.slice(0, 2), schedules.slice(2)]) {
        assert.equal(new Set(batch.map((row) => row.clientToken)).size, batch.length)
        for (const [i, row] of batch.entries()) {
          assert.deepEqual(row.to, [recipients[i]])
          assert.deepEqual(row.cc, [])
          assert.deepEqual(row.bcc, [])
        }
      }
    }
  )
}
