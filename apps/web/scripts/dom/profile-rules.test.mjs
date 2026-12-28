import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h, useState } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

HTMLElement.prototype.scrollIntoView = () => {}
const { RulesSection } = await import("@/components/profile-rules")
const { api } = await import("@/lib/api")
after(() => window.close())

const mailboxes = ["first", "other"].map((id) => ({ id, address: id + "@example.org" }))
async function mount(t, props = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 10000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  function Host(overrides) {
    const [open, onOpenChange] = useState(false)
    return h(RulesSection, {
      items: [],
      mailboxes,
      defaultMailboxId: "first",
      canListLabels: true,
      open,
      onOpenChange,
      ...props,
      ...overrides,
    })
  }
  const render = (overrides) =>
    act(async () => root.render(h(QueryClientProvider, { client }, h(Host, overrides))))
  await render()
  return { client, render }
}

async function choose(trigger, text) {
  await act(async () => {
    trigger.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  })
  const option = [...document.querySelectorAll("[role=option]")].find(
    (el) => el.textContent === text
  )
  assert.ok(option, text)
  await click(option)
}

test("opening a fresh rule only fetches labels for the default mailbox", async (t) => {
  const calls = []
  t.mock.method(api, "labels", async (id) => {
    calls.push(id)
    return { items: [{ id: "tag-" + id, name: "Tag " + id }] }
  })
  const onCreate = t.mock.fn()
  const { client } = await mount(t, { onCreate })
  assert.deepEqual(calls, [])
  async function open() {
    await click(button("新建规则"))
    for (
      let i = 0;
      i < 30 && !document.querySelector("[role=dialog]")?.textContent.includes("Tag first");
      i++
    )
      await act(async () => delay(10))
    assert.ok(document.querySelector("[role=dialog]")?.textContent.includes("Tag first"))
  }
  await open()
  await choose(document.querySelector("[role=dialog] [role=combobox]"), mailboxes[1].address)
  await act(async () => delay(20))
  assert.deepEqual(calls, ["first", "other"])
  await click(button("取消"))
  await act(async () => client.invalidateQueries({ queryKey: ["labels"] }))
  await open()
  assert.deepEqual(calls, ["first", "other", "first"])
  await input(document.querySelector('[aria-label="条件 1 的值"]'), "sample")
  await click(button("创建"))
  assert.equal(onCreate.mock.callCount(), 1)
  const payload = onCreate.mock.calls[0].arguments[0]
  assert.equal(payload.mailboxId, "")
  assert.deepEqual(payload.actions, [{ type: "label", value: "Tag first", labelId: "" }])
})

test("typing conditions leaves the closed label directory untouched and a late option can be selected", async (t) => {
  let reads = 0
  const labels = Array.from({ length: 150 }, (_, index) => ({
    id: "tag-" + index,
    get name() {
      if (index > 0) reads++
      return "Tag " + index
    },
  }))
  const onCreate = t.mock.fn()
  const { client } = await mount(t, { onCreate })
  client.setQueryData(["labels", "first"], { items: labels })
  const start = performance.now()
  await click(button("新建规则"))
  const condition = document.querySelector('[aria-label="条件 1 的值"]')
  assert.ok(condition)
  const openingReads = reads
  reads = 0
  const typing = performance.now()
  for (const text of ["s", "sa", "sam", "samp"]) await input(condition, text)
  t.diagnostic(
    "open ms=" +
      (typing - start).toFixed(1) +
      " typing ms=" +
      (performance.now() - typing).toFixed(1) +
      " unselected label reads=" +
      openingReads +
      "/" +
      reads
  )
  assert.deepEqual([openingReads, reads], [0, 0])
  await choose(document.querySelector('[aria-label="选择标签"]'), "Tag 149")
  await click(button("创建"))
  assert.equal(onCreate.mock.calls[0].arguments[0].actions[0].value, "Tag 149")
})

test("typing a forwarding address does not render the current recipients again", async (t) => {
  let reads = 0
  const forwardAddresses = Array.from({ length: 50 }, (_, index) => ({
    id: String(index),
    verified: true,
    get email() {
      reads++
      return "target-" + index + "@example.org"
    },
  }))
  const onRequestForwardAddress = t.mock.fn(async () => ({}))
  await mount(t, { forwardAddresses, onRequestForwardAddress })
  const target = document.querySelector('[aria-label="目标邮箱"]')
  assert.ok(reads >= forwardAddresses.length)
  reads = 0
  const start = performance.now()
  for (const text of ["a", "a@", "a@ex", "a@example.org"]) await input(target, text)
  t.diagnostic("typing ms=" + (performance.now() - start).toFixed(1) + " recipient reads=" + reads)
  assert.equal(reads, 0)
  await click(button("发送验证码"))
  assert.equal(onRequestForwardAddress.mock.calls[0].arguments[0], "a@example.org")
  assert.equal(target.value, "")
})

