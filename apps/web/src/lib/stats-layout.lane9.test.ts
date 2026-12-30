// Build apps/web once, then run node --test src/lib/stats-layout.lane9.test.ts
// with CHROMIUM_PATH set and playwright-core available on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test, type TestContext } from "node:test"
import { preview } from "vite"
import type { MailStats } from "./api-types"

const mb = 1024 * 1024
const longName = "归档-" + "Project".repeat(12)
function mailboxStats(folder: string): MailStats {
  return {
    totalMessages: 40,
    unreadMessages: 10,
    starredMessages: 3,
    autoSpamCount: 0,
    attachmentCount: 2,
    attachmentBytes: mb,
    storageBytes: 6 * mb,
    quotaBytes: 8 * mb,
    quotaUsedPct: 75,
    byFolder: [
      { folder, role: "", count: 10, unread: 0, bytes: 4 * mb },
      { folder: "Trash", role: "trash", count: 0, unread: 0, bytes: 0 },
      { folder: "Inbox", role: "inbox", count: 30, unread: 10, bytes: 2 * mb },
    ],
  }
}
const empty: MailStats = {
  totalMessages: 0,
  unreadMessages: 0,
  starredMessages: 0,
  autoSpamCount: 0,
  attachmentCount: 0,
  attachmentBytes: 0,
  storageBytes: 0,
  quotaBytes: 8 * mb,
  quotaUsedPct: 0,
  byFolder: [],
}

function gate() {
  let resolve!: () => void
  const promise = new Promise<void>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

async function openStats(
  t: TestContext,
  narrow: boolean,
  error?: { request: number; code: number }
) {
  const { chromium } = createRequire(import.meta.url)("playwright-core")
  const folder = narrow ? "设计" : longName
  const stats = mailboxStats(folder)
  const items = ["work", "empty"].map((id) => ({
    id,
    address: id + "@example.test",
    userId: "reader",
    access: "owner",
    status: "active",
  }))
  const user = {
    id: "reader",
    displayName: "Reader",
    email: items[0].address,
    role: "user",
    limits: {},
    permissions: ["mail.access", "mail.stats.view", "mail.messages.organize"],
  }
  const load = gate()
  const refresh = gate()
  const requests: string[] = []
  const server = await preview({
    configFile: false,
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "stats-fixture",
        configurePreviewServer(server) {
          server.middlewares.use("/api", async (req, res) => {
            const { pathname, searchParams } = new URL(req.url!, "http://localhost")
            res.setHeader("Content-Type", "application/json")
            res.setHeader("Cache-Control", "no-store")
            const send = (data: unknown) => res.end(JSON.stringify(data))
            if (pathname === "/me") return send({ user, preferences: {} })
            if (pathname === "/public/settings") return send({ siteTitle: "Blue Mail" })
            if (pathname === "/mail/mailboxes" && searchParams.get("owned") === "1")
              return send({ items })
            if (pathname === "/me/stats") {
              const id = searchParams.get("mailboxId") || ""
              requests.push(id)
              if (id === "empty") return send(empty)
              if (id === "work") {
                const initial = requests.length === 1
                await (initial ? load : refresh).promise
                if (error && requests.length === error.request) {
                  res.writeHead(error.code).end(JSON.stringify({ error: "unavailable" }))
                  return
                }
                return send(initial ? stats : { ...stats, quotaBytes: 5 * mb, quotaUsedPct: 120 })
              }
            }
            res.writeHead(404).end("{}")
          })
        },
      },
    ],
  })
  t.after(async () => {
    load.resolve()
    refresh.resolve()
    await server.close()
  })
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(async () => browser.close())
  const page = await browser.newPage({ viewport: { width: narrow ? 390 : 1440, height: 900 } })
  page.setDefaultTimeout(8000)
  if (narrow) await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
  await page.goto(new URL("profile?tab=stats", server.resolvedUrls!.local[0]).href)
  return { page, load, refresh, requests, folder }
}

test(
  "statistics retain the last report and selected metric when refreshing fails",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { page, load, refresh, requests } = await openStats(t, false, { request: 2, code: 429 })
    load.resolve()
    const main = page.getByRole("main")
    const panel = main.locator("[data-stats-split]")
    const metric = panel.getByRole("button", { name: "存储用量" })
    await metric.click()
    const quota = panel.locator("[data-read-state-card] + div")
    await quota.getByText("75%", { exact: true }).waitFor()
    const archive = main.getByRole("button", { name: /归档已读收件箱/ })
    assert.equal(await archive.isEnabled(), true)

    const reload = main.getByRole("button", { name: "刷新", exact: true })
    await reload.click()
    refresh.resolve()
    await main.getByRole("alert").waitFor()
    assert.equal(await panel.isVisible(), true)
    assert.equal(await metric.getAttribute("aria-pressed"), "true")
    assert.equal(await quota.getByText("75%", { exact: true }).isVisible(), true)
    assert.equal(await archive.isEnabled(), false)
    assert.match(await main.getByRole("alert").innerText(), /统计刷新失败，当前显示上次结果/)

    await reload.click()
    await quota.getByText("120%", { exact: true }).waitFor()
    assert.equal(await main.getByRole("alert").count(), 0)
    assert.equal(await metric.getAttribute("aria-pressed"), "true")
    assert.equal(await archive.isEnabled(), true)
    assert.deepEqual(requests, ["work", "work", "work"])
  }
)

