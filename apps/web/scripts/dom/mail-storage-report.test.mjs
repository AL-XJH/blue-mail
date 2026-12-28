import assert from "node:assert/strict"
import { test } from "node:test"
import { click, button, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

const { MailStorageReport } = await import("@/components/mail-storage-report")
const { storagePeriod } = await import("@/lib/mail-storage-analysis")
const period = storagePeriod(7, new Date(2026, 11, 21))
const row = (sender, bytes, folder = "Inbox", received = period.start) => ({
  sender,
  bytes,
  folder,
  received,
})
const group = (name) =>
  [...document.querySelectorAll("button")].find(
    (b) => b.querySelector("bdi") && b.textContent.startsWith(name)
  )
const select = () => document.querySelector('[aria-label="查看各期明细"]')

async function mount(t, rows, complete = true, range = period) {
  const container = document.getElementById("root")
  const root = createRoot(container)
  t.after(async () => act(async () => root.unmount()))
  await act(async () => root.render(h(MailStorageReport, { rows, complete, period: range })))
  return container
}

test("ranking, comparison and accessible day details all follow the selected metric and filters", async (t) => {
  const root = await mount(t, [
    row("a@example.org", 42),
    row("b@example.org", 1),
    row("b@example.org", 2, "Sent", period.end - 1),
    row("a@example.org", 15, "Inbox", period.previous),
  ])
  assert.match(root.textContent, /3 封 · 45 B/)
  assert.match(root.textContent, /用量增加 30 B（200%）/)
  assert.equal(root.querySelector("bdi").textContent, "a@example.org")
  assert.equal(select().options.length, 7)
  assert.match(select().selectedOptions[0].textContent, /2 封 · 43 B（峰值）/)
  await click(root.querySelectorAll("button[title]")[6])
  assert.equal(select().selectedIndex, 6)
  await act(async () => {
    select().selectedIndex = 1
    select().dispatchEvent(new Event("change", { bubbles: true }))
  })
  assert.equal(root.querySelectorAll("button[title]")[1].getAttribute("aria-pressed"), "true")
  await click(button("按封数"))
  assert.match(root.textContent, /封数增加 2 封（200%）/)
  assert.equal(root.querySelector("bdi").textContent, "b@example.org")
  await click(group("b@example.org"))
  assert.equal(button("文件夹排名").getAttribute("aria-pressed"), "true")
  assert.match(group("已发送").textContent, /50%/)
  await click(group("已发送"))
  assert.match(root.textContent, /封数增加 1 封/)
  assert.doesNotMatch(root.textContent, /NaN|Infinity/)
  assert.match(select().options[0].textContent, /0 封/)
  await click(root.querySelector('[aria-label="移除筛选 已发送"]'))
  await click(root.querySelector('[aria-label="移除筛选 b@example.org"]'))
  assert.match(root.textContent, /3 封 · 45 B/)
})

test("partial rankings can be paged and searched without changing share denominators or showing comparisons", async (t) => {
  const root = await mount(
    t,
    Array.from({ length: 10 }, (_, i) => row(i + "@example.org", 10)),
    false
  )
  assert.doesNotMatch(root.textContent, /前 7 天/)
  assert.equal(root.querySelectorAll("bdi").length, 6)
  await click(button("下一页"))
  assert.equal(root.querySelectorAll("bdi").length, 4)
  const search = root.querySelector('input[type="search"]')
  await input(search, " 1@EXAMPLE ")
  assert.equal(root.querySelectorAll("bdi").length, 1)
  assert.match(group("1@example.org").textContent, /10%/)
  await input(search, "absent")
  assert.match(root.textContent, /没有匹配项/)
  await input(search, "")
  assert.equal(root.querySelectorAll("bdi").length, 6)
})

test("all-time trends account for older mail and zero sizes", async (t) => {
  const range = storagePeriod("all", new Date(2026, 11, 21))
  const root = await mount(t, [row("", 0, "Archive", range.buckets[0] - 1)], true, range)
  assert.equal(select().options.length, 12)
  assert.match(root.textContent, /更早的邮件已计入排名，共 1 封 · 0 B/)
  assert.doesNotMatch(root.textContent, /NaN|Infinity|峰值/)
  await click(group("未知发件人"))
  assert.ok(group("归档"))
})
