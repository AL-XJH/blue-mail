// Run after vite build with playwright-core on NODE_PATH and CHROMIUM_PATH set.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { gzipSync } from "node:zlib"
import { preview } from "vite"
import type { MailMessage, SendQueueAuditEvent } from "./api-types"

const date = "2026-03-06T00:00:00Z"
const messages = ["first", "second"].map(
  (id) =>
    ({
      id,
      subject: "Review " + id,
      from: "author@example.test",
      to: ["box@example.test"],
      folder: "Inbox",
      receivedAt: date,
      mailboxAddress: "box@example.test",
      snippet: "List preview",
    }) satisfies Partial<MailMessage>
)
const audit = {
  id: "one",
  event: "delivered",
  createdAt: date,
  recipients: ["delivery@example.test"],
  mailboxAddress: "box@example.test",
} satisfies Partial<SendQueueAuditEvent>

test("admin audit and summaries share their code and defer the HTML reader until opened", async (t) => {
  const { chromium } = createRequire(import.meta.url)("playwright-core")
  const calls: string[] = []
  const server = await preview({
    configFile: false,
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "admin-activity-fixtures",
        configurePreviewServer(server) {
          server.middlewares.use("/api", (req, res) => {
            res.setHeader("Content-Type", "application/json")
            res.setHeader("Cache-Control", "no-store")
            const path = req.url || ""
            const send = (data: unknown) => res.end(JSON.stringify(data))
            if (path === "/me")
              return send({
                user: {
                  id: "admin",
                  displayName: "Operator",
                  email: "admin@example.test",
                  role: "admin",
                  permissions: [],
                },
              })
            if (path === "/public/settings") return send({ siteTitle: "LapisMail" })
            if (path === "/favicon.ico" && req.method === "GET") return res.writeHead(204).end()
            calls.push(path)
            if (path === "/admin/send-audit") return send({ items: [audit] })
            if (path === "/admin/messages") return send({ items: messages })
            const message = messages.find((m) => path === "/admin/messages/" + m.id)
            if (message) return send({ ...message, bodyHtml: "<p>Rendered " + message.id + "</p>" })
            res.writeHead(404).end("{}")
          })
        },
      },
    ],
  })
  t.after(() => server.close())
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  const page = await browser.newPage({
    viewport: { width: 1440, height: 900 },
    reducedMotion: "reduce",
  })
  page.setDefaultTimeout(10000)
  // Measure the JS and CSS Chromium actually receives, including modulepreloads,
  // startup scripts and shared chunks. Cache hits count only on first use.
  const pending = new Map<string, Promise<Buffer>>()
  page.on("response", (response: { url(): string; body(): Promise<Buffer> }) => {
    const path = new URL(response.url()).pathname
    if ((path.endsWith(".js") || path.endsWith(".css")) && !pending.has(path))
      pending.set(path, response.body())
  })
  const loaded = new Set<string>()
  async function measure(step: string, budget: number, maxFiles: number) {
    const added: string[] = []
    let bytes = 0
    for (const [path, body] of pending) {
      if (loaded.has(path)) continue
      const data = await body
      assert.ok(data.length > 0, path)
      bytes += gzipSync(data, { level: 9 }).length
      added.push(path)
      loaded.add(path)
    }
    t.diagnostic(step + " added " + added.length + " files and " + bytes + " gzip bytes")
    assert.ok(
      bytes <= budget && added.length <= maxFiles,
      step + " exceeded budget, requested " + added.join(", ")
    )
    return added
  }
  await page.goto(new URL("admin?section=sendAudit", server.resolvedUrls!.local[0]).href)
  await page.getByText(audit.recipients[0], { exact: true }).waitFor()
  const initial = await measure("cold audit", 260_000, 48)
  assert.ok(initial.some((p) => p.includes("/admin-mail-activity-")))
  assert.ok(initial.some((p) => p.endsWith(".css")))
  assert.ok(!initial.some((p) => p.includes("/mail-content-") || p.includes("/mail-html-frame-")))
  assert.deepEqual(calls, ["/admin/send-audit"])
  await page.locator('a[href="/admin?section=messages"]').click()
  await page.getByText(messages[1].subject, { exact: true }).waitFor()
  await measure("message summaries", 0, 0)
  assert.deepEqual(calls, ["/admin/send-audit", "/admin/messages"])
  for (const message of messages) {
    await page
      .getByRole("row")
      .filter({ hasText: message.subject })
      .getByRole("button", { name: "查看" })
      .click()
    const frame = page.frameLocator('[role="dialog"] iframe')
    await frame.getByText("Rendered " + message.id, { exact: true }).waitFor()
    if (message === messages[0]) {
      const reader = await measure("first body", 30_000, 8)
      assert.ok(reader.some((p) => p.includes("/admin-message-body-")))
    } else await measure("second body", 0, 0)
    await page.keyboard.press("Escape")
    await page.getByRole("dialog").waitFor({ state: "hidden" })
  }
  assert.deepEqual(calls, [
    "/admin/send-audit",
    "/admin/messages",
    "/admin/messages/first",
    "/admin/messages/second",
  ])
})
