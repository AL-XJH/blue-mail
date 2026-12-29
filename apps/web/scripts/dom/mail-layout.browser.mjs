// Run with playwright-core on NODE_PATH and CHROMIUM_PATH set to Chromium.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { createServer } from "vite"
const { chromium } = createRequire(import.meta.url)("playwright-core")

async function openReader(t) {
  const fixture = `<!doctype html><div id="reader"></div><script type="module">
    import { createElement as h } from "react"
    import { createRoot } from "react-dom/client"
    import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
    import { MailHtmlFrame } from "/src/components/mail-html-frame.tsx"
    const client = new QueryClient()
    client.setQueryData(["me"], { user: { id: "demo" } })
    const root = createRoot(document.getElementById("reader"))
    window.showMessage = (bodyHtml, cidImages) => root.render(h(QueryClientProvider, { client },
      h(MailHtmlFrame, { bodyHtml, cidImages, className: "reader" })))
  </script>`
  const server = await createServer({
    server: { hmr: false, host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "reader-fixture",
        configureServer({ middlewares, transformIndexHtml }) {
          middlewares.use("/reader-test", async (_, response) => {
            response.setHeader("Content-Type", "text/html")
            response.end(await transformIndexHtml("/reader-test/index.html", fixture))
          })
        },
      },
    ],
  })
  await server.listen()
  t.after(() => server.close())
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  const page = await browser.newPage()
  await page.goto(new URL("/reader-test", server.resolvedUrls.local[0]).href)
  return page
}

test("reader fits newsletter minimum widths, unbroken links and separators without flattening buttons", async (t) => {
  const page = await openReader(t)
  await page.evaluate(() => {
    const image =
      "data:image/svg+xml," +
      encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="680" height="170"></svg>')
    const url = "https://example.test/" + "x".repeat(220)
    window.showMessage(`<style>
      .cta { min-width: 144px }
      @media (max-width: 720px) { .shell { min-width: 640px !important } }
    </style>
    <table class="shell" width="100%" cellspacing="0" cellpadding="0"><tr><td>
      <table class="inner" width="100%" style="min-width:640px!important" cellspacing="0" cellpadding="0"><tr><td>
        <img class="banner" style="display:block;width:100%;min-width:640px;height:170px!important" src="${image}">
        <img class="divider" width="100%" height="1" src="${image}">
      </td></tr></table>
    </td></tr></table>
    <table class="links"><tr><td nowrap><span style="white-space:nowrap">${url}</span></td></tr></table>
    <table class="cta"><tr><td nowrap>View order</td></tr></table>
    <pre>line 1\n  ${url}</pre>`)
  })
  const frame = page.locator("iframe")
  await page.frameLocator("iframe").locator(".cta").waitFor()
  const measurements = await frame.evaluate(async (frame) => {
    const doc = frame.contentDocument
    await Promise.all(Array.from(doc.images, (image) => image.decode()))
    const node = (selector) => doc.querySelector(selector)
    return [320, 480, 900, 280].map((width) => {
      frame.width = String(width)
      const banner = node(".banner").getBoundingClientRect()
      return {
        width,
        scroll: doc.documentElement.scrollWidth,
        tables: [".shell", ".inner", ".links"].map((selector) => node(selector).offsetWidth),
        ratio: banner.width / banner.height,
        divider: node(".divider").offsetHeight,
        button: node(".cta").offsetWidth,
        nowrap: frame.contentWindow.getComputedStyle(node(".cta td")).whiteSpace,
        pre: node("pre").innerText,
        link: node(".links a").textContent,
      }
    })
  })
  for (const item of measurements) {
    const { pre, link, ...sizes } = item
    assert.equal(item.scroll, item.width, JSON.stringify(sizes))
    assert.ok(item.tables.every((width) => width <= item.width))
    assert.ok(Math.abs(item.ratio - 4) < 0.02)
    assert.equal(item.divider, 1)
    assert.equal(item.button, 144)
    assert.equal(item.nowrap, "nowrap")
    assert.equal(pre, "line 1\n  " + link)
  }
})

