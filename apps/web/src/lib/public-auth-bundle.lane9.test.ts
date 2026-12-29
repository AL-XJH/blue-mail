// After pnpm exec vite build --manifest, run with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { existsSync, readFileSync } from "node:fs"
import { createRequire } from "node:module"
import { resolve } from "node:path"
import { test } from "node:test"
import { gzipSync } from "node:zlib"
import { preview, type Manifest } from "vite"

const outDir = resolve(process.env.TEST_WEB_DIST || "dist")
const manifestPath = resolve(outDir, ".vite/manifest.json")

test(
  "public auth routes keep the shared shell small and load the other form only on navigation",
  {
    skip:
      (!process.env.CHROMIUM_PATH && "needs Chromium and playwright-core") ||
      (!existsSync(manifestPath) && "run pnpm exec vite build --manifest first"),
  },
  async (t) => {
    const manifest: Manifest = JSON.parse(readFileSync(manifestPath, "utf8"))
    const asset = (key: string) => {
      assert.ok(manifest[key], "missing Vite chunk " + key)
      return "/" + manifest[key].file
    }
    const routeAsset = (route: string) => asset("src/pages/" + route + ".tsx")
    const privateRouteAssets = [
      asset("src/components/auth-router-layout.tsx"),
      ...["mail", "admin", "profile", "miniapp"].map(routeAsset),
    ]
    const title = "Public auth build probe"
    const server = await preview({
      configFile: false,
      build: { outDir },
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "public-auth-build-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", (req, res) => {
              res.setHeader("Content-Type", "application/json")
              if (req.url === "/public/settings") {
                res.end(JSON.stringify({ siteTitle: title, openRegistration: true }))
              } else if (req.url === "/me") {
                res.writeHead(401).end(JSON.stringify({ error: "unauthorized" }))
              } else {
                res.writeHead(404).end("{}")
              }
            })
          },
        },
      ],
    })
    t.after(() => server.close())
    const origin = new URL(server.resolvedUrls!.local[0]).origin
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())

    // Independent browser contexts ensure each direct entry starts cold.
    for (const [first, second] of [
      ["login", "register"],
      ["register", "login"],
    ]) {
      const page = await browser.newPage()
      page.setDefaultTimeout(5000)
      const assets = new Map<string, Promise<number>>()
      page.on("response", (response: { url(): string; ok(): boolean; body(): Promise<Buffer> }) => {
        const url = new URL(response.url())
        const path = url.pathname
        if (url.origin !== origin || !/.(js|css)$/.test(path) || assets.has(path)) return
        assets.set(
          path,
          response
            .body()
            .then((body) =>
              response.ok() && body.length ? gzipSync(body, { level: 9 }).length : 0
            )
        )
      })
      const ready = (route: string) =>
        page
          .locator(
            route === "login"
              ? 'input[autocomplete="current-password"]'
              : 'input[name="confirmPassword"]'
          )
          .waitFor({ state: "visible" })
      const measured = new Set<string>()
      async function check(name: string, maxBytes: number, maxFiles: number) {
        const added = [...assets].filter(([path]) => !measured.has(path))
        const sizes = await Promise.all(added.map(([, size]) => size))
        const bytes = sizes.reduce((sum, size) => sum + size, 0)
        t.diagnostic(name + " added " + added.length + " JS/CSS files, " + bytes + " gzip bytes")
        assert.ok(
          sizes.every((size) => size > 0),
          "failed to load an expected JS/CSS response"
        )
        assert.ok(bytes <= maxBytes, name + " exceeded gzip budget of " + maxBytes)
        assert.ok(added.length <= maxFiles, name + " exceeded asset count budget of " + maxFiles)
        added.forEach(([path]) => measured.add(path))
        for (const path of privateRouteAssets) {
          assert.ok(!assets.has(path), name + " loaded an authenticated route asset " + path)
        }
      }

      await page.goto(origin + "/" + first)
      await ready(first)
      await page.waitForFunction(
        (expected: string) => document.title === expected,
        (first === "login" ? "登录" : "注册") + " · " + title
      )
      assert.ok(assets.has(routeAsset(first)))
      assert.ok(!assets.has(routeAsset(second)), first + " eagerly loaded " + second)
      await check("cold " + first, 190_000, 29)

      await page.locator('a[href="/' + second + '"]').click()
      await ready(second)
      assert.ok(assets.has(routeAsset(second)))
      await check(first + " to " + second, 8_000, 7)
      await page.close()
    }
  }
)
