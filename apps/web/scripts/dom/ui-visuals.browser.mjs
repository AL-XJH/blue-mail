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
