// Link the production ES modules without evaluating browser code or requesting any APIs.
import assert from "node:assert/strict"
import { readFileSync, readdirSync } from "node:fs"
import { basename, resolve, dirname } from "node:path"
import { SourceTextModule } from "node:vm"
import { gzipSync } from "node:zlib"

const assets = resolve(import.meta.dirname, "../dist/assets")
const files = readdirSync(assets).filter((file) => file.endsWith(".js"))
const modules = new Map()
const sizes = new Map()
for (const file of files) {
  const identifier = resolve(assets, file)
  const code = readFileSync(identifier)
  modules.set(identifier, new SourceTextModule(code.toString(), { identifier }))
  sizes.set(identifier, gzipSync(code, { level: 9 }).length)
}
function dependency(specifier, parent) {
  const child = modules.get(resolve(dirname(parent.identifier), specifier))
  assert.ok(child, "Missing " + specifier + " imported by " + basename(parent.identifier))
  return child
}
for (const module of modules.values()) {
  if (module.status === "unlinked") await module.link(dependency)
}
function entry(name) {
  const matches = files.filter(
    (file) => file.startsWith(name + "-") && file.length === name.length + 12
  )
  assert.equal(matches.length, 1, "Expected one Vite chunk for " + name)
  return modules.get(resolve(assets, matches[0]))
}
function graph(name) {
  const seen = new Set()
  function visit(module) {
    if (seen.has(module.identifier)) return
    seen.add(module.identifier)
    for (const request of module.moduleRequests) visit(dependency(request.specifier, module))
  }
  visit(entry(name))
  const bytes = [...seen].reduce((n, file) => n + sizes.get(file), 0)
  console.log(name, seen.size, "JS files,", bytes, "gzip bytes")
  return { seen, bytes }
}
const initial = graph("index")
const login = graph("login")
const register = graph("register")
const profile = graph("profile")
const admin = graph("admin")
const miniapp = graph("miniapp")
for (const deferred of ["confirm-dialog", "miniapp-message-body"]) {
  assert.ok(!miniapp.seen.has(entry(deferred).identifier), deferred + " must load on demand")
}
for (const route of [login, register, profile, admin, miniapp]) {
  assert.ok(!route.seen.has(entry("mail-body-composer").identifier))
  assert.ok(!route.seen.has(entry("backup-destinations-section").identifier))
}
for (const deferred of ["login", "register", "admin", "profile", "miniapp", "global-effects"]) {
  assert.ok(!initial.seen.has(entry(deferred).identifier), deferred + " must be lazy")
}
// The generated runtime may be shared with lazy chunks. A dependency on application
// code here would invalidate framework caching whenever the application changes.
const framework = graph("framework")
for (const file of framework.seen) {
  assert.ok(initial.seen.has(file))
  assert.ok(
    file === entry("framework").identifier || basename(file).startsWith("rolldown-runtime-"),
    "Unexpected framework dependency " + basename(file)
  )
}
assert.ok(initial.bytes - framework.bytes < 20000, "Too much app-specific JS in the entry")
assert.ok(initial.bytes < 140000, "Entry exceeds its compressed size budget")
for (const route of [login, register]) {
  const additional = [...route.seen].filter((file) => !initial.seen.has(file))
  assert.ok(additional.includes(entry("auth-icons").identifier))
  assert.ok(additional.length <= 17, "Too many additional auth page imports")
}
