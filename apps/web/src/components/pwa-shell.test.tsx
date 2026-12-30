// node --import ./scripts/dom/setup.mjs --test src/components/pwa-*.test.tsx
import assert from "node:assert/strict"
import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import { test } from "node:test"
import { runInNewContext } from "node:vm"

const origin = "https://mail.example"
const assets = new URL("../../public/", import.meta.url)
const paths = [
  "/apple-touch-icon.png",
  "/icon-192.png",
  "/icon-512.png",
  "/manifest.webmanifest",
  "/maskable-512.png",
  "/offline.html",
  "/offline.js",
  "/pwa-192.png",
  "/pwa-512.png",
]

// Execute the shipped worker with the browser event and CacheStorage boundaries replaced.
function loadWorker() {
  const listeners = new Map<string, (event: object) => void>()
  const keys = new Set(["blue-mail-offline-v0", "other-app"])
  const stored = new Map<string, Request>()
  let cacheName = ""
  let network: Response | undefined
  runInNewContext(readFileSync(new URL("service-worker.js", assets), "utf8"), {
    URL,
    Request,
    Response,
    self: {
      location: { origin },
      clients: { claim: async () => {} },
      addEventListener: (name: string, listener: (event: object) => void) =>
        listeners.set(name, listener),
    },
    fetch: async () => {
      if (!network) throw new TypeError("offline")
      return network
    },
    caches: {
      keys: async () => [...keys],
      delete: async (name: string) => keys.delete(name),
      open: async (name: string) => {
        cacheName = name
        keys.add(name)
        return {
          addAll: async (requests: Request[]) => {
            for (const request of requests) stored.set(request.url, request)
          },
        }
      },
      match: async (path: string, options: MultiCacheQueryOptions) => {
        assert.equal(options.cacheName, cacheName)
        if (stored.has(origin + path))
          return new Response(readFileSync(new URL(path.slice(1), assets)))
      },
    },
  })
  return {
    keys,
    stored,
    respondWith(response: Response) {
      network = response
    },
    lifecycle(name: "install" | "activate") {
      return new Promise<void>((resolve) => listeners.get(name)!({ waitUntil: resolve }))
    },
    request(path: string, options = {}) {
      let response: Promise<Response> | undefined
      listeners.get("fetch")!({
        request: {
          url: new URL(path, origin).href,
          method: "GET",
          mode: "navigate",
          destination: "document",
          ...options,
        },
        respondWith: (result: Promise<Response>) => {
          response = result
        },
      })
      return response
    },
  }
}

test("installation only requests public assets anonymously and activation is idempotent", async () => {
  const worker = loadWorker()
  await worker.lifecycle("install")
  assert.deepEqual(
    [...worker.stored.keys()].sort(),
    paths.map((p) => origin + p)
  )
  for (const request of worker.stored.values()) {
    assert.equal(request.credentials, "omit")
    assert.equal(request.redirect, "error")
    assert.equal(request.referrerPolicy, "no-referrer")
    const file = new URL(request.url).pathname.slice(1)
    const hash = createHash("sha256")
      .update(readFileSync(new URL(file, assets)))
      .digest("base64")
    assert.equal(request.integrity, "sha256-" + hash, file)
  }
  await worker.lifecycle("activate")
  await worker.lifecycle("activate")
  assert.equal(worker.keys.has("blue-mail-offline-v0"), false)
  assert.equal(worker.keys.has("other-app"), true)
  assert.equal(worker.keys.size, 2)
})

test("mail data, iframe documents and unrelated requests bypass the worker entirely", () => {
  const worker = loadWorker()
  for (const path of [
    "/api/messages/1",
    "/api/attachments/1",
    "/api/events",
    "/api/favicon.ico",
    "/healthz",
    "/tg",
    "/unknown",
    "https://other.example/",
    "/offline.js?token=x",
  ]) {
    assert.equal(worker.request(path), undefined, path)
    assert.equal(worker.request(path, { mode: "cors", destination: "" }), undefined, path)
  }
  assert.equal(worker.request("/", { method: "POST" }), undefined)
  assert.equal(worker.request("/mail", { destination: "iframe" }), undefined)
  assert.equal(worker.request("/", { mode: "same-origin", destination: "" }), undefined)
})

test("deep links fall back only on network failure and never become cache keys", async () => {
  const worker = loadWorker()
  await worker.lifecycle("install")
  const path = "/mail/?mailboxId=private&messageId=secret"
  const offline = readFileSync(new URL("offline.html", assets), "utf8")
  for (const url of ["/", "/login", "/register", "/profile", "/admin", "/mail/starred", path]) {
    const response = await worker.request(url)
    assert.equal(await response?.text(), offline)
  }
  for (const url of paths) {
    const response = await worker.request(url, { mode: "no-cors", destination: "image" })
    assert.equal(response?.status, 200)
  }
  for (const status of [200, 401, 503]) {
    const online = new Response("server response", { status })
    worker.respondWith(online)
    assert.equal(await worker.request(path), online)
  }
  assert.deepEqual(
    [...worker.stored.keys()].sort(),
    paths.map((p) => origin + p)
  )
})

