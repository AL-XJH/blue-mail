// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailMessage } from "./api-types"

const mailbox = {
  id: "desk",
  userId: "reader",
  address: "reader@example.test",
  status: "active",
  access: "owner",
}
function message(id: string, folder: string, uid: number): MailMessage {
  const stamp = new Date(Date.UTC(2026, 1, 3, 0, 0, 10 - uid)).toISOString()
  return {
    id,
    mailboxId: mailbox.id,
    folderId: folder.toLowerCase(),
    folder,
    messageUid: id,
    imapUid: uid,
    imapModseq: uid,
    messageId: "<" + id + "@example.test>",
    subject: "Report " + id,
    from: "reports@example.test",
    to: [mailbox.address],
    cc: [],
    sentAt: stamp,
    receivedAt: stamp,
    snippet: "Quarterly report",
    isRead: true,
    isStarred: true,
    hasAttachments: false,
    sizeBytes: 4096,
  }
}

type Operation = { action: string; ids: string[] }
for (const swapped of [false, true]) {
  test(
    swapped
      ? "mixed deletion rejects receipts whose failed IDs belong to the other request"
      : "mixed deletion waits for both actions and retries only the failed move from starred mail",
    { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH" },
    async (t) => {
      const { chromium } = createRequire(import.meta.url)("playwright-core")
      const moved = message("moved", "Inbox", 1)
      const deleted = message("deleted", "Trash", 2)
      const blocked = message("blocked", "Archive", 3)
      const missing = message("missing", "Trash", 4)
      let items = [moved, deleted, blocked, missing]
      let reads = 0
      const requests: Operation[] = []
      let release!: () => void
      const pending = new Promise<void>((resolve) => (release = resolve))
      const server = await preview({
        configFile: false,
        preview: { host: "127.0.0.1", port: 0 },
        plugins: [
          {
            name: "mixed-delete-fixtures",
            configurePreviewServer(server) {
              server.middlewares.use("/api", async (req, res) => {
                const { pathname, searchParams } = new URL(req.url!, "http://localhost")
                const json = (value: unknown, status = 200) =>
                  res
                    .writeHead(status, {
                      "Content-Type": "application/json",
                      "Cache-Control": "no-store",
                    })
                    .end(JSON.stringify(value))
                const list = (rows: MailMessage[]) =>
                  json({ items: rows, totalCount: rows.length, nextCursor: "" })
                if (pathname === "/events") return res.writeHead(204).end()
                if (pathname === "/me")
                  return json({
                    user: {
                      id: mailbox.userId,
                      email: mailbox.address,
                      displayName: "Reader",
                      role: "user",
                      permissions: ["mail.access", "mail.messages.read", "mail.messages.organize"],
                    },
                    preferences: {},
                  })
                if (pathname === "/public/settings") return json({ siteTitle: "Blue Mail" })
                if (pathname === "/mail/mailboxes") return json({ items: [mailbox] })
                if (pathname === "/mail/folders")
                  return json({
                    items: ["Inbox", "Archive", "Trash"].map((name) => ({
                      id: name.toLowerCase(),
                      name,
                      role: name.toLowerCase(),
                      totalCount: items.filter((row) => row.folder === name).length,
                      unreadCount: 0,
                    })),
                  })
                if (pathname === "/mail/labels") return json({ items: [] })
                if (pathname === "/mail/messages")
                  return list(items.filter((row) => row.folder === searchParams.get("folder")))
                if (pathname === "/mail/starred") {
                  reads++
                  return list(items)
                }
                if (pathname === "/mail/messages/bulk" && req.method === "POST") {
                  const chunks: Buffer[] = []
                  for await (const chunk of req) chunks.push(chunk)
                  const operation: Operation = JSON.parse(Buffer.concat(chunks).toString())
                  requests.push(operation)
                  if (operation.action === "delete") {
                    await pending
                    items = items.filter(
                      (row) => row.id !== deleted.id && (swapped || row.id !== missing.id)
                    )
                    return json({
                      ok: !swapped,
                      updated: 1,
                      missing: swapped ? [] : [missing.id],
                      failed: swapped ? [blocked.id] : [],
                    })
                  }
                  if (operation.action === "trash") {
                    const retry = operation.ids.length === 1
                    const target = retry ? blocked : moved
                    items = items.map((row) =>
                      row.id === target.id ? { ...row, folder: "Trash", folderId: "trash" } : row
                    )
                    return json({
                      ok: retry,
                      updated: 1,
                      missing: [],
                      failed: retry ? [] : [swapped ? missing.id : blocked.id],
                    })
                  }
                }
                return json({}, 404)
              })
            },
          },
        ],
      })
      t.after(() => server.close())
      const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
      t.after(async () => {
        release()
        await browser.close()
      })
      const page = await browser.newPage({
        viewport: { width: 1440, height: 900 },
        reducedMotion: "reduce",
      })
      page.setDefaultTimeout(6000)
      const row = (msg: MailMessage) => page.locator('[data-mail-row-id="' + msg.id + '"]')
      const checked = (msg: MailMessage) =>
        row(msg).getByRole("checkbox", { name: "选择邮件" }).isChecked()
      const exact = (name: string) => page.getByText(name, { exact: true })
      const confirm = page.getByRole("dialog", { name: "删除所选邮件？" })
      const openDialog = async () => {
        await page.getByRole("button", { name: "批量操作", exact: true }).click()
        await page.getByRole("menuitem", { name: "删除", exact: true }).click()
        await confirm.waitFor()
      }
      await page.goto(server.resolvedUrls!.local[0])
      await row(moved).waitFor()
      await exact("星标邮件").click()
      await row(missing).waitFor()
      await page.getByRole("checkbox", { name: "选择当前页邮件" }).check()
      await exact("已选 4 封").waitFor()
      await openDialog()
      await exact("将永久删除回收站中的 2 封邮件，无法恢复。其余 2 封将移入回收站。").waitFor()
      assert.equal(requests.length, 0)
      const before = reads
      const moveResponse = page.waitForResponse((res: { url: () => string }) =>
        res.url().endsWith("/messages/bulk")
      )
      await confirm.getByRole("button", { name: "确认删除所选邮件" }).click()
      await moveResponse
      await t.waitFor(() => assert.equal(requests.length, 2))
      assert.deepEqual(
        requests.slice().sort((a, b) => a.action.localeCompare(b.action)),
        [
          { action: "delete", ids: [deleted.id, missing.id] },
          { action: "trash", ids: [moved.id, blocked.id] },
        ]
      )
      await page.keyboard.press("Escape")
      assert.equal(await confirm.getAttribute("aria-busy"), "true")
      assert.equal(await confirm.getByRole("button", { name: "取消" }).isDisabled(), true)
      assert.equal(reads, before, "the other group is still pending")
      release()
      await confirm.waitFor({ state: "hidden" })
      await row(deleted).waitFor({ state: "detached" })
      assert.ok(reads > before)
      if (swapped) {
        await exact("请核对邮件位置后再删除").waitFor()
        await exact("无法确认批量操作结果，请刷新列表后核对。").waitFor()
        // Combined counts and IDs balance, but neither per-operation receipt is trustworthy.
        await exact("已选 3 封").waitFor()
        await openDialog()
        await exact("将永久删除回收站中的 2 封邮件，无法恢复。其余 1 封将移入回收站。").waitFor()
        await confirm.getByRole("button", { name: "取消" }).click()
        await confirm.waitFor({ state: "hidden" })
        assert.equal(requests.length, 2)
        return
      }
      await exact("已处理 2 封，1 封失败，可再试一次").waitFor()
      await exact("另有 1 封已不存在，可能已在其它客户端删除").waitFor()
      await exact("已选 1 封").waitFor()
      assert.equal(await checked(moved), false)
      assert.equal(await checked(blocked), true)
      assert.equal(await row(missing).count(), 0)
      await openDialog()
      await exact("将把当前选中的 1 封邮件移入回收站。").waitFor()
      await confirm.getByRole("button", { name: "删除邮件" }).click()
      await confirm.waitFor({ state: "hidden" })
      await exact("已处理 1 封邮件").waitFor()
      assert.deepEqual(requests.slice(2), [{ action: "trash", ids: [blocked.id] }])
      assert.equal(await checked(blocked), false)
      assert.equal(await checked(moved), false)
      assert.equal(await exact("批量操作").count(), 0)
    }
  )
}
