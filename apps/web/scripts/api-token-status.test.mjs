import assert from "node:assert/strict"
import { test } from "node:test"
import { apiTokenStatus } from "../src/lib/api-token-status.ts"

test("active tokens enter the seven-day window and leave it exactly at expiry", () => {
  const token = { expiresAt: "2026-06-08T12:00:00Z", disabled: false }
  const start = Date.parse("2026-06-01T12:00:00Z")
  const end = Date.parse(token.expiresAt)
  assert.equal(apiTokenStatus(token, start - 1).nextChangeAt, start)
  assert.equal(apiTokenStatus(token, start - 1).expiringSoon, false)
  assert.deepEqual(apiTokenStatus(token, start), {
    state: "active",
    expired: false,
    expiringSoon: true,
    nextChangeAt: end,
  })
  assert.deepEqual(apiTokenStatus(token, end), {
    state: "expired",
    expired: true,
    expiringSoon: false,
    nextChangeAt: Infinity,
  })
})

test("disabled tokens retain their badge on expiry but can no longer be enabled", () => {
  const token = { expiresAt: "2026-06-08T12:00:00Z", disabled: true }
  const end = Date.parse(token.expiresAt)
  assert.deepEqual(apiTokenStatus(token, end - 1), {
    state: "disabled",
    expired: false,
    expiringSoon: false,
    nextChangeAt: end,
  })
  assert.deepEqual(apiTokenStatus(token, end), {
    state: "disabled",
    expired: true,
    expiringSoon: false,
    nextChangeAt: Infinity,
  })
})

test("missing or invalid expiration is never active or eligible for re-enabling", () => {
  for (const expiresAt of [undefined, "", "invalid"]) {
    for (const disabled of [true, false]) {
      assert.deepEqual(apiTokenStatus({ disabled, expiresAt }, Date.now()), {
        state: disabled ? "disabled" : "expired",
        expired: true,
        expiringSoon: false,
        nextChangeAt: Infinity,
      })
    }
  }
})

test("revocation takes precedence over disabled and expiry states", () => {
  for (const expiresAt of [undefined, "2026-01-02T00:00:00Z"]) {
    const result = apiTokenStatus(
      { disabled: true, revoked: true, expiresAt },
      Date.parse("2026-01-01")
    )
    assert.equal(result.state, "revoked")
    assert.equal(result.nextChangeAt, Infinity)
    assert.equal(result.expiringSoon, false)
  }
})
