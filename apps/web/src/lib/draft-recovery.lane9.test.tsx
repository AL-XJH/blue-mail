// Run with the optional jsdom installation described in scripts/README.md:
// node --import ./scripts/dom/setup.mjs --test src/lib/draft-recovery.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { ComposeDialog } from "../components/mail-compose-dialog"
import type { DraftPayload, Mailbox } from "./api-types"

globalThis.DOMParser = window.DOMParser
globalThis.FileReader = window.FileReader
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

async function click(label: string) {
  const button = [...document.querySelectorAll("button")].find((node) => node.textContent === label)
  assert.ok(button && !button.disabled, "missing or disabled button: " + label)
  await act(async () => button.click())
}

function isDirty() {
  const leave = new Event("beforeunload", { cancelable: true })
  window.dispatchEvent(leave)
  return leave.defaultPrevented
}

for (const scenario of ["deleted", "replaced"] as const) {
  test(
    scenario === "deleted"
      ? "404 while saving reuploads unchanged original files under a fresh draft identity"
      : "413 then 409 rechecks attachment identity before override and saves local files only in a copy",
    async (t) => {
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: Infinity } },
      })
      const root = createRoot(document.getElementById("root")!)
      t.after(async () => {
        await act(async () => root.unmount())
        client.clear()
      })
      const requests: { path: string; body: DraftPayload }[] = []
      const reads: string[] = []
      const unexpected: string[] = []
      const original = new window.File(["old"], "notes.txt", { type: "text/plain" })
      const draft = {
        id: "draft",
        folder: "Drafts",
        mailboxId: "box",
        subject: "local",
        from: mailbox.address,
        to: [],
        cc: [],
        isRead: true,
        isStarred: false,
        imapModseq: 7,
      }
      const originalPath = "/api/mail/drafts/draft"
      const createPath = "/api/mail/drafts"
      t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
        if (path === "/api/public/settings") return Response.json({})
        if (path.startsWith("/api/mail/messages/")) {
          reads.push(path)
          // 名称和大小不变，只有附件 ID 表明另一个窗口已经替换了原件。
          return Response.json({
            ...draft,
            imapModseq: 8,
            attachments: [
              { id: "remote", messageId: "draft", filename: "notes.txt", sizeBytes: 3 },
            ],
          })
        }
        if (init.method === "POST" && (path === originalPath || path === createPath)) {
          const body: DraftPayload = JSON.parse(String(init.body))
          requests.push({ path, body })
          if (path === originalPath) {
            const status = scenario === "deleted" ? 404 : requests.length === 1 ? 413 : 409
            return Response.json({ error: "draft changed" }, { status })
          }
          return Response.json(
            {
              ...draft,
              id: "copy",
              subject: body.subject,
              bodyText: body.text,
              imapModseq: 10,
              attachments: body.attachments?.map((file, i) => ({
                id: "copy-" + i,
                messageId: "copy",
                filename: file.filename,
                sizeBytes: 3,
              })),
            },
            { status: 201 }
          )
        }
        unexpected.push(path)
        return new Response(null, { status: 500 })
      })
      await act(async () =>
        root.render(
          <QueryClientProvider client={client}>
            <ComposeDialog
              mailbox={mailbox}
              open
              draft={{
                key: "edit",
                id: draft.id,
                mailboxId: mailbox.id,
                subject: draft.subject,
                imapModseq: 7,
                attachmentIds: ["old"],
                files: [original],
              }}
              canSend
              canManageDrafts
              canSchedule={false}
              canUseContacts={false}
              canManageSignatures={false}
              onOpenChange={() => assert.fail("composer closed during recovery")}
              onSent={() => assert.fail("unexpected send")}
            />
          </QueryClientProvider>
        )
      )
      if (scenario === "deleted") {
        const field = document.querySelector<HTMLInputElement>('input[placeholder="输入主题"]')!
        await act(async () => {
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(
            field,
            "new subject"
          )
          field.dispatchEvent(new Event("input", { bubbles: true }))
        })
      } else {
        const picker = document.querySelector<HTMLInputElement>("input[type=file]")!
        Object.defineProperty(picker, "files", {
          value: [new window.File(["new"], "second.txt", { type: "text/plain" })],
        })
        await act(async () => {
          picker.dispatchEvent(new Event("change", { bubbles: true }))
        })
      }
      assert.ok(isDirty())
      await click("存草稿")
      if (scenario === "replaced") {
        await act(async () => {
          await t.waitFor(() => requests.length >= 2, { timeout: 3000 })
        })
        assert.deepEqual(
          requests.map((r) => r.body.baseModseq),
          [7, 7]
        )
        assert.equal(requests[0].body.attachments?.length, 2)
        assert.equal("attachments" in requests[1].body, false)
        await click("覆盖保存")
        assert.deepEqual(reads, ["/api/mail/messages/draft?markRead=0"])
        assert.equal(requests.length, 2)
        assert.ok(isDirty())
        await click("另存草稿")
      } else {
        assert.equal("attachments" in requests[0].body, false)
        assert.equal(requests[0].body.baseModseq, 7)
      }
      await act(async () => {
        await t.waitFor(() => requests.some((r) => r.path === createPath), { timeout: 3000 })
      })
      assert.deepEqual(unexpected, [])
      assert.deepEqual(
        requests.map((r) => r.path),
        scenario === "deleted"
          ? [originalPath, createPath]
          : [originalPath, originalPath, createPath]
      )
      const copy = requests.at(-1)!.body
      assert.ok(copy.clientToken && copy.clientToken !== requests[0].body.clientToken)
      assert.equal("baseModseq" in copy, false)
      assert.equal(copy.subject, scenario === "deleted" ? "new subject" : "local")
      const files = [{ filename: "notes.txt", contentType: "text/plain", contentBase64: "b2xk" }]
      if (scenario === "replaced")
        files.push({ filename: "second.txt", contentType: "text/plain", contentBase64: "bmV3" })
      assert.deepEqual(copy.attachments, files)
      assert.equal(isDirty(), false)
      assert.ok(document.body.textContent?.includes("草稿已保存"))
    }
  )
}
