// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"

const displayName = "🌙 " + "Dispatch".repeat(9)
const original = "/api/me/avatar?v=1"
const replacement = "/api/me/avatar?v=2"
const gif = Buffer.from("R0lGODlhAQABAIAAAABm/////ywAAAAAAQABAAACAUwAOw==", "base64")

function gate() {
  let release!: () => void
  const pending = new Promise<void>((resolve) => (release = resolve))
  return { pending, release }
}

function square(el: HTMLElement) {
  const { width, height, x, y } = el.getBoundingClientRect()
  return { width, height, x, y }
}

test(
  "profile and mailbox share avatar loading, fallback, replacement and removal without shifting controls",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const firstImage = gate()
    const upload = gate()
    const secondImage = gate()
    const writes: string[] = []
    const mailbox = {
      id: "box",
      userId: "reader",
      address: "reader@example.test",
      status: "active",
      access: "owner",
    }
    const user = {
      id: mailbox.userId,
      email: mailbox.address,
      role: "user",
      displayName,
      avatarUrl: original as string | undefined,
      createdAt: "2026-01-01T00:00:00Z",
      permissions: ["mail.access", "mail.messages.read"],
    }
    const routes = new Map<string, unknown>([
      ["/me", { user, preferences: {} }],
      ["/public/settings", { siteTitle: "Blue Mail" }],
      ["/mail/mailboxes", { items: [mailbox] }],
      ["/mail/folders", { items: [{ id: "inbox", name: "Inbox", role: "inbox" }] }],
      ["/mail/messages", { items: [], totalCount: 0 }],
      ["/mail/labels", { items: [] }],
      ["/mail/send-queue", { items: [], activeCount: 0, total: 0 }],
    ])
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "account-avatar-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const path = new URL(req.url!, "http://localhost").pathname
              const json = (body: unknown, status = 200) =>
                res
                  .writeHead(status, {
                    "Content-Type": "application/json",
                    "Cache-Control": "no-store",
                  })
                  .end(JSON.stringify(body))
              if (path === "/events") return res.writeHead(204).end()
              if (req.method !== "GET") writes.push(req.method + " " + path)
              if (path === "/me/avatar") {
                if (req.method === "POST") {
                  const chunks: Buffer[] = []
                  for await (const chunk of req) chunks.push(chunk)
                  if (!Buffer.concat(chunks).includes(gif)) return json({}, 400)
                  await upload.pending
                  user.avatarUrl = replacement
                  return json({ ok: true, avatarUrl: replacement })
                }
                if (req.method === "DELETE") {
                  user.avatarUrl = undefined
                  return json({ ok: true })
                }
                if (req.originalUrl === original) {
                  await firstImage.pending
                  return json({}, 404)
                }
                if (req.originalUrl === replacement) {
                  await secondImage.pending
                  return res.writeHead(200, { "Content-Type": "image/gif" }).end(gif)
                }
              }
              return json(routes.get(path) ?? {}, routes.has(path) ? 200 : 404)
            })
          },
        },
      ],
    })
    t.after(async () => {
      firstImage.release()
      upload.release()
      secondImage.release()
      await server.close()
    })
    const page = await browser.newPage({
      viewport: { width: 1360, height: 860 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(7000)
    const header = page.locator('[data-sidebar="header"]')
    const main = page.getByRole("main")
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    const initial = header.getByText("🌙", { exact: true })
    const largeInitial = main.getByText("🌙", { exact: true })
    const portrait = main.getByRole("img", { name: displayName, exact: true })
    const icon = header.getByRole("img", { name: displayName, exact: true })
    const name = header.getByText(displayName, { exact: true })
    const start = page.waitForRequest("**" + original)
    await page.goto(server.resolvedUrls!.local[0], { waitUntil: "domcontentloaded" })
    await button("设置").waitFor()
    await start
    const before = await name.evaluate(square)
    assert.equal(await initial.count(), 0)
    assert.equal(await icon.count(), 0)
    firstImage.release()
    await initial.waitFor()
    assert.deepEqual(await name.evaluate(square), before)
    const small = await initial.evaluate(square)
    assert.ok(small.width === small.height && small.width >= 24 && small.x + small.width < before.x)
    assert.ok(
      await name.evaluate(
        (el: HTMLElement) =>
          el.scrollWidth > el.clientWidth && getComputedStyle(el).textOverflow === "ellipsis"
      )
    )
    await button("切换到深色").click()
    await button("切换到浅色").waitFor()
    await button("设置").click()
    await largeInitial.waitFor()
    await initial.waitFor()
    const large = await largeInitial.evaluate(square)
    assert.ok(large.width === large.height && large.width > small.width)
    assert.equal(
      await largeInitial.evaluate((el: HTMLElement) => getComputedStyle(el).colorScheme),
      "dark"
    )
    const uploadButton = button("上传头像")
    const originalPosition = await uploadButton.evaluate(square)
    const chooser = page.waitForEvent("filechooser")
    await uploadButton.click()
    const updated = page.waitForRequest("**" + replacement)
    await (await chooser).setFiles({ name: "portrait.gif", mimeType: "image/gif", buffer: gif })
    await button("上传中...").waitFor()
    assert.ok(await button("移除头像").isDisabled())
    assert.ok((await initial.isVisible()) && (await largeInitial.isVisible()))
    upload.release()
    await updated
    await uploadButton.waitFor()
    assert.equal(await largeInitial.count(), 0)
    assert.equal(await initial.count(), 0)
    assert.equal(await portrait.count(), 0)
    assert.deepEqual(await uploadButton.evaluate(square), originalPosition)
    secondImage.release()
    await portrait.waitFor()
    await icon.waitFor()
    assert.deepEqual(await portrait.evaluate(square), large)
    assert.deepEqual(await icon.evaluate(square), small)
    assert.deepEqual(await uploadButton.evaluate(square), originalPosition)
    for (const img of [portrait, icon]) {
      assert.equal(await img.getAttribute("src"), replacement)
      assert.ok(await img.evaluate((el: HTMLImageElement) => el.complete && el.naturalWidth > 0))
    }
    await page.goBack()
    await button("切换到浅色").waitFor()
    await icon.waitFor()
    assert.equal(await icon.getAttribute("src"), replacement)
    assert.deepEqual(await icon.evaluate(square), small)
    await button("设置").click()
    await portrait.waitFor()
    await button("移除头像").click()
    const dialog = page.getByRole("dialog", { name: "移除头像？" })
    await dialog.getByRole("button", { name: "移除", exact: true }).click()
    await dialog.waitFor({ state: "hidden" })
    await largeInitial.waitFor()
    assert.deepEqual(await largeInitial.evaluate(square), large)
    assert.equal(await portrait.count(), 0)
    assert.equal(await button("移除头像").count(), 0)
    await page.goBack()
    await button("设置").waitFor()
    await initial.waitFor()
    assert.deepEqual(await initial.evaluate(square), small)
    assert.equal(await icon.count(), 0)
    assert.deepEqual(writes, ["POST /me/avatar", "DELETE /me/avatar"])
  }
)
