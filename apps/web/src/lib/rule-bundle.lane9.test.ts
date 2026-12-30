// After vite build, set CHROMIUM_PATH and put playwright-core on NODE_PATH.
// node --test src/lib/rule-bundle.lane9.test.ts
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { gzipSync } from "node:zlib"
import { preview } from "vite"
import type { MailRule } from "./api-types"

const boxes = ["work", "personal"].map((id) => ({
  id,
  address: id + "@example.test",
  status: "active",
  userId: "owner",
  access: "owner",
}))
const createdAt = "2026-02-01T00:00:00Z"
const rules = Array.from(
  { length: 101 },
  (_, i) =>
    ({
      id: String(i),
      name: "Delivery " + (i + 1),
      mailboxId: "work",
      matchMode: "all",
      conditions: [
        {
          field: "attachment",
          operator: "equals",
          value: i === 100 ? "invoice.pdf" : "receipt.pdf",
        },
      ],
      actions: [{ type: "label", value: "Billing" }],
      enabled: true,
      stopProcessing: false,
      applyToExisting: false,
      createdAt,
    }) satisfies Partial<MailRule>
)

test("sender lists defer rule code and label requests until the selected mailbox needs them", async (t) => {
  const { chromium } = createRequire(import.meta.url)("playwright-core")
  const calls: string[] = []
  const server = await preview({
    configFile: false,
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "rule-profile-fixtures",
        configurePreviewServer(server) {
          server.middlewares.use("/api", (req, res) => {
            const path = req.url || ""
            res.setHeader("Content-Type", "application/json")
            res.setHeader("Cache-Control", "no-store")
            const send = (value: unknown) => res.end(JSON.stringify(value))
            if (path === "/me")
              return send({
                user: {
                  id: "owner",
                  role: "user",
                  email: boxes[0].address,
                  displayName: "Owner",
                  permissions: [
                    "mail.access",
                    "mail.messages.read",
                    "mail.rules.manage",
                    "mail.blocked_senders.manage",
                  ],
                },
              })
            if (path === "/public/settings") return send({ siteTitle: "LapisMail" })
            if (path === "/favicon.ico" && req.method === "GET") return res.writeHead(204).end()
            calls.push(req.method + " " + path)
            if (path === "/mail/mailboxes?owned=1") return send({ items: boxes })
            for (const kind of ["blocked", "allowed"])
              if (path === "/me/" + kind + "-senders")
                return send({
                  items: [
                    {
                      id: kind,
                      mailboxId: "work",
                      email: kind + "@example.test",
                      reason: "",
                      createdAt,
                    },
                  ],
                })
            if (path === "/me/rules") return send({ items: rules })
            if (path === "/me/telegram")
              return send({
                available: false,
                configured: false,
                enabled: false,
                tokenSet: false,
                botUsername: "",
                chatId: "",
              })
            for (const { id } of boxes)
              if (path === "/mail/labels?mailboxId=" + id)
                return send({
                  items: [
                    { id: "label-" + id, mailboxId: id, name: "Invoices-" + id, color: "#123456" },
                  ],
                })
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
    viewport: { width: 1440, height: 960 },
    reducedMotion: "reduce",
  })
  page.setDefaultTimeout(10000)
  const errors: string[] = []
  page.on("pageerror", (err: Error) => errors.push(err.message))
  // Count each script and stylesheet fetched by this browser, including
  // preloads. Compress the actual bodies independently of preview's encoding.
  const assets = new Map<string, Promise<Buffer>>()
  page.on("response", (response: { url(): string; body(): Promise<Buffer> }) => {
    const url = new URL(response.url())
    if (url.pathname.endsWith(".css") || url.pathname.endsWith(".js"))
      assets.set(url.pathname + url.search, response.body())
  })
  let start = performance.now()
  async function measure(stage: string, limit: number) {
    const elapsed = performance.now() - start
    const paths = [...assets.keys()]
    let gzip = 0
    for (const path of paths) {
      const body = await assets.get(path)!
      assert.ok(body.length > 0, path)
      gzip += gzipSync(body, { level: 9 }).length
      assets.delete(path)
    }
    t.diagnostic(
      stage +
        " in " +
        elapsed.toFixed(1) +
        " ms, " +
        paths.length +
        " files, " +
        gzip +
        " gzip bytes"
    )
    assert.ok(gzip <= limit, stage + " over budget: " + paths.join(", "))
    start = performance.now()
    return { paths, gzip }
  }
  function checkCalls(...expected: string[]) {
    assert.deepEqual(calls.splice(0).sort(), expected.map((path) => "GET " + path).sort())
    assert.deepEqual(errors, [])
  }
  await page.goto(new URL("profile?tab=blocked", server.resolvedUrls!.local[0]).href)
  for (const kind of ["blocked", "allowed"])
    await page.getByText(kind + "@example.test", { exact: true }).waitFor()
  const { paths: cold } = await measure("sender lists", 282_000)
  assert.ok(cold.some((path) => path.endsWith(".css")))
  assert.ok(cold.some((path) => path.includes("/profile-blocked-")))
  assert.ok(!cold.some((path) => path.includes("/profile-rules-")))
  checkCalls("/mail/mailboxes?owned=1", "/me/blocked-senders", "/me/allowed-senders")
  await page.getByRole("button", { name: "收件规则", exact: true }).click()
  await page.getByText("Delivery 50", { exact: true }).waitFor()
  assert.equal(await page.getByRole("button", { name: /^展开规则：Delivery / }).count(), 50)
  // 列表和编辑器共用原有的 19 KB 增量预算。编辑器分块只在首次新建时下载。
  const { paths: added, gzip: listBytes } = await measure("rule list", 19_000)
  assert.ok(![...cold, ...added].some((path) => path.includes("/profile-rule-form-")))
  assert.ok(added.some((path) => path.includes("/profile-rules-")))
  checkCalls("/me/rules", "/me/telegram")
  await page.getByRole("searchbox", { name: "搜索收件规则" }).fill("invoice.pdf")
  await page.getByText("Delivery 101", { exact: true }).waitFor()
  checkCalls()
  await measure("local search", 0)
  const create = page.getByRole("button", { name: "新建规则", exact: true })
  await create.click()
  const dialog = page.getByRole("dialog")
  await dialog.getByRole("combobox").filter({ hasText: "Invoices-work" }).waitFor()
  const editor = await measure("first rule editor", 19_000 - listBytes)
  assert.ok(editor.paths.some((path) => path.includes("/profile-rule-form-")))
  checkCalls("/mail/labels?mailboxId=work")
  await dialog.getByLabel("适用邮箱").click()
  await page.getByRole("option", { name: boxes[1].address }).click()
  await dialog.getByRole("combobox").filter({ hasText: "Invoices-personal" }).waitFor()
  assert.equal(await dialog.getByRole("combobox").filter({ hasText: "Invoices-work" }).count(), 0)
  checkCalls("/mail/labels?mailboxId=personal")
  await page.keyboard.press("Escape")
  await dialog.waitFor({ state: "hidden" })
  await page.getByText("Delivery 101", { exact: true }).waitFor()
  await measure("mailbox change and close", 0)
  checkCalls()
})
