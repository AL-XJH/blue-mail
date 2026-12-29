// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailMessage } from "./api-types"

type Route = {
  request: () => { url: () => string; method: () => string; postDataJSON: () => unknown }
  fulfill: (response: { json: unknown; status?: number }) => Promise<void>
}
function gate() {
  let release!: () => void
  const pending = new Promise<void>((resolve) => (release = resolve))
  return { pending, release }
}
const box = {
  id: "desk",
  userId: "reader",
  address: "reader@example.test",
  access: "owner",
  status: "active",
}
const stamp = "2026-01-02T00:00:00Z"
const letter: MailMessage = {
  id: "note",
  mailboxId: box.id,
  folder: "Inbox",
  folderId: "inbox",
  messageUid: "note",
  messageId: "<note@example.test>",
  imapUid: 1,
  imapModseq: 1,
  subject: "Shift change",
  from: "dispatch@example.test",
  to: [box.address],
  cc: [],
  snippet: "Overview",
  receivedAt: stamp,
  sentAt: stamp,
  isRead: false,
  isStarred: false,
  hasAttachments: false,
  sizeBytes: 64,
}

test(
  "a late reader snapshot retains confirmed flags after a contradictory unstar receipt",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    const detail = gate(),
      read = gate(),
      star = gate()
    t.after(async () => {
      detail.release()
      read.release()
      star.release()
      await browser.close()
    })
    const page = await browser.newPage({
      viewport: { width: 1440, height: 900 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(6000)
    const reads: unknown[] = [],
      stars: unknown[] = [],
      views: string[] = []
    let current = { ...letter }
    let lists = 0,
      folderReads = 0
    const path = "/api/mail/messages/" + letter.id
    await page.route("**/api/**", async (route: Route) => {
      const req = route.request()
      const { pathname, search } = new URL(req.url())
      const reply = (json: unknown, status = 200) => route.fulfill({ json, status })
      if (pathname === "/api/public/settings") return reply({ siteTitle: "Blue Mail" })
      if (pathname === "/api/me")
        return reply({
          user: {
            id: box.userId,
            email: box.address,
            displayName: "Reader",
            role: "user",
            permissions: ["mail.access", "mail.messages.read", "mail.messages.organize"],
          },
          preferences: {},
        })
      if (pathname === "/api/mail/mailboxes") return reply({ items: [box] })
      if (pathname === "/api/mail/labels") return reply({ items: [] })
      if (pathname === "/api/mail/folders") {
        folderReads++
        return reply({
          items: [
            {
              id: "inbox",
              name: "Inbox",
              role: "inbox",
              totalCount: 1,
              unreadCount: current.isRead ? 0 : 1,
            },
          ],
        })
      }
      if (pathname === "/api/mail/messages") {
        lists++
        return reply({ items: [current], totalCount: 1, nextCursor: "" })
      }
      if (pathname === path && req.method() === "GET") {
        views.push(search)
        const snapshot = { ...current, bodyText: "Morning handover", attachments: [] }
        await detail.pending
        return reply(snapshot)
      }
      if (pathname === path + "/mark-read" && req.method() === "POST") {
        const payload = req.postDataJSON() as { read: boolean }
        reads.push(payload)
        await read.pending
        current = { ...current, isRead: payload.read }
        return reply({ ok: true, read: current.isRead })
      }
      if (pathname === path + "/star" && req.method() === "POST") {
        const payload = req.postDataJSON() as { starred: boolean }
        const attempt = stars.push(payload)
        if (attempt === 1) await star.pending
        // The second HTTP 200 acknowledges the previous value. Only a retry clears it.
        if (attempt !== 2) current = { ...current, isStarred: payload.starred }
        return reply({ ok: true, starred: current.isStarred })
      }
      return reply({}, 404)
    })
    await page.goto(server.resolvedUrls!.local[0])
    const row = page.locator('[data-mail-row-id="note"]')
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    const rowStar = (name: string) => row.getByRole("button", { name, exact: true })
    const heading = page.getByRole("heading", { name: letter.subject, exact: true })
    const readerStar = (name: string) =>
      heading.locator("..").getByRole("button", { name, exact: true })
    await row.click()
    await t.waitFor(() => {
      assert.deepEqual(views, ["?markRead=0"])
      assert.deepEqual(reads, [{ read: true }])
    })
    await rowStar("添加星标").click()
    await t.waitFor(() => assert.deepEqual(stars, [{ starred: true }]))
    await rowStar("取消星标").click()
    await rowStar("添加星标").waitFor()
    const beforeRead = folderReads
    read.release()
    await t.waitFor(() => assert.ok(folderReads > beforeRead))
    assert.equal(
      stars.length,
      1,
      "writes to the same flag must serialize while auto-read can finish"
    )
    star.release()
    await page.getByText("响应内容格式错误", { exact: true }).waitFor()
    assert.deepEqual(stars, [{ starred: true }, { starred: false }])
    await rowStar("取消星标").waitFor()
    detail.release()
    await heading.waitFor()
    assert.match(await row.getAttribute("aria-label"), /已读/)
    // Switching to the compact reader must reuse the corrected first load.
    await page.setViewportSize({ width: 720, height: 900 })
    await readerStar("取消星标").waitFor()
    await button("标为未读").waitFor()
    // Retry from the reader, then explicitly undo auto-read without closing the message.
    await readerStar("取消星标").click()
    await readerStar("添加星标").waitFor()
    await button("标为未读").click()
    await button("标为已读").waitFor()
    await t.waitFor(() => {
      assert.equal(current.isStarred, false)
      assert.equal(current.isRead, false)
      assert.ok(folderReads >= beforeRead + 2)
    })
    await readerStar("添加星标").waitFor()
    await page.setViewportSize({ width: 1440, height: 900 })
    await rowStar("添加星标").waitFor()
    assert.match(await row.getAttribute("aria-label"), /未读/)
    assert.deepEqual(stars, [{ starred: true }, { starred: false }, { starred: false }])
    assert.deepEqual(reads, [{ read: true }, { read: false }])
    assert.deepEqual(views, ["?markRead=0"])
    assert.equal(lists, 1, "reconcile the original Inbox page without fetching it again")
  }
)
