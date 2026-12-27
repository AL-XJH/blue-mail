import assert from "node:assert/strict"
import { test } from "node:test"
import { safeInternalRedirectPath } from "../src/lib/safe-redirect.ts"

const origin = "https://mail.example.test:8443"

test("the normalized login destination must still be a single-rooted path", () => {
  for (const path of ["//host.test", "/folder/..//host.test", "/%2e//host.test", "/.\\/host.test"]) {
    assert.equal(safeInternalRedirectPath(path, origin), null, path)
  }
})

test("login preserves search and hash when normalizing internal paths", () => {
  const path = "/folder/../mail?messageId=123&term=//test#part"
  assert.equal(safeInternalRedirectPath(path, origin), "/mail?messageId=123&term=//test#part")
})
