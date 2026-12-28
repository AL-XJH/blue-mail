// Build apps/web, then run node --test src/lib/miniapp-search-cost.lane9.test.ts
// with CHROMIUM_PATH set and playwright-core available on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"

test(
  "Mini App only requests a new list for a changed, submitted search or clearing it",
  { skip: !process.env.CHROMIUM_PATH && "needs Chromium and playwright-core" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const server = await preview({
      configFile: false,
      build: { outDir: process.env.TEST_WEB_DIST || "dist" },
      preview: { host: "127.0.0.1", port: 0 },
    })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({ viewport: { width: 390, height: 700 }, isMobile: true })
    page.setDefaultTimeout(5000)
    const requests: string[] = []
    const unexpected: string[] = []
    const query = "季度发票"
    await page.route(
      "**/api/**",
      async (route: {
        request(): { url(): string; method(): string }
        fulfill(options: { json: unknown; status?: number }): Promise<void>
      }) => {
        const request = route.request()
        const url = new URL(request.url())
        if (request.method() === "GET") {
          switch (url.pathname) {
            case "/api/public/settings":
              return route.fulfill({ json: { telegramMiniAppEnabled: true } })
            case "/api/mail/mailboxes":
              return route.fulfill({
                json: { items: [{ id: "mine", address: "reader@example.test", access: "owner" }] },
              })
            case "/api/mail/messages": {
              requests.push(url.searchParams.toString())
              const listing = !url.searchParams.get("q")
              return route.fulfill({
                json: {
                  items: [
                    {
                      id: listing ? "initial" : "match",
                      mailboxId: "mine",
                      from: "desk@example.test",
                      folder: "Inbox",
                      snippet: "",
                      receivedAt: "2026-01-05T08:00:00Z",
                      to: [],
                      cc: [],
                      subject: listing ? "Inbox welcome" : "Quarterly invoice",
                      isRead: false,
                      isStarred: false,
                    },
                  ],
                },
              })
            }
          }
        }
        unexpected.push(request.method() + " " + url.pathname)
        await route.fulfill({ status: 404, json: {} })
      }
    )
    const list = (q: string) =>
      new URLSearchParams({ folder: "Inbox", q, cursor: "", limit: "50", mailboxId: "mine" })
    const base = list("")
    const searched = list(query)
    await page.goto(new URL("tg", server.resolvedUrls!.local[0]).href)
    const welcome = page.getByText("Inbox welcome", { exact: true })
    const result = page.getByText("Quarterly invoice", { exact: true })
    await welcome.waitFor()
    assert.deepEqual(requests, [base.toString()])
    const input = page.getByRole("searchbox", { name: "搜索邮件" })
    const cdp = await page.context().newCDPSession(page)
    const preedit = (text: string) =>
      cdp.send("Input.imeSetComposition", {
        text,
        selectionStart: text.length,
        selectionEnd: text.length,
      })
    // Let the browser process React effects and outgoing requests after each sequence.
    const paint = () =>
      page.evaluate(
        () =>
          new Promise<void>((resolve) =>
            requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
          )
      )
    await input.focus()
    await preedit("jidu")
    await preedit("jidufapiao")
    assert.equal(await input.inputValue(), "jidufapiao")
    await preedit("")
    await paint()
    assert.equal(await input.inputValue(), "")
    assert.deepEqual(requests, [base.toString()], "canceling the initial candidate stays offline")
    assert.equal(await welcome.isVisible(), true)
    await preedit("jidufapiao")
    await cdp.send("Input.insertText", { text: query })
    await paint()
    assert.equal(await input.inputValue(), query)
    assert.deepEqual(requests, [base.toString()], "committing a candidate only changes the input")
    await input.press("Enter")
    await result.waitFor()
    assert.equal(await welcome.count(), 0)
    assert.deepEqual(requests, [base.toString(), searched.toString()])

    await input.press("Enter")
    await paint()
    assert.deepEqual(
      requests,
      [base.toString(), searched.toString()],
      "same search reuses the list"
    )
    await page.getByRole("button", { name: "清除搜索" }).click()
    await welcome.waitFor()
    assert.equal(await input.inputValue(), "")
    assert.equal(await input.evaluate((node: Element) => node === document.activeElement), true)
    assert.deepEqual(requests, [base, searched, base].map(String))
    assert.deepEqual(unexpected, [])
    t.diagnostic("List requests: 1 initial, 1 for explicit search, 1 for clear")
  }
)
