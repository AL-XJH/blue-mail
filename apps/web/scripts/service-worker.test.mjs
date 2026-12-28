import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { test } from "node:test"
import { runInNewContext } from "node:vm"

const script = readFileSync(new URL("../public/service-worker.js", import.meta.url), "utf8")
const origin = "https://example.test"

function worker(fetch) {
  const handlers = new Map()
  const self = {
    location: { origin },
    addEventListener: (type, handler) => handlers.set(type, handler),
  }
  runInNewContext(script, { self, fetch, URL, Response })
  return (path, options = {}) => {
    let response
    const request = {
      method: "GET",
      mode: "navigate",
      destination: "document",
      url: new URL(path, origin).href,
      ...options,
    }
    handlers.get("fetch")({ request, respondWith: (result) => { response = result } })
    return response
  }
}

test("the offline handler leaves API, embedded, non-page and mutation requests to the browser", () => {
  const dispatch = worker(() => assert.fail("unexpected request"))
  for (const path of ["/api/me", "/api/messages", "/tg", "/unknown", "/assets/app.js", "https://other.test/login"]) {
    assert.equal(dispatch(path), undefined)
  }
  for (const options of [{ method: "POST" }, { mode: "cors" }, { destination: "iframe" }]) {
    assert.equal(dispatch("/", options), undefined)
  }
})

test("offline navigation recognizes encoded route names and repeated trailing slashes", async () => {
  const seen = []
  const dispatch = worker(async (request) => {
    seen.push(request.url)
    throw new TypeError("offline")
  })
  const paths = ["/%4Cogin//?next=/profile", "/mail/%73tarred///", "/ADMIN///"]
  for (const path of paths) assert.equal((await dispatch(path))?.status, 503)
  assert.deepEqual(seen, paths.map((path) => origin + path))
  for (const path of ["/%74g//", "/mail%2Fstarred", "/login%2F", "/mail//starred", "/login/%XX"]) {
    assert.equal(dispatch(path), undefined)
  }
})

test("HTTP failures and redirects pass through unchanged, a network failure gets a private retry page", async () => {
  const path = "/admin?section=users"
  for (const status of [200, 302, 403, 503]) {
    const response = new Response("server", { status })
    const dispatch = worker(async (request) => {
      assert.equal(request.url, origin + path)
      return response
    })
    assert.equal(await dispatch(path), response)
  }
  const dispatch = worker(async () => { throw new TypeError("offline") })
  for (const route of ["/", "/mail", "/mail/starred", "/Mail/Starred/", "/PROFILE/", "/profile", "/login", "/register", path]) {
    const result = await dispatch(route)
    assert.equal(result.status, 503)
    assert.equal(result.headers.get("Cache-Control"), "no-store")
    assert.equal(result.headers.get("Referrer-Policy"), "no-referrer")
    assert.ok(result.headers.get("Content-Security-Policy").includes("default-src 'none'"))
    const body = await result.text()
    assert.ok(!body.includes("section=users"))
    assert.ok(body.includes("重新加载"))
  }
})
