import assert from "node:assert/strict"
import { test } from "node:test"
import { registerHooks } from "node:module"
import ts from "typescript"

const hook = registerHooks({
  load(url, context, nextLoad) {
    const loaded = nextLoad(url, context)
    if (!url.endsWith(".ts")) return loaded
    const source = ts.transpileModule(Buffer.from(loaded.source).toString(), {
      compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext },
    }).outputText
    return { ...loaded, format: "module", source }
  },
})
const { isNewerVersion } = await import("../src/lib/semver.ts")
hook.deregister()

test("stable releases supersede prereleases with the same core version", () => {
  assert.equal(isNewerVersion("v1.2.3", "1.2.3-rc.1"), true)
  assert.equal(isNewerVersion("1.2.3-rc.2", "1.2.3-rc.1"), true)
  assert.equal(isNewerVersion("1.2.3-rc.9007199254740993", "1.2.3-rc.9007199254740992"), true)
  assert.equal(isNewerVersion("9007199254740993.0.0", "9007199254740992.0.0"), true)
  assert.equal(isNewerVersion("1.9007199254740993.0", "1.9007199254740992.0"), true)
  assert.equal(isNewerVersion("1.0.9007199254740993", "1.0.9007199254740992"), true)
  assert.equal(isNewerVersion("1.2.3-rc.1", "1.2.3"), false)
})

test("release versions follow numeric and prerelease precedence", () => {
  assert.equal(isNewerVersion("1.10.0", "1.9.9"), true)
  assert.equal(isNewerVersion("1.2.3+build.2", "1.2.3"), false)
  assert.equal(isNewerVersion("1.2.x", "1.1.0"), false)
})

test("a prerelease with more identifiers wins when their common prefix matches", () => {
  for (const [longer, shorter] of [
    ["v1.2.3-rc.1", "1.2.3-rc"],
    ["2.0.0-beta.1.next+build.3", "2.0.0-beta.1+build.4"],
  ]) {
    assert.equal(isNewerVersion(longer, shorter), true)
    assert.equal(isNewerVersion(shorter, longer), false)
  }
})

test("build metadata allows leading zeroes but no empty identifiers", () => {
  for (const invalid of ["2.0.0+.sha", "2.0.0+build.", "2.0.0+build..5"]) {
    assert.equal(isNewerVersion(invalid, "1.0.0"), false)
    assert.equal(isNewerVersion("3.0.0", invalid), false)
  }
  assert.equal(isNewerVersion("2.0.0+build.001", "1.0.0"), true)
})