for (const error of [
  { request: 1, code: 429 },
  { request: 2, code: 404 },
]) {
  test(
    error.request === 1
      ? "initial statistics failure renders an error without a report"
      : "removed mailbox hides its cached statistics",
    { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
    async (t) => {
      const { page, load, refresh, requests } = await openStats(t, false, error)
      const main = page.getByRole("main")
      const panel = main.locator("[data-stats-split]")
      const reload = main.getByRole("button", { name: "刷新", exact: true })
      load.resolve()
      if (error.request === 2) {
        await panel.waitFor()
        await reload.click()
      }
      refresh.resolve()
      const alert = main.getByRole("alert").filter({ hasText: "统计加载失败，请刷新重试" })
      await alert.waitFor()
      assert.equal(await panel.count(), 0)
      assert.equal(await main.getByRole("button", { name: /归档已读收件箱/ }).count(), 0)
      assert.equal(requests.length, error.request)
    }
  )
}

// Composite translucent badge fills over the actual card before comparing the text.
function contrast(element: HTMLElement) {
  const ctx = document.createElement("canvas").getContext("2d")!
  const surfaces: string[] = []
  for (let node: HTMLElement | null = element; node; node = node.parentElement)
    surfaces.unshift(getComputedStyle(node).backgroundColor)
  const paint = (color: string) => {
    ctx.fillStyle = color
    ctx.fillRect(0, 0, 1, 1)
  }
  const luminance = () => {
    const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, (byte) => {
      const c = byte / 255
      return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  surfaces.forEach(paint)
  const bg = luminance()
  paint(getComputedStyle(element).color)
  const fg = luminance()
  return (Math.max(bg, fg) + 0.05) / (Math.min(bg, fg) + 0.05)
}

async function distribution(panel: HTMLElement) {
  const rows = Array.from(panel.querySelectorAll<HTMLElement>("[data-folder-row]"))
  return Promise.all(
    rows.map(async (row) => {
      const track = row.querySelector<HTMLElement>('[aria-hidden="true"]')!
      const bar = track.firstElementChild!
      const animations = bar.getAnimations()
      await Promise.all(animations.map((a) => a.finished))
      const label = row.querySelector("span")!
      const values = row.firstElementChild!.lastElementChild!
      const fill = bar.getBoundingClientRect()
      const bounds = track.getBoundingClientRect()
      return {
        name: label.textContent,
        primary: values.firstElementChild!.textContent,
        truncated:
          label.clientWidth > 0 &&
          label.scrollWidth > label.clientWidth &&
          getComputedStyle(label).textOverflow === "ellipsis",
        fits:
          row.scrollWidth <= row.clientWidth + 1 &&
          label.getBoundingClientRect().right < values.getBoundingClientRect().left,
        percent: Math.round((100 * fill.width) / bounds.width),
        aligned:
          fill.height > 0 && fill.height === bounds.height && Math.abs(bounds.left - fill.left) < 1,
        animated: animations.some((a) => Number(a.effect!.getComputedTiming().duration) > 1),
      }
    })
  )
}

for (const narrow of [false, true]) {
  test(
    (narrow ? "dark mobile" : "light desktop") +
      " profile statistics reflow, metric motion and quota refresh",
    {
      skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests",
    },
    async (t) => {
      const { page, load, refresh, requests, folder } = await openStats(t, narrow)
      const main = page.getByRole("main")
      const loading = page.locator("#bm-startup")
      await loading.waitFor()
      await page
        .locator('#root [role="status"]')
        .filter({ hasText: "正在加载统计数据" })
        .waitFor({ state: "attached" })
      assert.equal(await main.isVisible(), false)
      assert.ok((await loading.evaluate(contrast)) >= 4.5)
      const panel = main.locator("[data-stats-split]")
      assert.equal(await panel.count(), 0)
      load.resolve()
      await panel.waitFor()
      assert.equal(await loading.count(), 0)
      const ring = panel.locator("[data-read-state-card]")
      const layout = await panel.evaluate((el: HTMLElement) => {
        const chart = el.firstElementChild!.getBoundingClientRect()
        const card = el.querySelector("[data-read-state-card]")!
        const read = card.getBoundingClientRect()
        const svg = card.querySelector("svg")!.getBoundingClientRect()
        const ratio = card.querySelector("svg + div")!.getBoundingClientRect()
        return {
          scheme: getComputedStyle(document.documentElement).colorScheme,
          aligned: Math.abs(read.right - el.getBoundingClientRect().right) < 1,
          fits: el.scrollWidth <= el.clientWidth + 1 && read.right <= window.innerWidth,
          stacked: chart.bottom < read.top && chart.left === read.left,
          adjacent: chart.right < read.left && chart.top === read.top,
          centered:
            svg.width > 0 &&
            svg.width === svg.height &&
            Math.abs(svg.left + svg.right - ratio.left - ratio.right) < 1 &&
            Math.abs(svg.top + svg.bottom - ratio.top - ratio.bottom) < 1,
          readPercent: parseFloat(
            getComputedStyle(card.querySelector("circle[pathLength]")!).strokeDasharray
          ),
        }
      })
      assert.deepEqual(layout, {
        scheme: narrow ? "dark" : "light",
        aligned: true,
        fits: true,
        stacked: narrow,
        adjacent: !narrow,
        centered: true,
        readPercent: 75,
      })
      await ring.getByText("75%", { exact: true }).waitFor()
      assert.deepEqual(await ring.locator("dd").allTextContents(), ["30", "10"])
      const buttons = panel.getByRole("group", { name: "统计指标" })
      const active = buttons.getByRole("button", { pressed: true })
      assert.equal(await active.innerText(), "邮件数量")
      assert.ok((await active.evaluate(contrast)) >= 4.5)
      const counts: Awaited<ReturnType<typeof distribution>> = await panel.evaluate(distribution)
      assert.deepEqual(
        counts.map(({ name, primary, percent }) => [name, primary, percent]),
        [
          ["收件箱", "30 封", 100],
          [folder, "10 封", 33],
        ]
      )
      assert.equal(counts[1].truncated, !narrow)
      for (const row of counts) assert.ok(row.aligned && row.animated && row.fits)
      await page.emulateMedia({ reducedMotion: "reduce" })
      await active.focus()
      await page.keyboard.press("Tab")
      await page.keyboard.press("Space")
      await buttons.getByRole("button", { name: "存储用量", pressed: true }).waitFor()
      const bytes: Awaited<ReturnType<typeof distribution>> = await panel.evaluate(distribution)
      assert.deepEqual(
        bytes.map(({ name, primary, percent }) => [name, primary, percent]),
        [
          [folder, "4.0 MB", 100],
          ["收件箱", "2.0 MB", 50],
        ]
      )
      for (const row of bytes) assert.ok(row.aligned && !row.animated && row.fits)
      assert.ok((await active.evaluate(contrast)) >= 4.5)

      const quota = panel.locator("[data-read-state-card] + div")
      const normal = quota.getByText("75%", { exact: true })
      assert.ok((await normal.evaluate(contrast)) >= 4.5)
      const bar = quota.locator('div[aria-hidden="true"] > div')
      const usage = (el: HTMLElement) => ({
        color: getComputedStyle(el).backgroundColor,
        percent: Math.round(
          (100 * el.getBoundingClientRect().width) / el.parentElement!.getBoundingClientRect().width
        ),
      })
      const before = await bar.evaluate(usage)
      assert.equal(before.percent, 75)
      await main.getByRole("button", { name: "刷新", exact: true }).click()
      await main.getByRole("button", { name: "刷新中...", disabled: true }).waitFor()
      assert.deepEqual(await bar.evaluate(usage), before)
      refresh.resolve()
      const warning = quota.getByText("120%", { exact: true })
      await warning.waitFor()
      const after = await bar.evaluate(usage)
      assert.equal(after.percent, 100)
      assert.notEqual(after.color, before.color)
      const ratio = await warning.evaluate(contrast)
      t.diagnostic("Over-quota badge contrast: " + ratio.toFixed(2))
      if (!narrow) assert.ok(ratio >= 4.5)
      assert.equal(await active.innerText(), "存储用量")

      await main.getByRole("combobox", { name: "选择邮箱" }).click()
      await page.getByRole("option", { name: "empty@example.test" }).click()
      const label = main.getByText("暂无邮件数据", { exact: true })
      await label.waitFor()
      assert.ok((await label.evaluate(contrast)) >= 4.5)
      assert.equal(await panel.count(), 0)
      assert.equal(await main.getByText("总邮件").count(), 0)
      assert.match(
        await main.locator("[data-stats-empty]").innerText(),
        /存储用量\s+0 B \/ 8\.0 MB/
      )
      assert.ok((await main.locator("[data-stats-empty]").boundingBox()).height < 140)
      assert.ok(
        await label.evaluate((el: HTMLElement) => {
          const icon = el
            .closest("[data-stats-empty]")!
            .querySelector('svg[aria-hidden="true"]')!
            .getBoundingClientRect()
          const text = el.getBoundingClientRect()
          return (
            icon.width > 0 &&
            icon.bottom < text.top &&
            Math.abs(icon.left + icon.right - text.left - text.right) < 1
          )
        })
      )
      assert.deepEqual(requests, ["work", "work", "empty"])
      assert.equal(
        await page.evaluate(() => localStorage.getItem("blue-mail:selected-mailbox")),
        "work"
      )
    }
  )
}
