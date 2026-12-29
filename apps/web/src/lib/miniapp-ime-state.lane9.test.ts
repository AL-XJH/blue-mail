// Build apps/web, then run this file with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"

test(
  "Mini App IME candidate cancellation and Enter currently alter the committed search",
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

    for (const action of ["cancel", "enter"] as const) {
      const page = await browser.newPage({ viewport: { width: 390, height: 700 }, isMobile: true })
      t.after(() => page.close())
      page.setDefaultTimeout(5000)
      const queries: string[] = []
      await page.route(
        "**/api/**",
        async (route: {
          request(): { url(): string }
          fulfill(options: { json: unknown; status?: number }): Promise<void>
        }) => {
          const url = new URL(route.request().url())
          if (url.pathname === "/api/public/settings")
            return route.fulfill({ json: { telegramMiniAppEnabled: true } })
          if (url.pathname === "/api/mail/mailboxes")
            return route.fulfill({
              json: { items: [{ id: "box", address: "reader@example.test", access: "owner" }] },
            })
          if (url.pathname === "/api/mail/messages") {
            const query = url.searchParams.get("q") || ""
            queries.push(query)
            return route.fulfill({
              json: {
                items: [
                  {
                    id: "one",
                    mailboxId: "box",
                    from: "desk@example.test",
                    to: [],
                    cc: [],
                    subject:
                      query === "invoice"
                        ? "Committed invoice result"
                        : query
                          ? "Unsubmitted IME candidate"
                          : "Unfiltered inbox",
                    isRead: true,
                    isStarred: false,
                  },
                ],
              },
            })
          }
          return route.fulfill({ status: 404, json: {} })
        }
      )

      await page.goto(new URL("tg", server.resolvedUrls!.local[0]).href)
      await page.getByText("Unfiltered inbox", { exact: true }).waitFor()
      const input = page.getByRole("searchbox", { name: "搜索邮件" })
      await input.fill("invoice")
      await input.press("Enter")
      await page.getByText("Committed invoice result", { exact: true }).waitFor()
      const cdp = await page.context().newCDPSession(page)
      await input.focus()
      await input.selectText()
      await cdp.send("Input.imeSetComposition", {
        text: "temporary",
        selectionStart: 9,
        selectionEnd: 9,
      })
      if (action === "cancel") {
        // Chromium's empty composition update models canceling the active candidate.
        await cdp.send("Input.imeSetComposition", { text: "", selectionStart: 0, selectionEnd: 0 })
        await page.getByText("Unfiltered inbox", { exact: true }).waitFor()
        assert.equal(await input.inputValue(), "")
        assert.deepEqual(queries, ["", "invoice", ""])
        t.diagnostic("Canceling preedit emptied the submitted search and fetched the inbox")
      } else {
        await input.press("Enter")
        await page.getByText("Unsubmitted IME candidate", { exact: true }).waitFor()
        assert.equal(await input.inputValue(), "temporary")
        assert.deepEqual(queries, ["", "invoice", "temporary"])
        t.diagnostic("Enter during preedit submitted the uncommitted candidate")
      }
      await page.close()
    }
  }
)