test("the reader caps oversized gutters while preserving responsive and RTL padding", async (t) => {
  const page = await openReader(t)
  await page.addStyleTag({ content: ".reader { width: 900px; border: 0 }" })
  await page.evaluate(() => {
    window.showMessage(
      `<style>
        .letter { padding: 36px 100px }
        @media (max-width: 640px) {
          table .letter { padding: 20px 14px }
          table .offer { padding: 16px 145px }
        }
        @media (max-width: 360px) { table .letter { padding-inline: 10px 18px } }
        .rtl { padding: 6px 9px; padding-inline-start: 64px !important }
        .cascade { padding-inline-start: 70px; padding-right: 11px }
      </style>
      <table width="100%" cellspacing="0" cellpadding="0"><tr><td class="letter">Responsive newsletter text</td></tr>
      <tr><td class="offer">Offer terms must stay readable on mobile</td></tr>
      <tr><td class="rtl" dir="rtl">مرحبا بالعالم</td></tr>
      <tr><td class="cascade" dir="rtl">الرسالة</td></tr>
      <tr><td class="inline" style="padding: 30px 80px 30px 12px !important">Inline newsletter text</td></tr></table>`
    )
  })
  await page.frameLocator("iframe").locator(".offer").waitFor()
  const sizes = await page.locator("iframe").evaluate(async (frame) => {
    const doc = frame.contentDocument
    const rows = Array.from(doc.querySelectorAll("td"))
    const sizes = []
    for (const width of [900, 320, 480, 900]) {
      frame.style.width = width + "px"
      await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
      sizes.push({
        width,
        scroll: doc.documentElement.scrollWidth,
        padding: rows.map((row) => {
          const { paddingTop, paddingLeft, paddingRight } =
            frame.contentWindow.getComputedStyle(row)
          return [paddingTop, paddingLeft, paddingRight].map(parseFloat)
        }),
      })
    }
    return sizes
  })
  assert.deepEqual(sizes, [
    {
      width: 900,
      scroll: 900,
      padding: [
        [36, 100, 100],
        [0, 0, 0],
        [6, 9, 64],
        [0, 0, 11],
        [30, 12, 80],
      ],
    },
    {
      width: 320,
      scroll: 320,
      padding: [
        [20, 10, 18],
        [16, 24, 24],
        [6, 9, 24],
        [0, 0, 11],
        [30, 12, 24],
      ],
    },
    {
      width: 480,
      scroll: 480,
      padding: [
        [20, 14, 14],
        [16, 24, 24],
        [6, 9, 24],
        [0, 0, 11],
        [30, 12, 24],
      ],
    },
    {
      width: 900,
      scroll: 900,
      padding: [
        [36, 100, 100],
        [0, 0, 0],
        [6, 9, 64],
        [0, 0, 11],
        [30, 12, 80],
      ],
    },
  ])
})

test("class-sized and height-only banners keep their ratio across reader resizes and quote toggles", async (t) => {
  const page = await openReader(t)
  await page.addStyleTag({ content: ".reader { width: 900px; border: 0 }" })
  await page.evaluate(() => {
    const banner =
      "data:image/svg+xml," +
      encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="1360" height="340"></svg>')
    window.showMessage(
      `<style>
        img { display: block }
        .hero { width: 680px; height: 170px !important }
        @media (max-width: 440px) { .hero.small { width: 400px; height: 100px !important } }
        .signature { width: 120px; height: 48px }
        .logo { width: 200px; height: 80px }
        .crop { width: 260px; height: 120px; object-fit: cover }
        .line { width: 100%; height: 1px }
      </style>
      <table width="100%"><tr><td>
        <a href="https://example.test/"><img class="hero" src="cid:wide"></a>
        <img height="170" src="cid:wide">
        <img style="height:170px!important" src="cid:wide">
        <img class="hero small" src="cid:wide">
        <img class="hero" style="max-height:170px" src="cid:wide">
        <img height="170" src="cid:compact">
        <details><summary>History</summary><img class="hero" src="cid:wide"></details>
        <img class="signature" src="cid:wide">
        <img class="logo" src="cid:wide">
        <img class="crop" src="cid:wide">
        <img class="line" src="cid:wide">
      </td></tr></table>`,
      {
        wide: banner,
        compact:
          "data:image/svg+xml," +
          encodeURIComponent(
            '<svg xmlns="http://www.w3.org/2000/svg" width="200" height="50"></svg>'
          ),
      }
    )
  })
  await page.frameLocator("iframe").locator(".signature").waitFor()
  const sizes = await page.locator("iframe").evaluate(async (frame) => {
    const doc = frame.contentDocument
    await Promise.all(Array.from(doc.images, (img) => img.decode()))
    const sizes = []
    for (const width of [900, 320, 280, 420, 480, 900]) {
      frame.style.width = width + "px"
      if (width === 320) doc.querySelector("details").open = true
      await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
      const images = Array.from(doc.images, (img) => {
        if (img.closest("details:not([open])")) return null
        const { width, height } = img.getBoundingClientRect()
        return [width, height]
      })
      sizes.push({ width, scroll: doc.documentElement.scrollWidth, images })
    }
    return sizes
  })
  for (const [index, { width, scroll, images }] of sizes.entries()) {
    const available = width - 6 // default table spacing and cell padding
    const banner = Math.min(available, 680)
    const small = width <= 440 ? Math.min(available, 400) : banner
    assert.equal(scroll, width)
    assert.deepEqual(images, [
      [banner, banner / 4],
      [banner, banner / 4],
      [banner, banner / 4],
      [small, small / 4],
      [banner, banner / 4],
      [banner, banner / 4],
      index === 0 ? null : [banner, banner / 4],
      [120, 48],
      [200, 80],
      [260, 120],
      [available, 1],
    ])
  }
})

