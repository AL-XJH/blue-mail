// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/api-token-create.lane9.test.tsx
import assert from "node:assert/strict"
import { test } from "node:test"
import { act } from "react"
import { createRoot } from "react-dom/client"
import ApiTokensSection from "../components/profile-api-tokens"
import { api, type APIToken } from "./api"

function find<T extends HTMLElement>(selector: string) {
  const element = document.querySelector<T>(selector)
  assert.ok(element, selector)
  return element
}

function button(label: string) {
  const element = [...document.querySelectorAll("button")].find((b) => b.textContent === label)
  assert.ok(element, label)
  return element
}

test("API Token creation preserves form on failure, submits once while pending, and clears the displayed value on request", async (t) => {
  const root = createRoot(find("#root"))
  const originalFormData = globalThis.FormData
  globalThis.FormData = window.FormData
  t.after(async () => {
    try {
      await act(async () => root.unmount())
    } finally {
      globalThis.FormData = originalFormData
      window.close()
    }
  })
  const copied: string[] = []
  const revealed = "synthetic-token-value-for-dom-test"
  const requests: [string, string | undefined, unknown][] = []
  let failFirst!: (response: Response) => void
  const first = new Promise<Response>((resolve) => {
    failFirst = resolve
  })
  const base: APIToken = {
    id: "integration",
    name: "Weekly report",
    scopes: ["messages:read"],
    disabled: false,
    revoked: false,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  }
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    requests.push([path, init.method, JSON.parse(String(init.body))])
    if (requests.length === 1) return first
    return Response.json({ token: revealed, item: { ...base, expiresAt } })
  })
  await act(async () =>
    root.render(
      <ApiTokensSection
        user={null}
        items={[]}
        loading={false}
        failed={false}
        retrying={false}
        onRetry={() => assert.fail("unexpected list retry")}
        pending={false}
        onCreate={api.createApiToken}
        onUpdate={api.updateApiToken}
        onDelete={api.deleteApiToken}
        onCopy={(value) => copied.push(value)}
      />
    )
  )
  const name = find<HTMLInputElement>('input[name="name"]')
  const password = find<HTMLInputElement>('input[name="currentPassword"]')
  const date = find<HTMLInputElement>('input[name="expiresAt"]')
  const [year, month, day] = date.value.split("-").map(Number)
  const expiresAt = new Date(year, month - 1, day, 23, 59, 59, 999).toISOString()
  const sendLabel = [...document.querySelectorAll("label")].find(
    (label) => label.textContent === "发送邮件"
  )
  const send = sendLabel?.querySelector<HTMLButtonElement>('[role="checkbox"]')
  assert.ok(send)
  await act(async () => send.click())
  name.value = "  Weekly report  "
  password.value = "fixture-password"
  const submit = button("创建 Token")
  const expected = [
    "/api/me/api-tokens",
    "POST",
    {
      name: base.name,
      scopes: base.scopes,
      expiresAt,
      currentPassword: "fixture-password",
      twoFactorCode: "",
    },
  ]
  await act(async () => {
    submit.click()
    submit.click()
  })
  assert.deepEqual(requests, [expected])
  assert.ok(!document.body.textContent?.includes(revealed))
  await act(async () => failFirst(Response.json({ error: "temporary failure" }, { status: 503 })))
  assert.equal(name.value, "  Weekly report  ")
  assert.equal(password.value, "fixture-password")
  assert.equal(send.getAttribute("aria-checked"), "false")
  assert.ok(!document.body.textContent?.includes(revealed))

  await act(async () => submit.click())
  assert.deepEqual(requests, [expected, expected])
  assert.equal(name.value, "")
  assert.equal(password.value, "")
  assert.equal(send.getAttribute("aria-checked"), "true")
  assert.ok(document.body.textContent?.includes("只显示一次，请立即复制保存"))
  assert.equal(find("code").textContent, revealed)
  await act(async () => button("复制").click())
  assert.deepEqual(copied, [revealed])
  await act(async () => button("已保存，清除明文").click())
  assert.ok(!document.body.textContent?.includes(revealed))
  assert.equal(document.querySelector("code"), null)
  assert.equal(requests.length, 2)
})
