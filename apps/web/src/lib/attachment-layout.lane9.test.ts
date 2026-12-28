// Build apps/web once, then run node --test src/lib/attachment-layout.lane9.test.ts
// with CHROMIUM_PATH set and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test, type TestContext } from "node:test"
import { preview } from "vite"
import type { MailMessage } from "./api-types"

const stamp = "2026-04-01T07:00:00Z"
const email = "reader@example.test"
const mail: MailMessage = {
  id: "proof",
  mailboxId: "box",
  folderId: "inbox",
  folder: "Inbox",
  messageUid: "proof",
  imapUid: 1,
  imapModseq: 1,
  messageId: "<proof@example.test>",
  from: "design@example.test",
  to: [email],
  cc: [],
  subject: "校样",
  snippet: "请查看附件",
  sentAt: stamp,
  receivedAt: stamp,
  sizeBytes: 102400,
  hasAttachments: true,
  isRead: true,
  isStarred: false,
}
const options = { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH" }

async function reader(
  t: TestContext,
  dark: boolean,
  filename: string,
  contentType: string,
  makeFile: () => string
) {
  const { chromium } = createRequire(import.meta.url)("playwright-core")
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  const page = await browser.newPage({
    viewport: dark ? { width: 375, height: 812 } : { width: 1440, height: 900 },
    reducedMotion: dark ? "reduce" : "no-preference",
  })
  page.setDefaultTimeout(10000)
  const bytes = Buffer.from(await page.evaluate(makeFile), "base64")
  const part = {
    id: "proof-file",
    messageId: mail.id,
    filename,
    contentType,
    createdAt: stamp,
    sizeBytes: bytes.length,
  }
  const box = { id: "box", address: email, userId: "reader", status: "active", access: "owner" }
  const user = {
    id: box.userId,
    email,
    displayName: "Reader",
    role: "user",
    limits: {},
    permissions: ["mail.access", "mail.messages.read", "mail.attachments.download"],
  }
  const responses = new Map<string, unknown>([
    ["/me", { user, preferences: {} }],
    ["/public/settings", { siteTitle: "Blue Mail" }],
    ["/mail/mailboxes", { items: [box] }],
    [
      "/mail/folders",
      { items: [{ id: "inbox", name: "Inbox", role: "inbox", unreadCount: 0, totalCount: 1 }] },
    ],
    ["/mail/messages", { items: [mail], totalCount: 1, nextCursor: "" }],
    ["/mail/messages/proof", { ...mail, bodyText: mail.snippet, attachments: [part] }],
    ["/mail/labels", { items: [] }],
    ["/mail/send-queue", { items: [], total: 0, activeCount: 0 }],
  ])
  let downloads = 0
  let release!: () => void
  const hold = new Promise<void>((resolve) => {
    release = resolve
  })
  const server = await preview({
    configFile: false,
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "attachment-layout",
        configurePreviewServer(server) {
          server.middlewares.use("/api", async (req, res) => {
            const path = new URL(req.url!, "http://localhost").pathname
            if (path === "/events") return res.writeHead(204).end()
            if (path === "/mail/attachments/proof-file") {
              downloads++
              await hold
              res.writeHead(200, {
                "Content-Type": contentType,
                "Content-Disposition": "attachment",
                "Cache-Control": "no-store",
              })
              return res.end(bytes)
            }
            res.writeHead(responses.has(path) ? 200 : 404, { "Content-Type": "application/json" })
            res.end(JSON.stringify(responses.get(path) ?? {}))
          })
        },
      },
    ],
  })
  t.after(async () => {
    release()
    await server.close()
  })
  if (dark) await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
  await page.goto(server.resolvedUrls!.local[0])
  await page.locator('[data-mail-row-id="proof"]').click()
  const files = page.getByRole("region", { name: "邮件附件" })
  const trigger = files.getByRole("button", { name: "预览", exact: true })
  await trigger.click()
  const dialog = page.getByRole("dialog", { name: filename })
  await dialog.getByRole("status").filter({ hasText: "正在加载附件…" }).waitFor()
  await dialog.evaluate(async (el: HTMLElement) => {
    await Promise.all(el.getAnimations().map((a) => a.finished))
  })
  const bounds = await dialog.boundingBox()
  assert.equal(
    await dialog.getByRole("link", { name: "下载附件" }).getAttribute("download"),
    filename
  )
  release()
  async function finish() {
    assert.deepEqual(await dialog.boundingBox(), bounds, "preview must not resize the shell")
    assert.ok(
      await dialog.evaluate(
        (el: HTMLElement) =>
          el.scrollWidth <= el.clientWidth + 1 && el.scrollHeight <= el.clientHeight + 1
      )
    )
    await page.keyboard.press("Escape")
    await dialog.waitFor({ state: "detached" })
    await page.waitForFunction(() => document.activeElement?.textContent === "预览")
    assert.equal(downloads, 1)
  }
  return { page, dialog, finish }
}

