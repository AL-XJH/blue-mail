// Build apps/web, then run with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailStats, MailStatsSummary } from "./api-types"

function releaseGate() {
  let release!: () => void
  const wait = new Promise<void>((resolve) => {
    release = resolve
  })
  return { wait, release }
}

function stats(inbox: number, spam: number, verdicts: number): MailStats {
  return {
    totalMessages: inbox + spam,
    unreadMessages: inbox,
    starredMessages: 0,
    autoSpamCount: verdicts,
    attachmentCount: 0,
    attachmentBytes: 0,
    storageBytes: 1024 * (inbox + spam),
    quotaBytes: 0,
    quotaUsedPct: 0,
    byFolder: [
      { folder: "Inbox", role: "inbox", count: inbox, unread: inbox, bytes: 1024 * inbox },
      { folder: "Spam", role: "spam", count: spam, unread: 0, bytes: 1024 * spam },
    ],
  }
}

test(
  "profile spam cleanup retries against the selected mailbox and preserves its historical verdict count",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const write = releaseGate()
    const reload = releaseGate()
    const cleanupRequests: unknown[] = []
    const reads: string[] = []
    const mailboxList = ["primary", "review"].map((id) => ({
      id,
      address: id + "@example.test",
      userId: "reader",
      access: "owner",
      status: "active",
    }))
    const summary: MailStatsSummary = {
      totalMessages: 12,
      unreadMessages: 6,
      starredMessages: 0,
      storageBytes: 12288,
      quotaBytes: 0,
      quotaUsedPct: 0,
    }
    let cleaned = false
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "spam-cleanup-fixture",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const { pathname, searchParams } = new URL(req.url!, "http://localhost")
              const send = (body: unknown, status = 200) =>
                res
                  .writeHead(status, {
                    "Content-Type": "application/json",
                    "Cache-Control": "no-store",
                  })
                  .end(JSON.stringify(body))
              const box = searchParams.get("mailboxId")
              if (pathname === "/me")
                return send({
                  user: {
                    id: "reader",
                    email: mailboxList[0].address,
                    displayName: "Reader",
                    role: "user",
                    permissions: ["mail.access", "mail.stats.view", "mail.messages.organize"],
                  },
                  preferences: {},
                })
              if (pathname === "/public/settings") return send({ siteTitle: "Blue Mail" })
              if (pathname === "/mail/mailboxes") return send({ items: mailboxList })
              if (pathname === "/me/stats/summary" && box === "primary") {
                reads.push("summary:primary")
                return send(summary)
              }
              if (pathname === "/me/stats" && (box === "primary" || box === "review")) {
                reads.push("full:" + box)
                if (box === "primary") return send(stats(6, 6, 8))
                if (cleaned) await reload.wait
                return send(stats(1, cleaned ? 0 : 2, 5))
              }
              if (pathname === "/me/cleanup" && req.method === "POST") {
                const chunks: Buffer[] = []
                for await (const chunk of req) chunks.push(chunk)
                const payload = JSON.parse(Buffer.concat(chunks).toString())
                cleanupRequests.push(payload)
                if (payload.mailboxId !== "review" || payload.target !== "empty-spam")
                  return send({ error: "Unexpected cleanup target" }, 400)
                if (cleanupRequests.length === 1) return send({ error: "Try again" }, 503)
                await write.wait
                cleaned = true
                return send({ ok: true, affected: 2 })
              }
              return send({}, 404)
            })
          },
        },
      ],
    })
    let browser
    try {
      browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    } catch (error) {
      await server.close()
      throw error
    }
    t.after(async () => {
      write.release()
      reload.release()
      try {
        await browser.close()
      } finally {
        await server.close()
      }
    })
    const page = await browser.newPage({
      viewport: { width: 1280, height: 820 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(7000)
    await page.addInitScript(() => localStorage.setItem("blue-mail:selected-mailbox", "primary"))
    await page.goto(new URL("profile", server.resolvedUrls!.local[0]).href)
    const main = page.getByRole("main")
    const metric = (name: string, value: number) =>
      main.getByText(name, { exact: true }).locator("..").getByText(String(value), { exact: true })
    await metric("未读邮件", 6).waitFor()
    assert.deepEqual(reads, ["summary:primary"])
    await page.getByRole("button", { name: "数据统计", exact: true }).click()
    await metric("垃圾判定", 8).waitFor()
    await main.getByRole("combobox", { name: "选择邮箱" }).click()
    await page.getByRole("option", { name: "review@example.test" }).click()
    await metric("垃圾判定", 5).waitFor()
    const clear = main.getByRole("button", { name: /^清空垃圾邮件/ })
    const dialog = page.getByRole("dialog", { name: "清空垃圾邮件？" })
    const confirm = dialog.getByRole("button", { name: "确认清空" })
    assert.match(await clear.innerText(), /2 封邮件/)
    await clear.click()
    assert.match(await dialog.innerText(), /review@example.test/)
    await dialog.getByRole("button", { name: "取消", exact: true }).click()
    await dialog.waitFor({ state: "hidden" })
    assert.deepEqual(cleanupRequests, [])

    await clear.click()
    await confirm.click()
    await page.getByText("清理失败", { exact: true }).waitFor()
    assert.equal(cleanupRequests.length, 1)
    assert.deepEqual(reads, ["summary:primary", "full:primary", "full:review"])
    await metric("总邮件", 3).waitFor()
    assert.match(await clear.innerText(), /2 封邮件/)

    await clear.click()
    await confirm.click()
    const payload = { mailboxId: "review", target: "empty-spam" }
    await clear.and(main.locator("button:disabled")).waitFor()
    await t.waitFor(() => assert.deepEqual(cleanupRequests, [payload, payload]))
    await metric("垃圾判定", 5).waitFor()
    write.release()
    await page.getByText("已处理 2 封邮件", { exact: true }).waitFor()
    await main.getByRole("status").filter({ hasText: "正在加载统计数据" }).waitFor()
    assert.equal(await metric("总邮件", 3).count(), 0)
    reload.release()
    await metric("总邮件", 1).waitFor()
    await metric("垃圾判定", 5).waitFor()
    assert.match(await clear.innerText(), /0 封邮件/)
    assert.deepEqual(reads, ["summary:primary", "full:primary", "full:review", "full:review"])
    assert.equal(
      await page.evaluate(() => localStorage.getItem("blue-mail:selected-mailbox")),
      "primary"
    )
    await page.getByRole("button", { name: "账户资料", exact: true }).click()
    await metric("未读邮件", 6).waitFor()
    assert.equal(await main.getByText("垃圾判定", { exact: true }).count(), 0)
  }
)
