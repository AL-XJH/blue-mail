import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider, onlineManager } from "@tanstack/react-query"

const { authApi } = await import("@/lib/auth-api")
const { adminApi } = await import("@/lib/admin-api")
const { DomainCertificateSection } = await import("@/components/domain-certificate-section")
after(() => window.close())
const status = {
  source: "acme_dns",
  accessUrl: "https://mail.example.org",
  publicHostname: "mail.example.org",
  certificate: null,
  secretKeyConfigured: true,
  acme: {
    domain: "mail.example.org",
    email: "admin@example.org",
    challenge: "dns-01",
    dnsProvider: "cloudflare",
    apiTokenConfigured: true,
    apiTokenHint: "",
    autoRenew: true,
    lastRenewedAt: "",
    lastError: "",
  },
}

test("certificate snapshots discard echoed inputs and reject inconsistent write receipts", async (t) => {
  let result = {
    ...status,
    privateKeyPem: "fixture",
    acme: { ...status.acme, dnsApiToken: "fixture" },
  }
  t.mock.method(globalThis, "fetch", async () => Response.json(result))
  assert.deepEqual(await adminApi.domainCertificate(), status)
  for (result of [
    {},
    { ...status, source: "none" },
    { ...status, acme: { ...status.acme, dnsProvider: "alidns" } },
  ]) {
    await assert.rejects(
      adminApi.saveDomainCertificate({ source: "acme_dns", dnsProvider: "cloudflare" }),
      { status: 0 }
    )
  }
})

test("offline certificate writes release inputs, report errors and never replay on reconnect", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    onlineManager.setOnline(true)
    client.clear()
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "operator",
      role: "user",
      permissions: ["admin.settings.view", "admin.settings.update"],
    },
  }))
  t.mock.method(adminApi, "domainCertificatePorts", async () => {
    throw new Error("offline")
  })
  const reads = t.mock.method(adminApi, "domainCertificate", async () => status)
  const save = t.mock.method(adminApi, "saveDomainCertificate", async () => {
    throw new Error("offline")
  })
  const renew = t.mock.method(adminApi, "renewDomainCertificate", async () => {
    throw new Error("offline")
  })
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(DomainCertificateSection)))
  )
  for (let i = 0; i < 10 && !button("保存设置"); i++) await act(async () => delay(15))
  const field = document.querySelector("input[type=password]")
  assert.ok(document.querySelector("input[type=url]").disabled)
  await input(field, "fixture")
  onlineManager.setOnline(false)
  await click(button("保存设置"))
  await act(async () => delay(25))
  assert.equal(field.value, "")
  assert.equal(save.mock.callCount(), 1)
  const [payload] = save.mock.calls[0].arguments
  assert.ok(!("accessUrl" in payload) && !("publicHostname" in payload) && !!payload.dnsApiToken)
  assert.match(document.querySelector("[role=alert]").textContent, /操作未完成/)
  await click(button("手动续期"))
  await act(async () => delay(25))
  assert.equal(renew.mock.callCount(), 1)
  assert.equal(client.getMutationCache().getAll().length, 0)
  await act(async () => {
    onlineManager.setOnline(true)
    await delay(20)
  })
  assert.ok(reads.mock.callCount() > 1)
  assert.equal(save.mock.callCount(), 1)
  assert.equal(renew.mock.callCount(), 1)
})

test("HTTP-01 needs a verified port, recovers on focus and never resets domain edits", async (t) => {
  window.HTMLElement.prototype.scrollIntoView = () => {}
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(authApi, "me", async () => ({
    user: {
      id: "demo",
      role: "admin",
      permissions: ["admin.settings.view", "admin.settings.update"],
    },
  }))
  t.mock.method(adminApi, "domainCertificate", async () => ({
    ...status,
    acme: { ...status.acme, challenge: "http-01" },
  }))
  const blocked = {
    httpPort: 8080,
    httpsPort: 8443,
    http01Available: false,
    reason: "port_80_required",
  }
  let result = blocked
  t.mock.method(globalThis, "fetch", async (url) => {
    assert.ok(String(url).endsWith("/api/admin/domain-certificate/port-status"))
    return Response.json(result)
  })
  const save = t.mock.method(adminApi, "saveDomainCertificate", async () => status)
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(DomainCertificateSection)))
  )
  const waitFor = async (check) => {
    for (let i = 0; i < 25 && !check(); i++) await act(async () => delay(10))
    assert.ok(check(), document.querySelector("[role=status]")?.textContent)
  }
  await waitFor(() => document.body.textContent.includes("8080/8443"))
  const domain = document.querySelector('[id$="-acme-domain"]')
  await input(domain, "changed.example.org")
  const trigger = document.querySelector('[id$="-challenge"]')
  assert.match(trigger.title, /需使用 80 端口.*被占用/)
  assert.ok(button("保存设置").disabled && button("手动续期").disabled)
  await act(async () =>
    document
      .querySelector("form")
      .dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }))
  )
  assert.equal(save.mock.callCount(), 0)
  await act(async () => {
    trigger.focus()
    trigger.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  })
  const options = () => [...document.querySelectorAll('[role="option"]')]
  await waitFor(() => options().length === 2)
  assert.equal(options()[0].getAttribute("aria-disabled"), "true")
  assert.match(options()[0].title, /需使用 80 端口/)
  assert.notEqual(options()[1].getAttribute("aria-disabled"), "true")
  result = { ...blocked, http01Available: true, reason: "" }
  await act(async () => client.getQueryCache().onFocus())
  await waitFor(() => !button("保存设置").disabled)
  assert.equal(button("手动续期").disabled, false)
  assert.notEqual(options()[0].getAttribute("aria-disabled"), "true")
  assert.equal(domain.value, "changed.example.org")
  result = { ...blocked, http01Available: "true" }
  await act(async () => client.getQueryCache().onFocus())
  await waitFor(() => button("保存设置").disabled)
  assert.match(trigger.title, /无法检测/)
})
