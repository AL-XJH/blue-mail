import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider, onlineManager } from "@tanstack/react-query"

const { DomainCertificateSection } = await import("@/components/domain-certificate-section")
const { api } = await import("@/lib/api")
const { adminApi } = await import("@/lib/admin-api")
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
  t.mock.method(api, "me", async () => ({
    user: {
      id: "operator",
      role: "user",
      permissions: ["admin.settings.view", "admin.settings.update"],
    },
  }))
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