function offlineDocument(type: string, responses: (number | "hang")[], onLine = true) {
  const probes: Request[] = []
  const actions: Record<string, () => void> = {}
  const timers = new Map<number, () => void>()
  const navigator = { onLine }
  let nextId = 0
  let reloads = 0
  function listen(name: string, callback: () => void) {
    actions[name] = callback
  }
  const retry = { checked: false }
  const document = {
    hidden: false,
    addEventListener: listen,
    querySelector: (selector: string) =>
      selector === "input"
        ? retry
        : {
            addEventListener: (_name: string, handler: (event: object) => void) => {
              actions.click = () => handler({ preventDefault() {} })
            },
          },
  }
  runInNewContext(readFileSync(new URL("offline.js", assets), "utf8"), {
    AbortController,
    window: {
      addEventListener: listen,
      setTimeout: (callback: () => void) => {
        timers.set(++nextId, callback)
        return nextId
      },
      clearTimeout: (id: number) => timers.delete(id),
    },
    document,
    navigator,
    performance: { getEntriesByType: () => [{ type }] },
    location: { pathname: "/mail", reload: () => reloads++ },
    fetch: async (path: string, options: RequestInit) => {
      probes.push(new Request(new URL(path, origin), options))
      const status = responses.shift()
      if (status === "hang") {
        return new Promise((_, reject) => {
          options.signal?.addEventListener("abort", () => reject(new Error("timeout")))
        })
      }
      if (!status) throw new TypeError("offline")
      return new Response(null, { status })
    },
  })
  async function tick() {
    const timer = timers.entries().next().value
    if (timer) {
      timers.delete(timer[0])
      timer[1]()
    }
    await new Promise((resolve) => setImmediate(resolve))
  }
  return { retry, actions, probes, reloads: () => reloads, tick, document, navigator, timers }
}

test("offline document recovers when the browser never reports a connection change", async () => {
  const page = offlineDocument("navigate", [0, 503, 200])
  for (let i = 0; i < 3; i++) await page.tick()
  assert.equal(page.reloads(), 1)
  assert.equal(page.probes.length, 3)
  for (const probe of page.probes) {
    assert.equal(probe.method, "HEAD")
    assert.equal(probe.url, origin + "/index.html")
    assert.equal(probe.cache, "no-store")
    assert.equal(probe.credentials, "omit")
  }
})

test("offline retry stays bounded, never loops on reload and still accepts a click or online event", async () => {
  const down = offlineDocument("navigate", [])
  const reload = offlineDocument("reload", [200])
  const offline = offlineDocument("navigate", [200], false)
  for (let i = 0; i < 3; i++) await down.tick()
  await reload.tick()
  await offline.tick()
  assert.equal(down.timers.size, 0)
  assert.equal(down.probes.length, 3)
  assert.equal(down.reloads(), 0)
  assert.equal(reload.probes.length, 0)
  assert.equal(offline.probes.length, 0)
  reload.actions.click()
  offline.navigator.onLine = true
  offline.actions.online()
  offline.actions.click()
  assert.equal(reload.reloads(), 1)
  assert.equal(offline.reloads(), 1)
})

test("returning to a reloaded offline document cannot start another automatic navigation", async () => {
  const page = offlineDocument("reload", [200])
  page.actions.pageshow()
  page.document.hidden = true
  page.actions.visibilitychange()
  page.document.hidden = false
  page.actions.visibilitychange()
  await page.tick()
  assert.equal(page.probes.length, 0)
  assert.equal(page.reloads(), 0)
  page.actions.click()
  assert.equal(page.reloads(), 1)
})

test("a successful probe consumes retry consent even when navigation is cancelled", async () => {
  const page = offlineDocument("reload", [200, 200], false)
  page.retry.checked = true
  page.navigator.onLine = true
  page.actions.online()
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(page.reloads(), 1)
  assert.equal(page.retry.checked, false)
  await page.tick()
  page.actions.visibilitychange()
  await page.tick()
  assert.equal(page.probes.length, 1)
  assert.equal(page.reloads(), 1)
})

test("reconnecting waits for consent on the offline page", async () => {
  const page = offlineDocument("reload", [200], false)
  page.navigator.onLine = true
  page.actions.online()
  page.actions.visibilitychange()
  await page.tick()
  assert.equal(page.probes.length, 0)
  assert.equal(page.reloads(), 0)
})

test("online waits for the site, retries a stalled probe and recovers without another event", async () => {
  const page = offlineDocument("reload", [503, "hang", 200], false)
  page.retry.checked = true
  page.navigator.onLine = true
  page.actions.online()
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(page.reloads(), 0)
  await page.tick()
  assert.equal(page.probes.length, 2)
  await page.tick()
  assert.equal(page.probes[1].signal.aborted, true)
  await page.tick()
  assert.equal(page.reloads(), 1)
})

test("backgrounding cancels a probe and returning checks connectivity again", async () => {
  const page = offlineDocument("navigate", [200, 200])
  const pending = page.tick()
  page.document.hidden = true
  page.actions.visibilitychange()
  await pending
  assert.equal(page.reloads(), 0)
  assert.equal(page.timers.size, 0)
  page.document.hidden = false
  page.actions.visibilitychange()
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(page.reloads(), 1)
})

test("a cancelled manual navigation does not permanently lock the retry button", async () => {
  const page = offlineDocument("navigate", [200])
  page.actions.click()
  page.actions.click()
  assert.equal(page.reloads(), 1)
  await page.tick()
  page.actions.click()
  assert.equal(page.reloads(), 2)
})
