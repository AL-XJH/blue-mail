// Build apps/web once, then run node --test src/lib/inbox-ime.lane9.test.ts
// with CHROMIUM_PATH set and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailMessage } from "./api-types"

function gate() {
  let open!: () => void
  const ready = new Promise<void>((resolve) => {
    open = resolve
  })
  return { open, ready }
}

const email = "reader@example.test"
const stamp = "2026-03-27T08:00:00Z"
function row(id: string, subject: string, uid: number): MailMessage {
  return {
    id,
    mailboxId: "box",
    folderId: "inbox",
    folder: "Inbox",
    messageUid: "uid-" + id,
    imapUid: uid,
    imapModseq: 1,
    messageId: "<" + id + "@example.test>",
    from: "team@example.test",
    to: [email],
    cc: [],
    subject,
    snippet: subject,
    sentAt: stamp,
    receivedAt: stamp,
    sizeBytes: 1024,
    hasAttachments: id === "invoice",
    isRead: false,
    isStarred: false,
  }
}

async function searchInbox() {
  const term = "发票"
  const first = [
    row("invoice", term, 31),
    row("reminder", term + "提醒", 30),
    ...Array.from({ length: 28 }, (_, i) => row("mail" + i, "Letters " + i, 29 - i)),
  ]
  const releasePage = gate()
  const releaseSearch = gate()
  const queries: string[] = []
  const writes: string[] = []
  const server = await preview({
    configFile: false,
    build: { outDir: process.env.TEST_WEB_DIST || "dist" },
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "inbox-search-fixture",
        configurePreviewServer(server) {
          server.middlewares.use("/api", async (req, res) => {
            const { pathname, searchParams } = new URL(req.url!, "http://localhost")
            const send = (payload: unknown, status = 200) => {
              res.writeHead(status, {
                "Content-Type": "application/json",
                "Cache-Control": "no-store",
              })
              res.end(JSON.stringify(payload))
            }
            if (req.method !== "GET") {
              writes.push(pathname)
              return send({}, 405)
            }
            switch (pathname) {
              case "/me":
                return send({
                  user: {
                    id: "reader",
                    email,
                    displayName: "Reader",
                    role: "user",
                    limits: {},
                    permissions: [
                      "mail.access",
                      "mail.messages.read",
                      "mail.messages.organize",
                      "mail.attachments.download",
                    ],
                  },
                  preferences: {},
                })
              case "/public/settings":
                return send({ siteName: "Blue Mail" })
              case "/mail/mailboxes":
                return send({
                  items: [
                    {
                      id: "box",
                      userId: "reader",
                      address: email,
                      status: "active",
                      access: "owner",
                    },
                  ],
                })
              case "/mail/folders":
                return send({
                  items: [
                    {
                      id: "inbox",
                      name: "Inbox",
                      role: "inbox",
                      totalCount: 31,
                      unreadCount: 31,
                    },
                  ],
                })
              case "/mail/messages": {
                const q = searchParams.get("q") || ""
                const cursor = searchParams.get("cursor") || ""
                const filter = searchParams.get("filter") || "all"
                queries.push([q, filter, cursor].join("/"))
                if (cursor) {
                  await releasePage.ready
                  return send({
                    items: [row("last", "Last message", 1)],
                    totalCount: 31,
                    nextCursor: "",
                  })
                }
                if (q === term) {
                  await releaseSearch.ready
                }
                const items = first.filter(
                  (item) =>
                    item.subject.includes(q) && (filter !== "attachments" || item.hasAttachments)
                )
                const more = items.length === first.length
                return send({
                  items,
                  totalCount: more ? 31 : items.length,
                  nextCursor: more ? "next" : "",
                })
              }
              case "/events":
                res.writeHead(204).end()
                return
              case "/mail/labels":
              case "/mail/send-queue":
                return send({ items: [], total: 0, activeCount: 0 })
              default:
                return send({}, 404)
            }
          })
        },
      },
    ],
  })
  return { server, term, releasePage, releaseSearch, queries, writes }
}

