// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/rule-list-cost.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { act, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { ProfileRuleList } from "../components/profile-rule-list"
import type { Mailbox, MailRule } from "./api-types"

after(() => window.close())
const stamp = "2026-01-01T00:00:00Z"
const boxes: Mailbox[] = ["work", "personal"].map((id) => ({
  id,
  userId: "owner",
  domainId: "domain",
  localPart: id,
  address: id + "@example.test",
  displayName: id,
  quotaMb: 10,
  status: "active",
  createdAt: stamp,
}))
function button(text: string) {
  const el = [...document.querySelectorAll("button")].find((b) => b.textContent === text)
  assert.ok(el && !el.disabled, text)
  return el
}
async function search(value: string) {
  const field = document.querySelector<HTMLInputElement>('input[aria-label="搜索收件规则"]')!
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value)
    field.dispatchEvent(new Event("input", { bubbles: true }))
  })
}

test("rule search reuses summaries and visible rows across paging and refresh", async (t) => {
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
  })
  // During text and mailbox filtering the enabled flag is only consumed by
  // the rendered status badge. Track it separately from summary construction.
  const rendered = new Set<number>()
  const summaries = new Set<number>()
  function makeRule(position: number, enabled = true): MailRule {
    const conditions: MailRule["conditions"] = [
      {
        field: "attachment",
        operator: "equals",
        value: position % 10 === 0 ? "invoice.pdf" : "receipt.pdf",
      },
    ]
    return {
      id: "rule-" + position,
      name: "Routing " + position,
      mailboxId: position % 3 === 0 ? "" : boxes[position % 2].id,
      get enabled() {
        rendered.add(position)
        return enabled
      },
      get conditions() {
        summaries.add(position)
        return conditions
      },
      actions: [{ type: "label", value: "Billing" }],
      matchMode: "all",
      stopProcessing: false,
      applyToExisting: true,
      createdAt: stamp,
      action: "label",
      fromContains: "",
      subjectContains: "",
    }
  }
  let items = Array.from({ length: 1001 }, (_, i) => makeRule(i + 1))
  const onDelete = async () => assert.fail("unexpected delete")
  let ms = 0
  let commits = 0
  const render = async (failed = false) =>
    act(async () =>
      root.render(
        <Profiler
          id="rules"
          onRender={(_id, _phase, cost) => {
            commits++
            ms += cost
          }}
        >
          <ProfileRuleList
            items={items}
            mailboxes={boxes}
            loading={false}
            failed={failed}
            retrying={false}
            onRetry={() => {}}
            onNew={() => {}}
            onDelete={onDelete}
            deleting={false}
          />
        </Profiler>
      )
    )
  const rows = () => [
    ...document.querySelectorAll<HTMLButtonElement>(
      'button[aria-expanded][aria-label*="规则：Routing "]'
    ),
  ]
  const range = (start: number) => Array.from({ length: 50 }, (_, i) => start + i)
  await render()
  assert.equal(rows().length, 50)
  assert.deepEqual(rendered, new Set(range(1)))
  assert.deepEqual(summaries, new Set(range(1)))
  rendered.clear()
  summaries.clear()
  ms = commits = 0
  // 首次检索建立完整索引，继续输入和重试不应重读条件。
  await search("B")
  assert.equal(summaries.size, items.length - 50)
  summaries.clear()
  for (const value of ["Bi", "Bill", "Billing"]) await search(value)
  assert.ok(document.body.textContent?.includes("显示 1,001 / 1,001 条规则"))
  await render(true)
  assert.ok(document.querySelector('[role="alert"]'))
  await render()
  assert.equal(document.querySelector('[role="alert"]'), null)
  assert.ok(commits >= 6)
  t.diagnostic(
    commits +
      " commits, " +
      ms.toFixed(2) +
      " ms, " +
      rendered.size +
      " rows and " +
      summaries.size +
      " summaries revisited"
  )
  assert.equal(rendered.size, 0)
  assert.equal(summaries.size, 0)
  await act(async () => button("下一页").click())
  assert.deepEqual(rendered, new Set(range(51)))
  rendered.clear()
  const expanded = rows()[9]
  await act(async () => expanded.click())
  assert.equal(expanded.getAttribute("aria-expanded"), "true")
  assert.deepEqual([...rendered], [60])
  rendered.clear()
  // An immutable refresh changes just one badge. Preserve the expanded sibling.
  items = items.slice()
  items[50] = makeRule(51, false)
  await render()
  assert.deepEqual([...rendered], [51])
  assert.deepEqual([...summaries], [51])
  assert.ok(document.body.textContent?.includes("停用"))
  assert.equal(rows()[9], expanded)
  assert.equal(expanded.getAttribute("aria-expanded"), "true")
  rendered.clear()
  summaries.clear()
  await search("invoice.pdf")
  assert.ok(document.body.textContent?.includes("显示 100 / 1,001 条规则"))
  assert.ok(document.body.textContent?.includes("第 1/2 页"))
  assert.equal(rows()[5], expanded)
  assert.equal(rendered.size, 45) // five existing matches on page two
  assert.equal(summaries.size, 0)
  const scope = document.querySelector<HTMLSelectElement>('select[aria-label="适用邮箱"]')!
  await act(async () => {
    scope.value = "personal"
    scope.dispatchEvent(new Event("change", { bubbles: true }))
  })
  // All multiples of ten are work-specific except global multiples of 30.
  assert.equal(rows().length, 33)
  assert.equal(rows()[1], expanded)
  assert.match(rows().at(-1)!.getAttribute("aria-label")!, /Routing 990$/)
  assert.ok(document.body.textContent?.includes("#990"))
  assert.equal(summaries.size, 0)
})
