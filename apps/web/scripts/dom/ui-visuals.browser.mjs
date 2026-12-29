// Run with playwright-core on NODE_PATH and CHROMIUM_PATH set.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { createServer } from "vite"

const { chromium } = createRequire(import.meta.url)("playwright-core")

async function visualFixture(t, source) {
  const server = await createServer({
    server: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "ui-visual-fixture",
        configureServer({ middlewares, transformIndexHtml }) {
          middlewares.use("/__ui-visuals", async (_request, response) => {
            response.setHeader("Content-Type", "text/html; charset=utf-8")
            response.end(
              await transformIndexHtml(
                "/__ui-visuals/index.html",
                [
                  '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">',
                  '<div id="root"></div><script type="module">',
                  'import { createElement as h } from "react"',
                  'import { createRoot } from "react-dom/client"',
                  'import "/src/index.css"',
                  source,
                  "</script>",
                ].join("\n")
              )
            )
          })
        },
      },
    ],
  })
  t.after(() => server.close())
  await server.listen()
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  return async (options = {}) => {
    const page = await browser.newPage({ reducedMotion: "reduce", ...options })
    page.setDefaultTimeout(8000)
    await page.goto(new URL("/__ui-visuals", server.resolvedUrls.local[0]).href)
    return page
  }
}

test("default dialogs leave room for the close control and wrap long titles", async (t) => {
  const open = await visualFixture(
    t,
    `
    import { Dialog, DialogContent, DialogHeader, DialogTitle } from "/src/components/ui/dialog.tsx"
    document.documentElement.classList.toggle("dark", matchMedia("(prefers-color-scheme: dark)").matches)
    createRoot(document.getElementById("root")).render(h(Dialog, { defaultOpen: true },
      h(DialogContent, { "aria-describedby": undefined },
        h(DialogHeader, null, h(DialogTitle, null, "Details for " + "LongFilename".repeat(8) + ".eml")),
        h("p", null, "Message details")
      )
    ))
  `
  )
  for (const [width, colorScheme] of [
    [320, "light"],
    [390, "dark"],
    [1024, "dark"],
  ]) {
    const page = await open({ viewport: { width, height: 640 }, colorScheme })
    const dialog = page.getByRole("dialog")
    const heading = dialog.getByRole("heading")
    const close = dialog.getByRole("button")
    await heading.waitFor()
    const bounds = await dialog.boundingBox()
    assert.ok(bounds.x >= 16 && bounds.x + bounds.width <= width - 16, "side gutters at " + width)
    const closeBounds = await close.boundingBox()
    const lines = await heading.evaluate((element) => {
      const text = document.createRange()
      text.selectNodeContents(element)
      return Array.from(text.getClientRects(), ({ x, y, width, height }) => ({
        x,
        y,
        width,
        height,
      }))
    })
    assert.ok(lines.length > 1, "wrapped heading at " + width)
    for (const line of lines) {
      assert.ok(line.x >= bounds.x && line.x + line.width <= bounds.x + bounds.width)
      if (line.y < closeBounds.y + closeBounds.height && closeBounds.y < line.y + line.height) {
        assert.ok(line.x + line.width <= closeBounds.x - 4, "clearance at " + width)
      }
    }
    await close.click()
    await dialog.waitFor({ state: "hidden" })
    await page.close()
  }
})

test("long notices scroll within the viewport and keep close separate from opening mail", async (t) => {
  const open = await visualFixture(
    t,
    `
    import { Toaster } from "/src/components/ui/toaster.tsx"
    import { toast } from "/src/hooks/use-toast.ts"
    document.documentElement.classList.toggle("dark", matchMedia("(prefers-color-scheme: dark)").matches)
    createRoot(document.getElementById("root")).render(h(Toaster))
    window.notify = () => toast({
      title: "Delivery report",
      description: "LongUnbrokenDetail".repeat(80) + "end",
      duration: Infinity,
      variant: "destructive",
      onClick() { document.title = "Opened" }
    })
  `
  )
  for (const offline of [false, true]) {
    const page = await open({
      viewport: { width: 320, height: 400 },
      hasTouch: true,
      colorScheme: offline ? "dark" : "light",
    })
    if (offline) await page.route("**/ui/toast.tsx*", (route) => route.abort())
    await page.waitForFunction(() => Boolean(window.notify))
    await page.evaluate(() => { window.notify() })
    const card = page.locator("li").filter({ hasText: "Delivery report" })
    const close = card.getByRole("button", { name: "关闭" })
    await close.waitFor()
    assert.equal(await card.evaluate((node) => node.parentElement.tagName), offline ? "UL" : "OL")
    const title = card.getByText("Delivery report", { exact: true })
    const message = title.locator("..")
    const box = await card.boundingBox()
    const initial = await close.boundingBox()
    assert.ok(box.y >= 0 && box.y + box.height <= 400)
    assert.ok((await title.boundingBox()).y > box.y)
    assert.ok(await message.evaluate((node) =>
      node.scrollWidth <= node.clientWidth && node.scrollHeight > node.clientHeight
    ))
    const { x, y, height } = await message.boundingBox()
    const session = await page.context().newCDPSession(page)
    for (const [type, offset] of [["touchStart", 0], ["touchMove", 50], ["touchMove", 100], ["touchEnd", 100]]) {
      const touchPoints = type === "touchEnd" ? [] : [{ x: x + 10, y: y + height - 10 - offset }]
      await session.send("Input.dispatchTouchEvent", { type, touchPoints })
    }
    await page.waitForFunction((node) => node.scrollTop > 0, await message.elementHandle())
    await message.evaluate((node) => { node.scrollTop = node.scrollHeight })
    assert.ok(await message.evaluate((node) =>
      node.lastElementChild.getBoundingClientRect().bottom <= node.getBoundingClientRect().bottom + 1
    ))
    assert.deepEqual(await close.boundingBox(), initial)
    await close.press("Enter")
    await card.waitFor({ state: "hidden" })
    assert.notEqual(await page.title(), "Opened")
    await page.close()
  }
})

test("directory search commits only once even if a second key arrives during dialog exit", async (t) => {
  const open = await visualFixture(t,
    `
    import { useState } from "react"
    import { DirectorySelect } from "/src/components/ui/directory-select.tsx"
    const items = Array.from({ length: 120 }, (_, i) => ({ id: "box-" + i }))
    window.edits = []
    function Form() {
      const [value, setValue] = useState("box-0")
      return h("form", { onChange: (e) => window.edits.push(e.target.value) },
        h(DirectorySelect, { items, value, itemLabel: (item) => item.id, onValueChange: setValue }))
    }
    createRoot(document.getElementById("root")).render(h(Form))
    `
  )
  const page = await open({ reducedMotion: "no-preference" })
  await page.addStyleTag({ content: '[role="dialog"][data-state="closed"] { animation-duration: 4s !important }' })
  await page.getByRole("button", { name: "搜索选项" }).click()
  const input = page.getByRole("searchbox")
  await input.fill("box-11")
  await input.press("ArrowDown")
  await page.keyboard.press("Enter")
  const closing = page.locator('[role="dialog"][data-state="closed"]')
  await closing.waitFor({ state: "attached" })
  await page.keyboard.press("ArrowDown")
  await page.keyboard.press("Enter")
  await closing.evaluate((node) => node.getAnimations().forEach((animation) => animation.finish()))
  await closing.waitFor({ state: "detached" })
  assert.deepEqual(await page.evaluate(() => window.edits), ["box-11"])
  assert.equal(await page.getByRole("combobox").textContent(), "box-11")
})
