// After a Vite build, run with playwright-core on NODE_PATH and CHROMIUM_PATH
// pointing at a local Chromium binary: node --test src/lib/auth-layout.lane9.test.ts
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test, type TestContext } from "node:test"
import { preview } from "vite"
import type { PublicSettings } from "./api-types"

const settings = {
  siteTitle: "BlueMail".repeat(7),
  inviteRegistrationEnabled: true,
  openRegistration: false,
  linuxDoSSOEnabled: true,
  mailboxDomains: [{ id: "work", name: "long-department-name.example.test" }],
} satisfies Partial<PublicSettings>

async function startAuth(t: TestContext, narrow: boolean) {
  const { chromium } = createRequire(import.meta.url)("playwright-core")
  let fail!: () => void
  const pending = new Promise<void>((resolve) => {
    fail = resolve
  })
  let first = true
  const server = await preview({
    configFile: false,
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "auth-layout",
        configurePreviewServer(server) {
          server.middlewares.use("/api", async (req, res) => {
            res.setHeader("Cache-Control", "no-store")
            res.setHeader("Content-Type", "application/json")
            if (req.url === "/me") return res.writeHead(401).end("{}")
            if (req.url !== "/public/settings") return res.writeHead(404).end("{}")
            if (first) {
              first = false
              await pending
              return res.writeHead(400).end("{}")
            }
            res.end(JSON.stringify(settings))
          })
        },
      },
    ],
  })
  t.after(async () => {
    fail()
    await server.close()
  })
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(async () => browser.close())
  const page = await browser.newPage({
    viewport: { width: narrow ? 320 : 1280, height: 800 },
    reducedMotion: narrow ? "reduce" : "no-preference",
  })
  page.setDefaultTimeout(10000)
  if (narrow) await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
  await page.goto(new URL("register", server.resolvedUrls!.local[0]).href)
  return { page, fail }
}

