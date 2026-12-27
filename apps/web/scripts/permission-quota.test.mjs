import assert from "node:assert/strict"
import { test } from "node:test"
import { parsePermissionQuota } from "../src/lib/validation.ts"

test("only explicit zero can lift a quota", () => {
  for (const raw of ["", " ", "0.5", "-1", "1e-999", "0x0", "Infinity", "9007199254740992"]) {
    assert.equal(parsePermissionQuota(raw), null, raw)
  }
  assert.equal(parsePermissionQuota("0"), 0)
  assert.equal(parsePermissionQuota("003"), 3)
  assert.equal(parsePermissionQuota(String(Number.MAX_SAFE_INTEGER)), Number.MAX_SAFE_INTEGER)
})