test("forwarding offers only verified recipients and submits the selected email", async (t) => {
  const onCreate = t.mock.fn()
  const forwardAddresses = [
    { id: "pending", email: "pending@example.org", verified: false },
    { id: "ready", email: "ready@example.org", verified: true },
  ]
  await mount(t, { onCreate, forwardAddresses, canForward: true, canListLabels: false })
  await click(button("新建规则"))
  const action = [...document.querySelectorAll("[role=dialog] [role=combobox]")].find(
    (el) => el.textContent === "添加标签"
  )
  await choose(action, "自动转发到")
  await input(document.querySelector('[aria-label="条件 1 的值"]'), "sample")
  assert.equal(button("创建").disabled, true)
  const trigger = document.querySelector('[aria-label="选择已验证邮箱"]')
  await act(async () => {
    trigger.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  })
  const options = [...document.querySelectorAll("[role=option]")]
  assert.deepEqual(
    options.map((el) => el.textContent),
    [forwardAddresses[1].email]
  )
  await click(options[0])
  await click(button("创建"))
  assert.equal(onCreate.mock.calls[0].arguments[0].actions[0].value, forwardAddresses[1].email)
})

test("a rule resolves label IDs only from the current mailbox, including while its directory loads", async (t) => {
  const next = Promise.withResolvers()
  t.mock.method(api, "labels", () => next.promise)
  const onCreate = t.mock.fn()
  const { client } = await mount(t, { onCreate })
  client.setQueryData(["labels", "first"], {
    items: [
      { id: "base", name: "Base" },
      { id: "old", name: "Work" },
    ],
  })
  await click(button("新建规则"))
  await input(document.querySelector('[aria-label="条件 1 的值"]'), "sample")
  await choose(document.querySelector('[aria-label="选择标签"]'), "Work")
  await choose(document.querySelector("[role=dialog] [role=combobox]"), mailboxes[1].address)
  await click(button("创建"))
  const payload = () => onCreate.mock.calls.at(-1).arguments[0]
  assert.equal(payload().mailboxId, "other")
  assert.deepEqual(payload().actions, [{ type: "label", value: "Work", labelId: "" }])
  await act(async () => {
    next.resolve({ items: [{ id: "new", name: "Work" }] })
    await delay(10)
  })
  await click(button("创建"))
  assert.deepEqual(payload().actions, [{ type: "label", value: "Work", labelId: "new" }])
})

test("a blank label or custom folder cannot be submitted after server trimming", async (t) => {
  await mount(t, { canListLabels: false })
  await click(button("新建规则"))
  await input(document.querySelector('[aria-label="条件 1 的值"]'), "sample")
  await input(document.querySelector('[placeholder="标签名称"]'), "   ")
  assert.equal(button("创建").disabled, true)
  const action = [...document.querySelectorAll("[role=dialog] [role=combobox]")].find(
    (el) => el.textContent === "添加标签"
  )
  await choose(action, "移动到")
  const folder = document.querySelector('[placeholder="输入或选择文件夹名"]')
  await input(folder, "   ")
  assert.equal(button("创建").disabled, true)
  await input(folder, "Inbox")
  assert.equal(button("创建").disabled, false)
})

test("sending a code once preserves the next address typed before the response", async (t) => {
  const request = Promise.withResolvers()
  const onRequestForwardAddress = t.mock.fn(() => request.promise)
  await mount(t, { forwardAddresses: [], onRequestForwardAddress })
  const target = document.querySelector('[aria-label="目标邮箱"]')
  await input(target, "first@example.org")
  await act(async () => {
    target.form.requestSubmit()
    target.form.requestSubmit()
  })
  await input(target, "second@example.org")
  await act(async () => request.resolve({ verified: false }))
  assert.equal(target.value, "second@example.org")
  assert.equal(onRequestForwardAddress.mock.callCount(), 1)
  await click(button("发送验证码"))
  assert.equal(onRequestForwardAddress.mock.calls[1].arguments[0], "second@example.org")
  assert.equal(target.value, "")
})

