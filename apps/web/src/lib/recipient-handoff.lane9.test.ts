// Build apps/web, then run with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact, SendPayload } from "./api-types"

const email = "writer@example.test"
const mailbox = { id: "box", address: email, userId: "writer", status: "active", access: "owner" }
const user = {
  id: mailbox.userId,
  email,
  displayName: "Writer",
  role: "user",
  limits: {},
  permissions: ["mail.access", "mail.messages.read", "mail.messages.send", "mail.contacts.manage"],
}
const original: Contact = {
  id: "billing",
  email: "desk@example.test",
  name: "Dispatch",
  note: "Hours updated",
  createdAt: "2026-01-01T00:00:00Z",
}
const updatedName = 'Billing, "East"'
const first = "first@example.test"
const last = "last@example.test"
const prefix = first + ", "
const suffix = ", " + last
const partial = prefix + "bil" + suffix
const patched = '"Billing, \\"East\\"" <desk@example.test>'

function gate() {
  let release!: () => void
  const promise = new Promise<void>((resolve) => {
    release = resolve
  })
  return { promise, release }
}

test(
  "a confirmed directory edit reaches the composer and a stale caret cannot select the wrong recipient",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const save = gate()
    let current = original
    let reads = 0
    const edits: unknown[] = []
    const deliveries: SendPayload[] = []
    const routes = new Map<string, unknown>([
      ["/me", { user, preferences: {} }],
      ["/public/settings", { siteTitle: "Blue Mail" }],
      ["/mail/mailboxes", { items: [mailbox] }],
      ["/mail/folders", { items: [{ id: "inbox", name: "Inbox", role: "inbox" }] }],
      ["/mail/messages", { items: [], totalCount: 0 }],
      ["/mail/labels", { items: [] }],
      ["/mail/send-queue", { items: [], total: 0, activeCount: 0 }],
    ])
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "recipient-handoff-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const path = new URL(req.url!, "http://localhost").pathname
              const respond = (data: unknown, status = 200) =>
                res
                  .writeHead(status, {
                    "Content-Type": "application/json",
                    "Cache-Control": "no-store",
                  })
                  .end(JSON.stringify(data))
              async function body() {
                const chunks: Buffer[] = []
                for await (const chunk of req) chunks.push(chunk)
                return JSON.parse(Buffer.concat(chunks).toString())
              }
              if (path === "/events") return res.writeHead(204).end()
              if (path === "/me/contacts") {
                if (req.method === "POST") {
                  const change: Pick<Contact, "name" | "email" | "note"> = await body()
                  edits.push(change)
                  await save.promise
                  current = { ...current, ...change }
                  return respond(current, 201)
                }
                reads++
                return respond({ items: [current] })
              }
              if (path === "/mail/send" && req.method === "POST") {
                const payload: SendPayload = await body()
                deliveries.push(payload)
                return respond({ id: "sent", mailboxId: payload.mailboxId, to: payload.to }, 201)
              }
              return respond(routes.get(path) ?? {}, routes.has(path) ? 200 : 404)
            })
          },
        },
      ],
    })
    t.after(async () => {
      save.release()
      await server.close()
    })
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 375, height: 812 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(7000)
    const errors: string[] = []
    page.on("pageerror", (error: Error) => errors.push(error.message))
    await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
    const base = server.resolvedUrls!.local[0]
    await page.goto(new URL("profile?tab=contacts", base).href)
    await page.getByRole("button", { name: "编辑联系人 " + original.email }).click()
    const edit = page.getByRole("dialog", { name: "编辑联系人" })
    await edit.getByRole("textbox", { name: "姓名" }).fill(updatedName)
    await edit.getByRole("button", { name: "保存修改" }).click()
    await edit.getByRole("button", { name: "保存中..." }).waitFor()
    await t.waitFor(() => assert.equal(edits.length, 1))
    assert.equal(current.name, original.name)
    save.release()
    await edit.waitFor({ state: "hidden" })
    await page.getByText(updatedName, { exact: true }).waitFor()
    assert.deepEqual(edits, [{ name: updatedName, email: original.email, note: original.note }])

    await page.getByRole("button", { name: "返回邮箱" }).click()
    await page.getByRole("button", { name: "写邮件" }).click()
    const field = page.getByRole("combobox", { name: "收件人" })
    await field.fill(prefix + suffix)
    const caret = prefix.length + 3
    await field.evaluate(
      (input: HTMLInputElement, pos: number) => input.setSelectionRange(pos, pos),
      prefix.length
    )
    await field.pressSequentially("bil")
    assert.equal(await field.inputValue(), partial)
    const option = page.getByRole("option", { name: updatedName + " " + original.email })
    await option.waitFor()
    // Move the actual caret and press Enter before the selectionchange event updates the menu.
    const enterHandled = await field.evaluate((input: HTMLInputElement) => {
      input.setSelectionRange(1, 1)
      return !input.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
      )
    })
    assert.equal(enterHandled, true, "Enter reached the open menu before React tracked the caret")
    assert.equal(await field.inputValue(), partial)
    assert.equal(deliveries.length, 0)
    await field.evaluate(
      (input: HTMLInputElement, pos: number) => input.setSelectionRange(pos, pos),
      caret - 1
    )
    await field.press("ArrowRight")
    await option.waitFor()
    await field.press("Enter")
    assert.equal(await field.inputValue(), prefix + patched + suffix)
    assert.equal(
      await field.evaluate((input: HTMLInputElement) => input.value.slice(input.selectionStart!)),
      suffix
    )
    await option.waitFor({ state: "hidden" })
    assert.equal(deliveries.length, 0)
    assert.equal(reads, 1, "the composer reuses the confirmed directory in the same session")
    await page.getByRole("button", { name: "发送", exact: true }).click()
    await page.getByRole("button", { name: "继续发送", exact: true }).click()
    await field.waitFor({ state: "hidden" })
    assert.equal(deliveries.length, 1)
    assert.equal(deliveries[0].mailboxId, mailbox.id)
    assert.deepEqual(deliveries[0].to, [first, patched, last])
    assert.deepEqual(errors, [])
  }
)
