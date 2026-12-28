import assert from "node:assert/strict"
import { test } from "node:test"
import {
  apiTokenScopesEqual,
  storedTokenScopes,
  tokenSnapshotChanged,
} from "../src/lib/api-token-snapshot.ts"

const token = {
  id: "id",
  name: "Automation",
  disabled: true,
  scopes: Object.freeze(["messages:send", "messages:read"]),
}

test("a dialog cannot re-enable a changed token or overwrite a concurrent scope reduction", () => {
  for (const change of [
    { id: "replacement" },
    { name: "Replacement" },
    { scopes: ["messages:send"] },
    { scopes: ["*"] },
    { disabled: false },
    { expiresAt: "2030-01-01T00:00:00Z" },
  ]) {
    assert.equal(tokenSnapshotChanged(token, [{ ...token, ...change }]), true)
  }
  assert.equal(tokenSnapshotChanged(token, []), true)
})

test("normal use and scope ordering do not invalidate the dialog", () => {
  const used = { ...token, scopes: [...token.scopes].reverse(), lastUsedAt: "2026-01-01T00:00:00Z" }
  assert.equal(tokenSnapshotChanged(token, [{ ...token, id: "other" }, used]), false)
})

test("empty grants cannot stand in for an explicitly migrated wildcard", () => {
  for (const scopes of [[], null, undefined]) {
    const empty = { ...token, scopes }
    assert.deepEqual(storedTokenScopes(empty), [])
    assert.equal(tokenSnapshotChanged(empty, [{ ...token, scopes: ["*"] }]), true)
  }
  assert.equal(apiTokenScopesEqual(["*"], storedTokenScopes({ ...token, scopes: ["*"] })), true)
})