test("a replacement forwarding challenge invalidates previous input and removal confirmation", async (t) => {
  const item = {
    id: "same",
    email: "first@example.org",
    verified: false,
    createdAt: "2026-03-01T00:00:00Z",
    expiresAt: "2026-03-01T00:10:00Z",
  }
  const { render } = await mount(t, { forwardAddresses: [item] })
  const field = () => document.querySelector('[aria-label="转发邮箱验证码"]')
  const remove = () => click(document.querySelector('[aria-label="移除转发邮箱"]'))
  await input(field(), "000000")
  await remove()
  assert.ok(button("移除"))
  const replacement = { ...item, expiresAt: "2026-03-01T00:15:00Z" }
  await render({ forwardAddresses: [replacement] })
  assert.equal(field().value, "")
  assert.equal(button("移除"), undefined)
  await remove()
  assert.ok(document.querySelector("[role=dialog]").textContent.includes(item.email))
  await render({ forwardAddresses: [{ ...replacement, verified: true, expiresAt: undefined }] })
  assert.equal(button("移除"), undefined)
})

test("rule summaries are limited to the page until searching and stay indexed across queries", async (t) => {
  let conditions = 0
  let names = 0
  let addresses = 0
  const items = Array.from({ length: 2000 }, (_, index) => ({
    id: String(index),
    enabled: index % 2 === 1,
    get name() {
      if (index >= 50) names++
      return "Rule " + index
    },
    mailboxId: index === 1999 ? "other" : "",
    get conditions() {
      conditions++
      return [
        { field: "subject", operator: "contains", value: index === 1999 ? "Blue Letter" : "news" },
      ]
    },
    actions: [{ type: "label", value: "Projects" }],
  }))
  const boxes = mailboxes.map((box) => ({
    ...box,
    get address() {
      addresses++
      return box.address
    },
  }))
  const started = performance.now()
  const { render } = await mount(t, { items, mailboxes: boxes })
  const initial = conditions
  t.diagnostic(
    "2k rules, initial condition reads=" +
      initial +
      ", mount ms=" +
      (performance.now() - started).toFixed(1)
  )
  await click(button("下一页"))
  assert.ok(document.body.textContent.includes("#51"))
  const search = document.querySelector('[aria-label="搜索收件规则"]')
  await input(search, "blue projects")
  assert.ok(document.body.textContent.includes("#2000"))
  conditions = names = addresses = 0
  const typing = performance.now()
  for (const term of ["Blue Other", "BLUE letter projects", "blue letter", "other projects"]) {
    await input(search, term)
    assert.ok(document.body.textContent.includes("#2000"))
  }
  t.diagnostic(
    "4 searches ms=" +
      (performance.now() - typing).toFixed(1) +
      ", reads=" +
      JSON.stringify({ conditions, names, addresses })
  )
  assert.equal(initial, 50)
  assert.deepEqual({ conditions, names, addresses }, { conditions: 0, names: 0, addresses: 0 })
  await render({ mailboxes: [mailboxes[0]] })
  assert.ok(document.body.textContent.includes("没有符合筛选条件的规则"))
  await input(search, "blue projects")
  assert.ok(document.body.textContent.includes("指定邮箱（地址不可用）"))
  await render({ items: items.slice(0, 10) })
  assert.ok(document.body.textContent.includes("没有符合筛选条件的规则"))
})

test("named action controls add and remove the intended row without submitting the rule", async (t) => {
  const onCreate = t.mock.fn()
  await mount(t, { onCreate, canListLabels: false })
  await click(button("新建规则"))
  const control = (name) => document.querySelector('button[aria-label="' + name + '"]')
  for (let i = 0; i < 50 && !control("添加条件"); i++) await act(async () => delay(10))
  await input(document.querySelector('[aria-label="条件 1 的值"]'), "sample")
  assert.ok(control("添加动作"))
  assert.equal(control("删除动作 1").disabled, true)
  await click(control("添加动作"))
  assert.equal(control("删除动作 2").disabled, false)
  await click(control("删除动作 1"))
  assert.equal(control("删除动作 2"), null)
  assert.equal(control("删除动作 1").disabled, true)
  assert.equal(onCreate.mock.callCount(), 0)
  await click(button("创建"))
  assert.equal(onCreate.mock.callCount(), 1)
  assert.deepEqual(onCreate.mock.calls[0].arguments[0].actions, [{ type: "star" }])
})
