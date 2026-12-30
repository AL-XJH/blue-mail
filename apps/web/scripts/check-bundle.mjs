// Link the production ES modules without evaluating the application or requesting any APIs.
import assert from "node:assert/strict"
import { readFileSync, readdirSync } from "node:fs"
import { basename, resolve, dirname } from "node:path"
import { styleText } from "node:util"
import { SourceTextModule } from "node:vm"
import { gzipSync } from "node:zlib"
import { checkStartupScripts } from "./check-startup.mjs"

const assets = resolve(import.meta.dirname, "../dist/assets")
const files = readdirSync(assets).filter((file) => file.endsWith(".js"))
const modules = new Map()
const sizes = new Map()
const adminClients = new Set()
const mailClients = new Set()
for (const file of files) {
  const identifier = resolve(assets, file)
  const code = readFileSync(identifier)
  // Match stable endpoints rather than chunk names, which can change when
  // Rolldown merges an API object into one of its consumers.
  if (code.includes("/api/admin/overview")) adminClients.add(identifier)
  if (code.includes("/api/mail/mailboxes")) mailClients.add(identifier)
  modules.set(identifier, new SourceTextModule(code.toString(), { identifier }))
  // Match precompress.sh and Nginx's minimum length for tiny chunks.
  sizes.set(identifier, code.length > 512 ? gzipSync(code, { level: 9 }).length : code.length)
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
// Keep one record per entry in CI logs. Align numeric columns in terminals,
// including when color is disabled, without rounding the budget figures.
function row(name, count, size) {
  return [name.padEnd(10), count.padStart(8), size.padStart(15)].join("  ")
}
if (process.stdout.isTTY) {
  console.log(styleText("bold", row("Entry", "JS files", "Est. transfer")))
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
  if (process.stdout.isTTY) {
    console.log(row(name, String(seen.size), bytes.toLocaleString("en-US") + " B"))
  } else {
    console.log(name, seen.size, "JS files,", bytes, "estimated transfer bytes")
  }
  return { name, seen, bytes }
}
const initial = graph("index")
checkStartupScripts(entry("index").identifier)
const login = graph("login")
const register = graph("register")
const profile = graph("profile")
const admin = graph("admin")
const mail = graph("mail")
const miniapp = graph("miniapp")
const effects = graph("global-effects")
const layout = graph("auth-router-layout")
const routes = [initial, effects, layout, login, register, profile, admin, mail, miniapp]
for (const route of routes) {
  assert.equal(
    !route.seen.isDisjointFrom(adminClients),
    route === admin,
    "Admin API route boundary: " + route.name
  )
  assert.equal(
    !route.seen.isDisjointFrom(mailClients),
    [profile, mail, miniapp].includes(route),
    "Mailbox API route boundary: " + route.name
  )
}
for (const deferred of ["admin-overview", "admin-mail-activity", "command-palette-content"]) {
  const { identifier } = entry(deferred)
  for (const route of routes) {
    assert.ok(!route.seen.has(identifier), route.name + " eagerly loaded " + deferred)
  }
}
for (const deferred of ["dialogs", "miniapp-message-body"]) {
  assert.ok(!miniapp.seen.has(entry(deferred).identifier), deferred + " must load on demand")
}
for (const route of [login, register, profile, admin, mail, miniapp]) {
  assert.ok(!route.seen.has(entry("mail-body-composer").identifier))
  assert.ok(!route.seen.has(entry("backup-destinations-section").identifier))
}
for (const deferred of [
  "login",
  "register",
  "admin",
  "profile",
  "mail",
  "miniapp",
  "global-effects",
  "form-fields",
  "auth-challenge",
  "dialogs",
  "mail-state",
]) {
  assert.ok(!initial.seen.has(entry(deferred).identifier), deferred + " must be lazy")
}
// Keep the inbox's shared icons out of unauthenticated startup and the message
// actions out of the mini app. Count the full static graph, including runtime.
for (const name of ["inbox-icons", "action-icons", "message-icons"]) {
  const { identifier } = entry(name)
  assert.ok(mail.seen.has(identifier), "Missing shared icon chunk " + name)
  for (const route of [initial, login, register]) {
    assert.ok(!route.seen.has(identifier), "Unexpected pre-auth import of " + name)
  }
  assert.equal(
    miniapp.seen.has(identifier),
    name === "inbox-icons",
    "Unexpected mini app icons " + name
  )
}
for (const route of [login, register, profile, admin, miniapp]) {
  assert.ok(!route.seen.has(entry("mail-state").identifier), "Unexpected inbox state import")
}
assert.ok(mail.seen.size <= 41, "Too many mail page imports")
assert.ok(miniapp.seen.size <= 21, "Too many mini app imports")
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
  assert.ok(additional.includes(entry("auth-challenge").identifier))
  assert.ok(additional.length <= 16, "Too many additional auth page imports")
}
