// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailMessage } from "./api-types"

type FixtureRoute = {
  request: () => { url: () => string }
  fulfill: (response: {
    json?: unknown
    body?: string
    contentType?: string
    status?: number
  }) => Promise<void>
}

const host = "https://images.example.test"
const banner =
  '<svg xmlns="http://www.w3.org/2000/svg" width="1600" height="800"><rect width="1600" height="800" fill="#236594"/></svg>'
const mailbox = {
  id: "box",
  userId: "reader",
  address: "reader@example.test",
  status: "active",
  access: "owner",
}
const stamp = "2026-01-01T00:00:00Z"
const rows: MailMessage[] = ["spring", "summer"].map((id, index) => ({
  id,
  mailboxId: mailbox.id,
  folderId: "inbox",
  folder: "Inbox",
  messageUid: id,
  imapUid: index + 1,
  imapModseq: 1,
  messageId: "<" + id + "@example.test>",
  subject: id + " updates",
  snippet: id,
  from: "desk@example.test",
  to: [mailbox.address],
  cc: [],
  receivedAt: stamp,
  sentAt: stamp,
  sizeBytes: 1024,
  hasAttachments: false,
  isStarred: false,
  isRead: true,
}))

function measure(frame: HTMLIFrameElement) {
  const doc = frame.contentDocument!
  const image = doc.querySelector("img")!
  const rect = image.getBoundingClientRect()
  return {
    width: frame.clientWidth,
    height: frame.clientHeight,
    overflow: doc.documentElement.scrollWidth - frame.clientWidth,
    natural: image.naturalWidth,
    left: rect.left,
    right: rect.right,
    bottom: rect.bottom,
    imageWidth: rect.width,
    imageHeight: rect.height,
    end: doc.querySelector("footer")!.getBoundingClientRect().bottom,
    background: getComputedStyle(doc.body).backgroundColor,
  }
}

