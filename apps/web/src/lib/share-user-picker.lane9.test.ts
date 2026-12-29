// Run against a web build with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { ShareUser } from "./api-types"

const box = { id: "work", address: "work@example.test", access: "owner", status: "active" }
const users: ShareUser[] = Array.from({ length: 9 }, (_, index) => ({
  id: "team-" + index,
  displayName: "Operations".repeat(7) + index,
  email: "operations".repeat(5) + index + "@regional.example.test",
}))
const responses = new Map<string, unknown>([
  [
    "/me",
    {
      user: {
        id: "owner",
        email: "owner@example.test",
        displayName: "Owner",
        role: "user",
        permissions: ["mail.access", "mail.messages.read"],
      },
      preferences: {},
    },
  ],
  ["/public/settings", { siteTitle: "Blue Mail" }],
  ["/mail/mailboxes?owned=1", { items: [box] }],
  ["/me/mailbox-shares", { items: [] }],
  ["/me/notifications", { items: [], unreadCount: 0 }],
])

// Let the browser composite the computed text and ancestor colors, including hover fills.
function contrast(element: HTMLElement) {
  const ctx = document.createElement("canvas").getContext("2d")!
  const layers: string[] = []
  for (let el: HTMLElement | null = element; el; el = el.parentElement)
    layers.unshift(getComputedStyle(el).backgroundColor)
  const fill = (color: string) => {
    ctx.fillStyle = color
    ctx.fillRect(0, 0, 1, 1)
  }
  const luminance = () => {
    const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, (byte) => {
      const v = byte / 255
      return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  fill("white")
  layers.forEach(fill)
  const bg = luminance()
  fill(getComputedStyle(element).color)
  const fg = luminance()
  return (Math.max(bg, fg) + 0.05) / (Math.min(bg, fg) + 0.05)
}

async function layout(element: HTMLElement) {
  await Promise.all(element.getAnimations().map((animation) => animation.finished))
  const style = getComputedStyle(element)
  const { left, top, right, bottom, height } = element.getBoundingClientRect()
  return {
    left,
    top,
    right,
    bottom,
    height,
    size: parseFloat(style.fontSize),
    duration:
      parseFloat(style.animationDuration) * (style.animationDuration.endsWith("ms") ? 1 : 1000),
    scheme: style.colorScheme,
    radius: parseFloat(style.borderRadius),
    shadow: style.boxShadow,
    overflow: element.scrollWidth - element.clientWidth,
    scrollable: element.scrollHeight > element.clientHeight,
    ellipsis: style.textOverflow === "ellipsis" && style.overflowX === "hidden",
  }
}

for (const [theme, width, reducedMotion] of [
  ["light", 375, "no-preference"],
  ["dark", 1280, "reduce"],
] as const) {
  test(
    theme + " share search keeps its popup anchored, readable and keyboard accessible after retry",
    {
      skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests",
    },
    async (t) => {
      const { chromium } = createRequire(import.meta.url)("playwright-core")
      const queries: string[] = []
      let release!: () => void
      const pending = new Promise<void>((resolve) => (release = resolve))
      const server = await preview({
        configFile: false,
        preview: { host: "127.0.0.1", port: 0 },
        plugins: [
          {
            name: "share-user-search",
            configurePreviewServer(server) {
              server.middlewares.use("/api", async (req, res) => {
                const url = new URL(req.url!, "http://localhost")
                const reply = (data: unknown, status = 200) =>
                  res
                    .writeHead(status, {
                      "Content-Type": "application/json",
                      "Cache-Control": "no-store",
                    })
                    .end(JSON.stringify(data))
                if (req.method !== "GET") return reply({}, 405)
                if (url.pathname === "/me/share-users") {
                  const q = url.searchParams.get("q") || ""
                  queries.push(q)
                  if (q === "nobody") {
                    await pending
                    return reply({ items: [] })
                  }
                  if (queries.length === 2) return reply({ error: "lookup failed" }, 400)
                  return reply({ items: users })
                }
                const item = responses.get(req.url!)
                return reply(item || {}, item ? 200 : 404)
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
      const page = await browser.newPage({ viewport: { width, height: 850 }, reducedMotion })
      page.setDefaultTimeout(8000)
      await page.addInitScript(
        (scheme: string) => localStorage.setItem("blue-mail:theme", scheme),
        theme
      )
      await page.goto(new URL("profile?tab=sharing", server.resolvedUrls!.local[0]).href)
      await page.getByRole("combobox").filter({ hasText: box.address }).waitFor()
      const field = page.getByPlaceholder("搜索用户名或邮箱")
      const create = page.getByRole("button", { name: "创建共享", exact: true })
      const loading = page.getByText("搜索中...", { exact: true })
      const empty = page.getByText("未找到可共享用户", { exact: true })
      const alert = page.getByRole("alert").filter({ hasText: "搜索用户失败" })
      const choice = (user: ShareUser) => page.getByRole("button").filter({ hasText: user.email })
      await field.fill("nobody")
      await loading.waitFor()
      assert.equal(await empty.count(), 0)
      assert.ok(await create.isDisabled())
      const input = await field.evaluate(layout)
      const menu = await loading.locator("..").evaluate(layout)
      assert.equal(menu.scheme, theme)
      assert.ok(menu.left >= 0 && menu.right <= width && menu.top >= input.bottom)
      assert.ok(Math.abs(input.left - menu.left) <= 1 && Math.abs(input.right - menu.right) <= 1)
      assert.ok(menu.radius > 0 && menu.shadow !== "none")
      if (reducedMotion === "reduce") assert.ok(menu.duration <= 1)
      else assert.ok(menu.duration > 1 && menu.duration <= 300)
      assert.ok((await loading.evaluate(contrast)) >= 4.5)
      release()
      await empty.waitFor()
      assert.equal(await loading.count(), 0)
      assert.ok((await empty.evaluate(contrast)) >= 4.5)
      await field.fill("operations")
      const retry = alert.getByRole("button", { name: "重试" })
      await retry.waitFor()
      assert.equal(await empty.count(), 0)
      assert.ok(await create.isDisabled())
      await alert.locator("..").evaluate(layout)
      assert.ok((await retry.evaluate(contrast)) >= 4.5)
      await retry.click()
      const first = choice(users[0])
      await first.waitFor()
      assert.equal(await alert.count(), 0)
      const popup = first.locator("..")
      const list = await popup.evaluate(layout)
      assert.equal(list.overflow, 0)
      assert.ok(
        list.scrollable &&
          list.top === menu.top &&
          list.left === menu.left &&
          list.right === menu.right
      )
      const name = first.getByText(users[0].displayName, { exact: true })
      const email = first.getByText(users[0].email, { exact: true })
      const avatar = first.getByText("O", { exact: true })
      const [primary, detail, icon] = await Promise.all(
        [name, email, avatar].map((el) => el.evaluate(layout))
      )
      assert.ok(
        icon.right < primary.left && primary.left === detail.left && primary.bottom <= detail.top
      )
      assert.ok(icon.height === icon.right - icon.left && icon.radius > 0)
      assert.ok(
        primary.size > detail.size && primary.right <= list.right && detail.right <= list.right
      )
      for (const text of [primary, detail])
        assert.ok(text.overflow > 0 && text.ellipsis, JSON.stringify(text))
      await first.hover()
      await first.evaluate(layout)
      for (const text of [name, email, avatar]) {
        const ratio = await text.evaluate(contrast)
        assert.ok(ratio >= 4.5, "hover contrast " + ratio.toFixed(2))
      }
      await field.focus()
      for (const user of users) {
        await page.keyboard.press("Tab")
        assert.ok(
          await choice(user).evaluate((node: HTMLElement) => node.matches(":focus-visible"))
        )
      }
      const last = users[users.length - 1]
      const target = await choice(last).evaluate(layout)
      const scrolled = await popup.evaluate(layout)
      assert.ok(target.top >= scrolled.top && target.bottom <= scrolled.bottom)
      assert.ok(
        await choice(last).evaluate((node: HTMLElement) => {
          const { x, y, width, height } = node.getBoundingClientRect()
          return node.contains(document.elementFromPoint(x + width / 2, y + height / 2))
        }),
        "the last result must be above the controls underneath the popup"
      )
      await page.keyboard.press("Enter")
      await first.waitFor({ state: "hidden" })
      assert.equal(await field.inputValue(), last.email)
      assert.ok(await create.isEnabled())
      await field.fill("")
      assert.ok(await create.isDisabled())
      assert.deepEqual(queries, ["nobody", "operations", "operations"])
    }
  )
}