// Evaluate inside Chromium so the test decodes an actual non-square PNG.
function proof() {
  const canvas = document.createElement("canvas")
  canvas.width = 2400
  canvas.height = 1600
  const ctx = canvas.getContext("2d")!
  ctx.fillStyle = "#175dc7"
  ctx.fillRect(0, 0, 2400, 1600)
  ctx.fillStyle = "white"
  ctx.fillRect(1500, 600, 120, 80)
  return canvas.toDataURL().split(",")[1]
}
function geometry(el: HTMLElement) {
  const image = el.querySelector("img")!.getBoundingClientRect(),
    box = el.getBoundingClientRect()
  return {
    width: image.width,
    height: image.height,
    x: (box.left + box.width / 2 - image.left) / image.width,
    y: (box.top + box.height / 2 - image.top) / image.height,
    viewWidth: el.clientWidth,
    viewHeight: el.clientHeight,
  }
}

test(
  "zoom to a point on an image, pan, rotate and refit after narrowing the reader",
  options,
  async (t) => {
    const filename = "proof-wide.png"
    const { page, dialog, finish } = await reader(t, false, filename, "image/png", proof)
    const region = dialog.getByRole("region", { name: "图片预览" })
    const image = region.getByRole("img", { name: filename })
    await image.waitFor()
    async function fitted(sideways: boolean, initialHeight = 0, smaller = false) {
      await page.waitForFunction(
        ([rotated, initial, shrunk]: [boolean, number, boolean]) => {
          const img = document.querySelector<HTMLImageElement>('[role="dialog"] img')
          const box = img?.closest('[role="region"]')
          if (!box || !img?.naturalWidth) return false
          const { width, height } = img.getBoundingClientRect()
          return (
            (initial === 0 || (shrunk ? height < initial : Math.abs(height - initial) < 1)) &&
            height > width === rotated &&
            Math.min(Math.abs(width - box.clientWidth), Math.abs(height - box.clientHeight)) < 1
          )
        },
        [sideways, initialHeight, smaller]
      )
      const g = await region.evaluate(geometry)
      assert.ok(g.width <= g.viewWidth + 1 && g.height <= g.viewHeight + 1)
      assert.ok(Math.abs(g.x - 0.5) < 0.002 && Math.abs(g.y - 0.5) < 0.002)
      assert.ok(Math.abs(g.width / g.height - (sideways ? 2 / 3 : 3 / 2)) < 0.002)
      assert.equal(
        await dialog.getByRole("status").innerText(),
        Math.round((100 * g.width) / (sideways ? 1600 : 2400)) + "%"
      )
      return g
    }
    const first = await fitted(false)
    await image.dblclick({ position: { x: first.width * 0.65, y: first.height * 0.4 } })
    await dialog.getByText("100%", { exact: true }).waitFor()
    const zoom = await region.evaluate(geometry)
    assert.equal(zoom.width, 2400)
    assert.equal(zoom.height, 1600)
    assert.ok(
      Math.abs(zoom.x - 0.65) < 0.004 && Math.abs(zoom.y - 0.4) < 0.004,
      JSON.stringify(zoom)
    )
    const box = await region.boundingBox()
    const x = box.x + box.width / 2,
      y = box.y + box.height / 2
    await page.mouse.move(x, y)
    await page.mouse.down()
    await page.mouse.move(x + 72, y - 48, { steps: 4 })
    await page.mouse.up()
    const pan = await region.evaluate(geometry)
    assert.ok(
      Math.abs((zoom.x - pan.x) * 2400 - 72) < 2 && Math.abs((pan.y - zoom.y) * 1600 - 48) < 2
    )
    await region.press("r")
    const rotated = await region.evaluate(geometry)
    assert.equal(rotated.width, 1600)
    assert.equal(rotated.height, 2400)
    assert.ok(Math.abs(rotated.x - (1 - pan.y)) < 0.002 && Math.abs(rotated.y - pan.x) < 0.002)
    await dialog.getByRole("button", { name: "适应窗口" }).click()
    const portrait = await fitted(true)
    await page.setViewportSize({ width: 900, height: 640 })
    await fitted(true, portrait.height, true)
    await page.setViewportSize({ width: 1440, height: 900 })
    await fitted(true, portrait.height)
    assert.equal(await dialog.getByRole("button", { name: "缩小图片" }).isDisabled(), true)
    await finish()
  }
)

