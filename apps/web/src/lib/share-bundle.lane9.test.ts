// After a Vite build, run with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { gzipSync } from "node:zlib"
import { preview } from "vite"
import type { MailboxShare } from "./api-types"

const stamp = "2026-01-01T00:00:00Z"
const owner = {
  id: "owner",
  displayName: "Owner",
  email: "owner@example.test",
  role: "user",
  permissions: ["mail.access", "mail.messages.read", "mail.contacts.manage"],
}
const box = { id: "work", address: "work@example.test", access: "owner", status: "active" }
const folder = { id: "review", name: "Review" }
const label = { id: "billing", name: "Billing" }
const shares: MailboxShare[] = ["north", "south"].map((id) => ({
  id,
  mailboxId: box.id,
  mailboxAddress: box.address,
  ownerUserId: owner.id,
  ownerEmail: owner.email,
  ownerName: owner.displayName,
  sharedWithUserId: id,
  sharedWithEmail: id + "@example.test",
  sharedWithName: id,
  scope: "custom",
  folderIds: [folder.id],
  folderNames: [folder.name],
  labelIds: [label.id],
  labelNames: [label.name],
  includeStarred: false,
  allowAttachments: true,
  version: 1,
  status: "active",
  createdAt: stamp,
}))

test(
  "contacts defer sharing assets and concurrent scope pickers share one folder and label request",
  {
    skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for Chromium tests",
  },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const directory = "/me/mailbox-shares"
    const notices = "/me/notifications"
    const owned = "/mail/mailboxes?owned=1"
    const folders = "/mail/folders?mailboxId=work"
    const labels = "/mail/labels?mailboxId=work"
    const calls: string[] = []
    let release!: () => void
    const scopes = new Promise<void>((resolve) => (release = resolve))
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "share-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const path = req.url || ""
              const send = (value: unknown, status = 200) =>
                res
                  .writeHead(status, {
                    "Content-Type": "application/json",
                    "Cache-Control": "no-store",
                  })
                  .end(JSON.stringify(value))
              if (req.method !== "GET") {
                calls.push(req.method + " " + path)
                return send({}, 405)
              }
              if (path === "/me") return send({ user: owner, preferences: {} })
              if (path === "/public/settings") return send({ siteTitle: "Blue Mail" })
              calls.push(path)
              if (path === "/me/contacts") return send({ items: [] })
              if (path === owned) return send({ items: [box] })
              if (path === directory) return send({ items: shares })
              if (path === notices) return send({ items: [], unreadCount: 0 })
              if (path === folders || path === labels) {
                await scopes
                return send({ items: [path === folders ? folder : label] })
              }
              const share = shares.find((s) => path === directory + "/" + s.id + "/audit")
              if (share)
                return send({
                  items: [
                    {
                      id: "access-" + share.id,
                      shareId: share.id,
                      event: "accessed",
                      actorEmail: share.sharedWithEmail,
                      details: {},
                      createdAt: stamp,
                    },
                  ],
                })
              return send({}, 404)
            })
          },
        },
      ],
    })
    t.after(async () => {
      release()
      await server.close()
    })
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 1440, height: 960 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(8000)
    const assets = new Map<string, Promise<Buffer>>()
    page.on("response", (res: { url(): string; body(): Promise<Buffer> }) => {
      const path = new URL(res.url()).pathname
      if ((path.endsWith(".js") || path.endsWith(".css")) && !assets.has(path))
        assets.set(path, res.body())
    })
    const measured = new Set<string>()
    async function measure(stage: string, budget: number, maxFiles: number) {
      const added: string[] = []
      let bytes = 0
      for (const [path, pending] of assets) {
        if (measured.has(path)) continue
        const body = await pending
        assert.ok(body.length, path)
        bytes += gzipSync(body, { level: 9 }).length
        measured.add(path)
        added.push(path)
      }
      t.diagnostic(stage + " added " + bytes + " gzip bytes in " + added.length + " JS/CSS files")
      assert.ok(
        bytes <= budget && added.length <= maxFiles,
        stage + " over budget: " + added.join(", ")
      )
      return added
    }
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)
    await page.getByText("暂无联系人", { exact: true }).waitFor()
    const cold = await measure("cold contacts", 295_000, 56)
    assert.ok(cold.some((p) => p.includes("/profile-contacts-")))
    assert.ok(!cold.some((p) => p.includes("/profile-sharing-")))
    assert.deepEqual(calls, ["/me/contacts"])
    await button("邮箱共享").click()
    const edit = page.getByTitle("编辑共享", { exact: true }).first()
    await edit.waitFor()
    await t.waitFor(() =>
      assert.deepEqual(calls.slice(1).sort(), [owned, notices, directory].sort())
    )
    const added = await measure("open sharing", 14_500, 12)
    assert.ok(added.some((p) => p.includes("/profile-sharing-")))
    // Keep both requests in flight while the second consumer mounts. Its saved
    // selection must not become the selection of the new grant.
    await button("自定义范围").click()
    await t.waitFor(() => assert.deepEqual(calls.slice(4).sort(), [folders, labels]))
    await edit.click()
    const dialog = page.getByRole("dialog")
    await dialog.getByText("加载中...", { exact: true }).first().waitFor()
    release()
    for (const name of [folder.name, label.name]) {
      const selected = dialog.getByRole("checkbox", { name, exact: true })
      await selected.waitFor()
      assert.equal(await selected.isChecked(), true)
    }
    await dialog.getByRole("button", { name: "取消", exact: true }).click()
    await dialog.waitFor({ state: "hidden" })
    for (const name of [folder.name, label.name])
      assert.equal(await page.getByRole("checkbox", { name, exact: true }).isChecked(), false)
    assert.deepEqual(calls.slice(4).sort(), [folders, labels])
    const audits = page.getByTitle("查看审计", { exact: true })
    for (const index of [0, 1, 0]) {
      await audits.nth(index).click()
      const event = dialog.getByText("访问邮箱", { exact: true })
      await event.waitFor()
      assert.equal(
        await dialog.getByTitle(shares[index].sharedWithEmail, { exact: true }).count(),
        1
      )
      assert.equal(
        await dialog.getByTitle(shares[1 - index].sharedWithEmail, { exact: true }).count(),
        0
      )
      await page.keyboard.press("Escape")
      await dialog.waitFor({ state: "hidden" })
    }
    assert.deepEqual(
      calls.slice(6),
      shares.map((s) => directory + "/" + s.id + "/audit")
    )
    await measure("scope and audit dialogs", 0, 0)
  }
)