test("blocked images stay local and a late banner load resizes the sandbox", async (t) => {
  const page = await openReader(t)
  await page.addStyleTag({ content: ".reader { width: 320px; border: 0 }" })
  let requests = 0
  await page.route("https://example.invalid/banner", (route) => {
    requests++
    return route.fulfill({
      contentType: "image/svg+xml",
      body: '<svg xmlns="http://www.w3.org/2000/svg" width="680" height="170"></svg>',
    })
  })
  await page.evaluate(() => {
    window.showMessage(`<style>.hero { display:block; width:680px; height:170px }</style>
      <div style="height:200px"></div>
      <img class="hero" src="https://example.invalid/banner"><img class="hero">`)
  })
  const frame = page.locator("iframe")
  const hero = page.frameLocator("iframe").locator(".hero").first()
  await hero.waitFor()
  assert.equal(await hero.getAttribute("src"), null)
  assert.equal(requests, 0)
  await page.getByRole("button").click()
  await page.waitForFunction(() => {
    const image = document.querySelector("iframe").contentDocument.images[0]
    return image?.naturalWidth === 680 && image.height === 80
  })
  assert.equal(requests, 1)
  // A lazy image may decode after the frame load, without changing its CSS box.
  await frame.evaluate(async (frame) => {
    const image = frame.contentDocument.images[1]
    image.src =
      "data:image/svg+xml," +
      encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="640" height="240"></svg>')
    await image.decode()
  })
  await page.waitForFunction(() => {
    const frame = document.querySelector("iframe")
    return frame.contentDocument.images[1].height === 120 && frame.offsetHeight === 400
  })
  assert.equal(requests, 1)
})

test("sandbox preserves newsletter geometry, RTL quotes and small signatures at reader widths", async (t) => {
  const server = await createServer({ server: { hmr: false, host: "127.0.0.1", port: 0 } })
  await server.listen()
  t.after(() => server.close())
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  const page = await browser.newPage()
  await page.route("**/frame-test", (route) =>
    route.fulfill({ contentType: "text/html", body: "<!doctype html><body></body>" })
  )
  await page.goto(new URL("/frame-test", server.resolvedUrls.local[0]).href)
  const result = await page.evaluate(async () => {
    const { buildMailFrameSrcDoc } = await import("/src/components/mail-frame-document.ts")
    const image =
      "data:image/svg+xml," +
      encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="680" height="170"></svg>')
    const html =
      '<style>.head{font-size:18px}</style><div style="width:680px;min-width:680px"><table bgcolor="#ffeedd" style="width:680px" cellspacing="0"><tr><td style="padding:8px"><table width="660"><tr><td><img width="680" height="170" style="width:680px;height:170px" src="' +
      image +
      '"><p class="head">日本語 · 简体 · café</p><a href="https://example.test/">https://example.test/' +
      "x".repeat(240) +
      '</a></td></tr></table></td></tr></table></div><blockquote dir="rtl">مرحبا بالعالم</blockquote><table width="136"><tr><td style="white-space:nowrap">Team Blue</td></tr></table>'
    const frame = document.createElement("iframe")
    frame.sandbox = "allow-same-origin"
    frame.srcdoc = buildMailFrameSrcDoc(html, "")
    await new Promise((resolve) => {
      frame.onload = resolve
      document.body.append(frame)
    })
    const doc = frame.contentDocument
    const style = (selector) => frame.contentWindow.getComputedStyle(doc.querySelector(selector))
    return [320, 480, 900].map((width) => {
      frame.width = String(width)
      const { width: w, height: h } = doc.querySelector("img").getBoundingClientRect()
      return {
        width,
        scrollWidth: doc.documentElement.scrollWidth,
        ratio: w / h,
        signature: doc.querySelector("body>table").offsetWidth,
        nowrap: style("body>table td").whiteSpace,
        header: style(".head").fontSize,
        background: style("table").backgroundColor,
        border: style("blockquote").borderRightWidth,
        outer: doc.querySelector("table").offsetWidth,
      }
    })
  })
  for (const item of result) {
    assert.equal(item.scrollWidth, item.width, JSON.stringify(result))
    assert.ok(Math.abs(item.ratio - 4) < 0.02, JSON.stringify(item))
    assert.equal(item.signature, 136)
    assert.equal(item.nowrap, "nowrap")
    assert.equal(item.header, "18px")
    assert.equal(item.background, "rgb(255, 238, 221)")
    assert.equal(item.border, "3px")
    assert.equal(item.outer, Math.min(680, item.width))
  }
})