test(
  "narrow dark text preview keeps the active match visible as wrapping and search change",
  options,
  async (t) => {
    const filename = "ملاحظات-" + "ProgressNotes".repeat(6) + ".txt"
    const { dialog, page, finish } = await reader(
      t,
      true,
      filename,
      "text/plain; charset=utf-8",
      () =>
        btoa(
          "Start\n" +
            "Log line\n".repeat(60) +
            "A".repeat(340) +
            "Review\n" +
            "Next\n".repeat(60) +
            "review\nEnd"
        )
    )
    const pre = dialog.locator("pre")
    await pre.waitFor()
    const title = dialog.getByRole("heading", { name: filename })
    assert.equal(
      await title.locator("bdi").evaluate((el: HTMLElement) => getComputedStyle(el).direction),
      "rtl"
    )
    assert.ok(
      await title.evaluate(
        (el: HTMLElement) => el.scrollWidth <= el.clientWidth + 1 && el.clientHeight > 0
      )
    )
    const wrap = dialog.getByRole("button", { name: "自动换行" })
    const search = dialog.getByRole("searchbox", { name: "在附件中查找" })
    await page.keyboard.press("Control+f")
    assert.ok(await search.evaluate((el: HTMLElement) => document.activeElement === el))
    await search.fill("review")
    async function visibleMatch(word: string, count: string, wrapped: boolean) {
      await dialog.getByText(count, { exact: true }).waitFor()
      const mark = pre.locator("mark")
      assert.equal(await mark.innerText(), word)
      const state = await mark.evaluate((el: HTMLElement) => {
        const pre = el.closest("pre")!,
          box = pre.getBoundingClientRect(),
          hit = el.getBoundingClientRect()
        // Read the actual foreground over the painted highlight in sRGB.
        const ctx = document.createElement("canvas").getContext("2d")!
        const luminance = (color: string) => {
          ctx.fillStyle = color
          ctx.fillRect(0, 0, 1, 1)
          const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, (byte) => {
            const x = byte / 255
            return x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4
          })
          return 0.2126 * r + 0.7152 * g + 0.0722 * b
        }
        const style = getComputedStyle(el)
        const bg = luminance(style.backgroundColor)
        const fg = luminance(style.color)
        return {
          visible:
            hit.left >= box.left &&
            hit.right <= box.right + 1 &&
            hit.top >= box.top &&
            hit.bottom <= box.bottom + 1,
          wrapped: pre.scrollWidth <= pre.clientWidth + 1,
          top: pre.scrollTop,
          left: pre.scrollLeft,
          highlighted: style.backgroundColor !== getComputedStyle(pre).backgroundColor,
          contrast: (Math.max(fg, bg) + 0.05) / (Math.min(fg, bg) + 0.05),
        }
      })
      assert.ok(
        state.visible && state.highlighted && state.contrast >= 4.5 && state.top > 0,
        JSON.stringify(state)
      )
      assert.equal(state.wrapped, wrapped)
      return state
    }
    await visibleMatch("Review", "1 / 2", true)
    await wrap.click()
    const first = await visibleMatch("Review", "1 / 2", false)
    assert.ok(first.left > 0)
    await search.press("Enter")
    const second = await visibleMatch("review", "2 / 2", false)
    assert.ok(second.top > first.top && second.left < first.left)
    await search.press("Shift+Enter")
    await visibleMatch("Review", "1 / 2", false)
    await wrap.click()
    await visibleMatch("Review", "1 / 2", true)
    await dialog.getByRole("button", { name: "区分大小写" }).click()
    await visibleMatch("review", "1 / 1", true)
    await search.press("Escape")
    await pre.locator("mark").waitFor({ state: "detached" })
    assert.equal(await search.inputValue(), "")
    await finish()
  }
)
