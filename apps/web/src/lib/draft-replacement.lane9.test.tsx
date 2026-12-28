// With jsdom from scripts/README.md, run from apps/web using
// node --import ./scripts/dom/setup.mjs --test src/lib/draft-replacement.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { ComposeDialog } from "../components/mail-compose-dialog"
import type { DraftPayload, Mailbox } from "./api-types"

globalThis.DOMParser = window.DOMParser
globalThis.FileReader = window.FileReader
globalThis.File = window.File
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
  const button = [...document.querySelectorAll("button")].find(
    (node) => node.getAttribute("aria-label") === label || node.textContent === label
  )
  assert.ok(button && !button.disabled, "missing or disabled button: " + label)
  await act(async () => button.click())
}

async function rename(from: string, to: string) {
  await click("重命名附件 " + from)
  const input = document.activeElement
  assert.ok(input instanceof HTMLInputElement && input.value === from)
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, to)
    input.dispatchEvent(new Event("input", { bubbles: true }))
  })
  await click("重命名")
}

function dirty() {
  const leave = new Event("beforeunload", { cancelable: true })
  window.dispatchEvent(leave)
  return leave.defaultPrevented
}

for (const rejected of [false, true]) {
  test(
    rejected
      ? "413 during replacement keeps missing originals protected after a concurrent removal"
      : "removal during a renamed replacement is saved against the acknowledged draft revision",
    async (t) => {
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: Infinity } },
      })
      const root = createRoot(document.getElementById("root")!)
      let release!: () => void
      const pending = new Promise<void>((resolve) => {
        release = resolve
      })
      t.after(async () => {
        release()
        await act(async () => root.unmount())
        client.clear()
      })
      const uploads: DraftPayload[] = []
      const unexpected: string[] = []
      const original = new File(["old"], "old.txt", { type: "text/plain" })
      const replacement = new File(["new data"], "missing.txt", { type: "text/plain" })
      let version = 7
      let stored = [
        { id: "a", messageId: "draft", filename: "old.txt", sizeBytes: 3 },
        { id: "b", messageId: "draft", filename: "missing.txt", sizeBytes: 8 },
      ]
      t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
        if (path === "/api/public/settings") return Response.json({})
        if (path !== "/api/mail/drafts/draft" || init.method !== "POST") {
          unexpected.push(path)
          return new Response(null, { status: 500 })
        }
        const body: DraftPayload = JSON.parse(String(init.body))
        uploads.push(body)
        if (uploads.length === 2) {
          await pending
          if (rejected) return Response.json({ error: "too large" }, { status: 413 })
        }
        version++
        if (body.attachments)
          stored = body.attachments
            .map((file, i) => ({
              id: "file-" + version + "-" + i,
              messageId: "draft",
              filename: file.filename,
              sizeBytes: atob(file.contentBase64).length,
            }))
            .reverse()
        return Response.json({
          id: "draft",
          mailboxId: mailbox.id,
          folder: "Drafts",
          imapModseq: version,
          subject: body.subject,
          bodyText: body.text,
          to: [],
          cc: [],
          attachments: stored,
        })
      })
      await act(async () =>
        root.render(
          <QueryClientProvider client={client}>
            <ComposeDialog
              mailbox={mailbox}
              open
              draft={{
                key: "edit",
                id: "draft",
                mailboxId: mailbox.id,
                imapModseq: 7,
                subject: "review",
                files: [original],
                missingAttachments: ["missing.txt"],
                attachmentIds: ["a", "b"],
              }}
              canSend
              canManageDrafts
              canSchedule={false}
              canUseContacts={false}
              canManageSignatures={false}
              onOpenChange={() => assert.fail("unexpected close")}
              onSent={() => assert.fail("unexpected send")}
            />
          </QueryClientProvider>
        )
      )
      const missing = () => document.body.textContent!.includes("个附件无法加载")
      // 改名成缺件的名字不能冒充补传。服务端原附件组须保留。
      await rename("old.txt", "missing.txt")
      assert.ok(missing())
      await click("存草稿")
      assert.equal(uploads.length, 1)
      assert.equal("attachments" in uploads[0], false)
      assert.ok(dirty())
      await rename("missing.txt", "kept.txt")
      const picker = document.querySelector<HTMLInputElement>("input[type=file]")!
      Object.defineProperty(picker, "files", { value: [replacement] })
      await act(async () => {
        picker.dispatchEvent(new Event("change", { bubbles: true }))
      })
      await rename("missing.txt", "added.txt")
      assert.equal(missing(), false)
      await click("存草稿")
      await act(async () => {
        await t.waitFor(() => assert.equal(uploads.length, 2), { timeout: 3000 })
      })
      const kept = { filename: "kept.txt", contentType: "text/plain", contentBase64: btoa("old") }
      const added = {
        filename: "added.txt",
        contentType: "text/plain",
        contentBase64: btoa("new data"),
      }
      assert.deepEqual(uploads[1].attachments, [kept, added])
      await click("移除附件 added.txt")
      assert.ok(missing() && dirty())
      assert.equal(uploads.length, 2)
      // 保存旧快照的回执到达后，组件应对删除动作自动补存，不能复用旧版本。
      await act(async () => {
        release()
        await t.waitFor(() => assert.equal(uploads.length, rejected ? 4 : 3), { timeout: 3000 })
      })
      assert.deepEqual(
        uploads.map((u) => u.baseModseq),
        rejected ? [7, 8, 8, 9] : [7, 8, 9]
      )
      assert.equal(missing(), rejected)
      assert.equal(dirty(), rejected)
      if (rejected) {
        assert.ok(uploads.slice(2).every((u) => !("attachments" in u)))
        assert.deepEqual(
          stored.map((f) => f.id),
          ["a", "b"]
        )
      } else {
        assert.deepEqual(uploads[2].attachments, [kept])
        assert.deepEqual(
          stored.map((f) => f.filename),
          ["kept.txt"]
        )
      }
      // 撤销移除必须把两份文件按原字节重新写入，不能把旧数组当作已保存。
      await click("撤销移除")
      await click("存草稿")
      await act(async () => {
        await t.waitFor(() => assert.equal(dirty(), false), { timeout: 3000 })
      })
      assert.equal(uploads.length, rejected ? 5 : 4)
      assert.equal(uploads.at(-1)?.baseModseq, 10)
      assert.deepEqual(uploads.at(-1)?.attachments, [kept, added])
      assert.equal(missing(), false)
      assert.deepEqual([original.name, replacement.name], ["old.txt", "missing.txt"])
      assert.deepEqual(unexpected, [])
    }
  )
}