// The auth card and primary action are solid surfaces. Resolve CSS colors in the
// browser so a palette change is tested against the actual painted background.
function contrast(el: HTMLElement) {
  const ctx = document.createElement("canvas").getContext("2d")!
  const luminance = () => {
    const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, (v) => {
      const channel = v / 255
      return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const paint = (color: string) => {
    ctx.fillStyle = color
    ctx.fillRect(0, 0, 1, 1)
  }
  paint(getComputedStyle(el.closest(".auth-card")!).backgroundColor)
  paint(getComputedStyle(el).backgroundColor)
  const bg = luminance()
  paint(getComputedStyle(el).color)
  const fg = luminance()
  return (Math.max(fg, bg) + 0.05) / (Math.min(fg, bg) + 0.05)
}

async function cardLayout(card: HTMLElement) {
  const animations = card.getAnimations()
  await Promise.all(animations.map((a) => a.finished))
  const rect = card.getBoundingClientRect()
  const style = getComputedStyle(card)
  return {
    scheme: getComputedStyle(document.documentElement).colorScheme,
    overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    centered: Math.abs(rect.left + rect.right - document.documentElement.clientWidth) <= 1,
    width: rect.width,
    rounded: parseFloat(style.borderRadius) > 0,
    elevated: style.boxShadow !== "none",
    motion: animations.some((a) => Number(a.effect!.getComputedTiming().endTime) > 1),
  }
}

for (const narrow of [false, true]) {
  test(
    (narrow ? "dark narrow reduced motion" : "light desktop") +
      " registration recovery and login layout",
    {
      skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests",
    },
    async (t) => {
      const { page, fail } = await startAuth(t, narrow)
      const card = page.locator(".auth-card")
      const loading = page.locator("#bm-startup")
      await loading.waitFor()
      await card.waitFor({ state: "attached" })
      assert.equal(await card.isVisible(), false)
      assert.equal(await loading.locator("img, svg").count(), 0)
      assert.equal(
        await loading.evaluate((el: HTMLElement) => getComputedStyle(el).textAlign),
        "center"
      )
      fail()
      const alert = card.getByRole("alert")
      await alert.waitFor()
      const initial = await card.evaluate(cardLayout)
      assert.equal(initial.scheme, narrow ? "dark" : "light")
      assert.equal(initial.motion, !narrow)
      assert.ok(initial.centered && initial.rounded && initial.elevated)
      assert.equal(initial.overflow, 0)
      assert.equal(await loading.count(), 0)
      assert.equal(await card.locator("form").count(), 0)
      const retry = card.getByRole("button", { name: "重试" })
      const alertContrast = await alert.evaluate(contrast)
      assert.ok((await retry.evaluate(contrast)) >= 4.5)
      await retry.click()
      const domain = card.getByRole("combobox", { name: "邮箱域名" })
      await domain.waitFor()
      assert.equal(await alert.count(), 0)
      assert.deepEqual(await card.evaluate(cardLayout), initial)
      const box = async (selector: string) =>
        card.locator(selector).evaluate((el: HTMLElement) => {
          const { left, right, top, bottom, height } = el.getBoundingClientRect()
          return { left, right, top, bottom, height }
        })
      const local = await box("#localPart")
      const select = await box("select")
      const invite = await box("#inviteCode")
      assert.equal(local.left, invite.left)
      assert.ok(Math.abs(select.right - invite.right) < 0.1, "aligned within a subpixel")
      assert.ok(local.height >= 44 && select.height === local.height)
      if (narrow) {
        assert.ok(select.top > local.bottom)
        assert.equal(select.left, local.left)
        assert.equal(local.right, select.right)
      } else {
        assert.equal(local.top, select.top)
        assert.ok(select.left > local.right)
      }
      const hint = card.locator('[aria-live="polite"]')
      assert.ok((await hint.evaluate(contrast)) >= 4.5)
      const submit = card.getByRole("button", { name: "注册", exact: true })
      assert.ok((await submit.evaluate(contrast)) >= 4.5)
      const prefix = card.getByRole("textbox", { name: "邮箱地址" })
      await prefix.fill("a".repeat(65))
      const error = card.getByText("邮箱前缀最多 64 个字符", { exact: true })
      await error.waitFor()
      assert.equal(await prefix.getAttribute("aria-describedby"), await error.getAttribute("id"))
      assert.equal(await prefix.getAttribute("aria-invalid"), "true")
      const errorContrast = await error.evaluate(contrast)
      t.diagnostic(
        "Settings alert / prefix warning contrast: " +
          alertContrast.toFixed(2) +
          " / " +
          errorContrast.toFixed(2)
      )
      const errorBox = await box("#localPart-limit")
      assert.ok(errorBox.top > select.bottom && errorBox.bottom < (await box("#displayName")).top)
      assert.equal((await card.evaluate(cardLayout)).overflow, 0)
      await prefix.fill("reader")
      await error.waitFor({ state: "hidden" })
      assert.deepEqual(await box("#inviteCode"), invite)

      await page.getByRole("link", { name: "返回登录" }).click()
      await card.getByRole("heading", { name: "账号登录" }).waitFor()
      await card.getByRole("button", { name: "使用 Linux.do 登录" }).waitFor()
      assert.deepEqual(await card.evaluate(cardLayout), initial)
      const email = await box("#email")
      const password = await box("#password")
      const eye = await box("button[aria-pressed]")
      assert.equal(email.left, password.left)
      assert.equal(email.right, password.right)
      assert.equal(password.height, email.height)
      assert.ok(eye.right <= password.right && eye.height >= 24)
      assert.ok(Math.abs(eye.top + eye.bottom - password.top - password.bottom) <= 1)
      const padding = await card
        .locator("#password")
        .evaluate((el: HTMLElement) => parseFloat(getComputedStyle(el).paddingRight))
      assert.ok(password.right - padding <= eye.left, "text must clear the visibility button")
      const show = card.getByRole("button", { name: "显示密码" })
      const shadow = (el: HTMLElement) => getComputedStyle(el).boxShadow
      const resting = await show.evaluate(shadow)
      await card.locator("#password").focus()
      await page.keyboard.press("Tab")
      assert.ok(await show.evaluate((el: HTMLElement) => el.matches(":focus-visible")))
      await show.evaluate(async (el: HTMLElement) => {
        await Promise.all(el.getAnimations().map((animation) => animation.finished))
      })
      assert.notEqual(await show.evaluate(shadow), resting, "keyboard focus needs a visible ring")
      await page.keyboard.press("Space")
      await card.getByRole("button", { name: "隐藏密码", pressed: true }).waitFor()
      assert.deepEqual(await box("#password"), password)
      assert.deepEqual(await box("button[aria-pressed]"), eye)
    }
  )
}
