// From apps/web after a Vite build: set CHROMIUM_PATH and put playwright-core on
// NODE_PATH, then run node --test src/lib/delivery-layout.lane9.test.ts
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test, type TestContext } from "node:test"
import { preview } from "vite"
import type { AdminDeliveryQueueItem } from "./api-types"

const date = "2026-05-18T08:00:00Z"
const id = "send-" + "9f86a2d1".repeat(6)
const reason =
  "550 5.1.1 Recipient rejected. " + "Mailbox unavailable. ".repeat(6) + "Check the address."
const failed: AdminDeliveryQueueItem = {
  id,
  queueType: "send",
  status: "failed",
  retryState: "terminal",
  attemptCount: 4,
  maxAttempts: 4,
  retryable: true,
  cancelable: true,
  lastError: reason,
  createdAt: date,
  updatedAt: date,
}
const items: AdminDeliveryQueueItem[] = [
  failed,
  ...(["pending", "delivered", "canceled"] as const).map((status) => ({
    id: "task-" + status,
    queueType: "send" as const,
    status,
    attemptCount: 1,
    maxAttempts: 4,
    createdAt: date,
    updatedAt: date,
  })),
]

async function openQueue(t: TestContext, dark: boolean) {
  const { chromium } = createRequire(import.meta.url)("playwright-core")
  let release!: () => void
  const hold = new Promise<void>((resolve) => {
    release = resolve
  })
  const server = await preview({
    configFile: false,
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "delivery-layout",
        configurePreviewServer(server) {
          server.middlewares.use("/api", async (req, res) => {
            const { pathname, searchParams } = new URL(req.url!, "http://localhost")
            const send = (data: unknown) => {
              res.writeHead(200, {
                "Content-Type": "application/json",
                "Cache-Control": "no-store",
              })
              res.end(JSON.stringify(data))
            }
            if (pathname === "/me")
              return send({
                user: {
                  id: "operator",
                  displayName: "Operator",
                  role: "admin",
                  permissions: [],
                  email: "operator@example.test",
                },
              })
            if (pathname === "/public/settings") return send({ siteTitle: "Blue Mail" })
            if (pathname === "/admin/delivery-queue" && req.method === "GET") {
              await hold
              const rows = searchParams.has("status") ? [] : items
              return send({
                items: rows,
                totalCount: rows.length,
                page: 1,
                limit: 50,
                hasMore: false,
                truncated: false,
              })
            }
            res.writeHead(404).end("{}")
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
    viewport: { width: 1440, height: 900 },
    reducedMotion: dark ? "reduce" : "no-preference",
  })
  page.setDefaultTimeout(8000)
  if (dark) await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
  await page.goto(new URL("admin?section=deliveryQueue", server.resolvedUrls!.local[0]).href)
  return { page, release }
}

// Measure both direct text (cards) and a nested label (table). Composite the
// translucent fills over the actual card, including the extra mobile surface.
function measureBadge(label: HTMLElement) {
  const badge = label.closest("div")!
  const dot = badge.querySelector<HTMLElement>('[aria-hidden="true"]')!
  const mark = dot.getBoundingClientRect(),
    box = badge.getBoundingClientRect()
  const ctx = document.createElement("canvas").getContext("2d")!
  const paint = (color: string) => {
    ctx.fillStyle = color
    ctx.fillRect(0, 0, 1, 1)
  }
  const light = () => {
    const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, (byte) => {
      const x = byte / 255
      return x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const stack: string[] = []
  for (let el: HTMLElement | null = label; el; el = el.parentElement)
    stack.unshift(getComputedStyle(el).backgroundColor)
  stack.forEach(paint)
  const bg = light()
  const color = getComputedStyle(label).color
  paint(color)
  const fg = light()
  return {
    color,
    ratio: (Math.max(fg, bg) + 0.05) / (Math.min(fg, bg) + 0.05),
    fits:
      label.scrollWidth <= label.clientWidth + 1 &&
      badge.scrollWidth <= badge.clientWidth + 1 &&
      badge.scrollHeight <= badge.clientHeight + 1,
    dotCentered:
      mark.width > 0 &&
      mark.height === mark.width &&
      Math.abs(mark.y + mark.height / 2 - box.y - box.height / 2) < 1,
  }
}

for (const dark of [false, true]) {
  test(
    (dark ? "dark reduced-motion" : "light") +
      " delivery queue from empty table to cards and scrollable detail",
    { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH" },
    async (t) => {
      const { page, release } = await openQueue(t, dark)
      const main = page.getByRole("main")
      const text = (name: string) => main.getByText(name, { exact: true })
      const button = (name: string) => main.getByRole("button", { name, exact: true })
      const busy = page.locator("main button").filter({ hasText: "刷新中..." })
      await busy.waitFor({ state: "attached" })
      assert.ok(await page.locator("#bm-startup").isVisible())
      assert.equal(await busy.isVisible(), false)
      assert.equal(await busy.isDisabled(), true)
      assert.equal(
        await page.evaluate(() => getComputedStyle(document.documentElement).colorScheme),
        dark ? "dark" : "light"
      )
      const spinning = await busy
        .locator("svg")
        .evaluate((svg: SVGElement) =>
          svg.getAnimations().some((a) => a.effect?.getComputedTiming().iterations === Infinity)
        )
      assert.equal(spinning, !dark)
      // The first page is laid out behind the startup screen.
      await page
        .locator("main")
        .locator('[role="status"][aria-busy="true"]')
        .filter({ hasText: "加载中..." })
        .waitFor({ state: "attached" })
      await page.evaluate(() => document.fonts.ready)
      const loading = await page
        .locator("main button")
        .filter({ hasText: "上一页" })
        .evaluate((el: Element) => el.getBoundingClientRect().toJSON())
      release()
      await text("暂无队列任务").waitFor()
      const empty = await button("上一页").boundingBox()
      assert.ok(
        loading &&
          empty &&
          Math.abs(loading.x - empty.x) < 1 &&
          Math.abs(loading.y - empty.y) < 1 &&
          Math.abs(loading.height - empty.height) < 1,
        "loading and empty states should occupy the same space"
      )
      await main.getByRole("combobox", { name: "状态筛选" }).click()
      await page.getByRole("option", { name: "全部状态" }).click()
      const trigger = button("查看任务详情：" + id)
      await trigger.waitFor()
      await page.mouse.move(0, 0)
      for (const width of [1440, 375]) {
        const mobile = width === 375
        await page.setViewportSize({ width, height: mobile ? 400 : 900 })
        await main.locator("table").waitFor({ state: mobile ? "detached" : "visible" })
        await trigger.waitFor()
        const link = await trigger.locator("span").evaluate((el: HTMLElement) => ({
          cropped:
            el.scrollWidth > el.clientWidth && getComputedStyle(el).textOverflow === "ellipsis",
          visible:
            el.getBoundingClientRect().left >= 0 && el.getBoundingClientRect().right <= innerWidth,
        }))
        assert.deepEqual(link, { cropped: true, visible: true })
        const palette = new Set<string>()
        for (const name of ["失败", "待处理", "已投递", "已取消"]) {
          const badge = await text(name).evaluate(measureBadge)
          assert.ok(badge.dotCentered && badge.fits, name)
          assert.ok(badge.ratio >= 4.5, name + " contrast " + badge.ratio)
          palette.add(badge.color)
        }
        assert.equal(palette.size, 4)
        const retry = await button("重试").boundingBox(),
          cancel = await button("取消").boundingBox()
        assert.ok(
          retry &&
            cancel &&
            retry.x + retry.width < cancel.x &&
            cancel.x + cancel.width <= width &&
            Math.abs(retry.y - cancel.y) < 1,
          "actions must fit side by side"
        )
      }
      await trigger.press("Enter")
      const dialog = page.getByRole("dialog", { name: "任务详情" })
      const close = dialog.getByRole("button", { name: "关闭", exact: true })
      await dialog.getByText(id, { exact: true }).waitFor()
      await dialog.evaluate(async (el: HTMLElement) => {
        await Promise.all(el.getAnimations().map((a) => a.finished))
      })
      const before = await close.boundingBox()
      const detail = dialog.getByText(reason, { exact: true })
      assert.ok(before)
      await dialog.evaluate((el: HTMLElement) => {
        el.scrollTop = el.scrollHeight
      })
      // Wait for the scroll handler to reposition the close button, independent of frame rate.
      await page.waitForFunction(
        ({ x, y }: { x: number; y: number }) => {
          const el = document.querySelector('[role="dialog"]')
          if (!el || el.scrollTop <= 0 || el.scrollHeight - el.scrollTop - el.clientHeight > 1)
            return false
          const button = document.elementFromPoint(x, y)?.closest("button")
          return button?.textContent === "关闭"
        },
        { x: before.x + before.width / 2, y: before.y + before.height / 2 }
      )
      const after = await close.boundingBox()
      assert.ok(
        before && after && Math.abs(before.y - after.y) < 1,
        "close follows the dialog viewport"
      )
      assert.ok(
        await dialog.evaluate(
          (el: HTMLElement) =>
            el.scrollWidth <= el.clientWidth + 1 && el.getBoundingClientRect().height <= innerHeight
        )
      )
      assert.ok(
        await detail.evaluate(
          (el: HTMLElement) =>
            el.getBoundingClientRect().bottom <= innerHeight &&
            el.scrollHeight <= el.clientHeight + 1
        )
      )
      await close.click()
      await dialog.waitFor({ state: "hidden" })
      await page.waitForFunction(
        (title: string) => document.activeElement?.getAttribute("title") === title,
        id
      )
    }
  )
}