for (const reducedMotion of ["no-preference", "reduce"]) {
  test(
    `dark reader fits delayed images and resets consent and height between messages (motion: ${reducedMotion})`,
    { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
    async (t) => {
      const { chromium } = createRequire(import.meta.url)("playwright-core")
      const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
      t.after(() => server.close())
      const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
      let release!: () => void
      const delayedImage = new Promise<void>((resolve) => (release = resolve))
      t.after(async () => {
        release()
        await browser.close()
      })
      const page = await browser.newPage({
        viewport: { width: 1440, height: 900 },
        reducedMotion,
      })
      page.setDefaultTimeout(7000)
      await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
      const requests: string[] = []
      await page.route(host + "/**", async (route: FixtureRoute) => {
        requests.push(route.request().url())
        await delayedImage
        return route.fulfill({ body: banner, contentType: "image/svg+xml" })
      })
      const data = new Map<string, unknown>([
        [
          "/api/me",
          {
            user: {
              id: mailbox.userId,
              email: mailbox.address,
              role: "user",
              displayName: "Reader",
              permissions: ["mail.access", "mail.messages.read"],
            },
            preferences: { showRemoteImages: false },
          },
        ],
        ["/api/public/settings", { siteTitle: "Blue Mail" }],
        ["/api/mail/mailboxes", { items: [mailbox] }],
        [
          "/api/mail/folders",
          {
            items: [
              {
                id: "inbox",
                name: "Inbox",
                role: "inbox",
                totalCount: rows.length,
                unreadCount: 0,
              },
            ],
          },
        ],
        ["/api/mail/messages", { items: rows, totalCount: rows.length, nextCursor: "" }],
        ["/api/mail/labels", { items: [] }],
        ["/api/mail/send-queue", { items: [], activeCount: 0, total: 0 }],
      ])
      for (const row of rows) {
        data.set("/api/mail/messages/" + row.id, {
          ...row,
          bodyHtml: `<h2>${row.subject}</h2>
          <img style="display:block" alt="${row.id} banner" src="${host}/${row.id}.svg">
          <footer>End of ${row.id}</footer>`,
        })
      }
      await page.route("**/api/**", async (route: FixtureRoute) => {
        const path = new URL(route.request().url()).pathname
        if (path === "/api/events") return route.fulfill({ status: 204 })
        return route.fulfill({ json: data.get(path) ?? {}, status: data.has(path) ? 200 : 404 })
      })
      await page.goto(server.resolvedUrls!.local[0])
      const frame = page.locator('iframe[title="邮件正文"]')
      const remote = page.getByRole("button", { name: "显示远程图片", exact: true })
      async function openBlocked(row: MailMessage) {
        await page.locator('[data-mail-row-id="' + row.id + '"]').click()
        const alt = frame.contentFrame().getByRole("img", { name: row.id + " banner", exact: true })
        await alt.waitFor()
        await remote.waitFor()
        assert.equal(await alt.getAttribute("src"), null)
        const button = await remote.evaluate((el: HTMLElement) => {
          const r = el.getBoundingClientRect()
          return {
            left: r.left,
            right: r.right,
            bottom: r.bottom,
            height: r.height,
            scheme: getComputedStyle(el).colorScheme,
            hit: el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)),
          }
        })
        const box = await frame.boundingBox()
        assert.ok(
          box &&
            button.bottom <= box.y &&
            button.left >= box.x - 1 &&
            button.right <= box.x + box.width + 1 &&
            button.height >= 24 &&
            button.hit
        )
        assert.equal(button.scheme, "dark")
        const blocked = await frame.evaluate(measure)
        assert.equal(blocked.natural, 0)
        assert.equal(blocked.background, "rgb(255, 255, 255)")
        assert.ok(blocked.overflow <= 1 && blocked.end <= blocked.height + 1)
      }
      await openBlocked(rows[0])
      assert.deepEqual(requests, [])
      const loading = page.waitForRequest(host + "/spring.svg")
      await remote.press("Enter")
      await loading
      await remote.waitFor({ state: "hidden" })
      const image = frame.contentFrame().getByRole("img", { name: "spring banner" })
      await image.waitFor({ state: "attached" })
      const pending = await frame.evaluate(measure)
      assert.equal(pending.natural, 0)
      release()
      await image.evaluate((img: HTMLImageElement) => img.decode())
      async function checkFit(maxWidth: number) {
        await page.waitForFunction((max: number) => {
          const el = document.querySelector<HTMLIFrameElement>('iframe[title="邮件正文"]')!
          const end = el.contentDocument!.querySelector("footer")!.getBoundingClientRect().bottom
          return el.clientWidth < max && end <= el.clientHeight + 1
        }, maxWidth)
        const m = await frame.evaluate(measure)
        assert.equal(m.natural, 1600)
        assert.ok(m.width > 0 && m.width < maxWidth)
        assert.ok(m.left >= 0 && m.right <= m.width + 1 && m.overflow <= 1)
        assert.ok(
          Math.abs(m.imageWidth - m.width) <= 1 && Math.abs(2 * m.imageHeight - m.imageWidth) <= 1
        )
        assert.ok(m.end > m.bottom && m.end <= m.height + 1)
        return m
      }
      const wide = await checkFit(1600)
      assert.ok(wide.height > pending.height && Math.abs(wide.height - wide.end) <= 2)
      await page.setViewportSize({ width: 1152, height: 900 })
      const narrow = await checkFit(wide.width)
      assert.ok(narrow.imageHeight < wide.imageHeight && narrow.end < wide.end)
      await openBlocked(rows[1])
      await page.waitForFunction((limit: number) => {
        const el = document.querySelector<HTMLIFrameElement>('iframe[title="邮件正文"]')!
        return el.clientHeight < limit && el.contentDocument?.readyState === "complete"
      }, narrow.end)
      assert.deepEqual(requests, [host + "/spring.svg"])
    }
  )
}
