// node --import ./scripts/dom/setup.mjs --test src/lib/verification-code-row.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { act } from "react"
import { createRoot } from "react-dom/client"

import { CompactMessageRow, MessageRow } from "../components/mail-message-row"
import type { MailMessage } from "./api-types"

after(() => window.close())

const stamp = "2026-01-01T00:00:00Z"
const base: MailMessage = {
  id: "verification-fixture",
  mailboxId: "box",
  folderId: "inbox",
  folder: "Inbox",
  messageUid: "fixture",
  imapUid: 1,
  imapModseq: 1,
  messageId: "<fixture@example.test>",
  from: "sender@example.test",
  to: ["reader@example.test"],
  cc: [],
  subject: "Sign-in notification",
  snippet: "Your login code is 482913.",
  sentAt: stamp,
  receivedAt: stamp,
  isRead: false,
  isStarred: false,
  hasAttachments: false,
  sizeBytes: 512,
}

for (const [layout, Row] of [
  ["desktop", MessageRow],
  ["compact", CompactMessageRow],
] as const) {
  test(
    layout + " row replaces a copied fallback when an API summary supplies the code",
    async (t) => {
      const host = document.getElementById("root")!
      const root = createRoot(host)
      const clipboard: string[] = []
      const opened: string[] = []
      const existing = Object.getOwnPropertyDescriptor(document, "execCommand")
      Object.defineProperty(document, "execCommand", {
        configurable: true,
        value: (command: string) => {
          assert.equal(command, "copy")
          const area = host.ownerDocument.activeElement
          assert.equal(area?.tagName, "TEXTAREA")
          clipboard.push((area as HTMLTextAreaElement).value)
          return true
        },
      })
      t.after(async () => {
        await act(async () => root.unmount())
        if (existing) Object.defineProperty(document, "execCommand", existing)
        else Reflect.deleteProperty(document, "execCommand")
      })

      async function render(message: MailMessage) {
        await act(async () => {
          root.render(
            <Row
              message={message}
              active={false}
              checked={false}
              canOrganize={false}
              onCheckedChange={() => assert.fail("copy changed mail selection")}
              onClick={() => opened.push(message.id)}
              onContextMenu={() => assert.fail("copy opened a menu")}
            />
          )
        })
      }

      const chip = (label = "复制验证码") =>
        host.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)
      await render(base)
      const fallback = chip()
      assert.ok(fallback)
      assert.equal(fallback.textContent?.trim(), "482913")
      await act(async () => fallback.click())
      assert.ok(chip("已复制"))
      assert.deepEqual(clipboard, ["482913"])

      await render({ ...base, verificationCode: "007314" })
      const updated = chip()
      assert.ok(updated, "the refreshed code can be copied immediately")
      assert.equal(updated.textContent?.trim(), "007314")
      await act(async () => updated.click())
      assert.deepEqual(clipboard, ["482913", "007314"])
      assert.deepEqual(opened, [])

      await render({ ...base, subject: "Delivery receipt", snippet: "Postal code: 123456" })
      assert.equal(chip(), null)
      assert.equal(chip("已复制"), null)
      const row = host.querySelector<HTMLElement>("[data-mail-row-id]")
      assert.ok(row)
      await act(async () => row.click())
      assert.deepEqual(opened, [base.id])
    }
  )
}