// Keep pagination and search responses in flight independently. Chromium's IME
// sends real composition events through React and the page's navigation store.
test(
  "inbox ignores late page changes during IME input and restores only the confirmed search and filter",
  { skip: !process.env.CHROMIUM_PATH && "needs Chromium and playwright-core" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const { server, term, releasePage, releaseSearch, queries, writes } = await searchInbox()
    t.after(async () => {
      releasePage.open()
      releaseSearch.open()
      await server.close()
    })
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(async () => browser.close())
    const page = await browser.newPage({
      viewport: { width: 1440, height: 900 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(8000)
    const errors: string[] = []
    page.on("pageerror", (err: Error) => errors.push(err.message))
    await page.clock.install()
    await page.goto(server.resolvedUrls!.local[0])
    const cdp = await page.context().newCDPSession(page)
    const search = page.getByRole("textbox", { name: "搜索邮件" })
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    const selectPage = page.getByRole("checkbox", { name: "选择当前页邮件" })
    const saved = () =>
      page.evaluate(() => JSON.parse(localStorage.getItem("blue-mail:mail-navigation") || "{}"))
    const invoice = page.locator('[data-mail-row-id="invoice"]')
    const last = page.locator('[data-mail-row-id="last"]')
    const compose = async () => {
      await search.focus()
      await cdp.send("Input.imeSetComposition", {
        text: "fapiao",
        selectionStart: 6,
        selectionEnd: 6,
      })
      await page.clock.fastForward(600)
      assert.equal(await search.inputValue(), "fapiao")
      assert.equal((await saved()).query, "")
      assert.equal(await selectPage.isDisabled(), true)
      assert.equal(await button("全部已读").isDisabled(), true)
    }
    await invoice.waitFor()
    assert.equal(await selectPage.isEnabled(), true)
    assert.equal(await button("全部已读").isEnabled(), true)
    const hasParam = (name: string, value: string) => (request: { url(): string }) => {
      const url = new URL(request.url())
      return url.pathname === "/api/mail/messages" && url.searchParams.get(name) === value
    }
    const nextPage = hasParam("cursor", "next")
    await Promise.all([page.waitForRequest(nextPage), button("下一页").click()])
    await compose()
    const response = page.waitForResponse(nextPage)
    releasePage.open()
    await (await response).finished()
    await page.clock.fastForward(600)
    await cdp.send("Input.imeSetComposition", { text: "", selectionStart: 0, selectionEnd: 0 })
    await page.locator('[aria-label="选择当前页邮件"]:enabled').waitFor()
    assert.equal(await invoice.isVisible(), true)
    assert.equal(await last.count(), 0)
    await button("下一页").click()
    await last.waitFor()
    await button("上一页").click()
    await invoice.waitFor()
    assert.equal(queries.filter((q) => q === "/all/next").length, 1)
    await compose()
    assert.ok(queries.every((q) => q.startsWith("/all/")))
    const confirmed = page.waitForRequest(hasParam("q", term))
    await cdp.send("Input.insertText", { text: term })
    await search.press("Enter")
    await confirmed
    assert.equal((await saved()).query, term)
    assert.equal(await invoice.isVisible(), true)
    assert.equal(await selectPage.isDisabled(), true)
    assert.equal(await button("下一页").isDisabled(), true)
    releaseSearch.open()
    await page.getByText("1–2 / 2", { exact: true }).waitFor()
    assert.equal(await selectPage.isEnabled(), true)
    assert.equal(await button("全部已读").isDisabled(), true)
    await button("筛选 · 全部邮件").press("Enter")
    await page.getByRole("menuitemradio", { name: "有附件" }).click()
    await page.getByText("1–1 / 1", { exact: true }).waitFor()
    assert.equal((await saved()).mailFilter, "attachments")
    const beforeReload = queries.length
    await page.reload()
    await invoice.waitFor()
    assert.equal(await search.inputValue(), term)
    assert.equal(await page.locator("[data-mail-row-id]").count(), 1)
    await button("筛选 · 有附件").waitFor()
    // A fresh sessionStorage snapshot can satisfy reload without a network request.
    // Explicitly refresh the restored view to check the request as well as the controls.
    await Promise.all([
      page.waitForResponse(hasParam("filter", "attachments")),
      button("刷新邮件").click(),
    ])
    assert.ok(queries.length > beforeReload)
    assert.ok(queries.slice(beforeReload).every((query) => query === term + "/attachments/"))
    await Promise.all([page.waitForRequest(hasParam("q", "")), button("清除搜索").click()])
    assert.equal(await search.evaluate((el: HTMLElement) => el === document.activeElement), true)
    await page.locator('[aria-label="选择当前页邮件"]:enabled').waitFor()
    assert.equal(await button("全部已读").isDisabled(), true)
    assert.equal(queries.at(-1), "/attachments/")
    await button("清除筛选 有附件").click()
    await page.getByText("1–30 / 31", { exact: true }).waitFor()
    assert.equal(await button("全部已读").isEnabled(), true)
    assert.equal((await saved()).query, "")
    assert.equal((await saved()).mailFilter, "all")
    assert.deepEqual(writes, [])
    assert.deepEqual(errors, [])
  }
)
