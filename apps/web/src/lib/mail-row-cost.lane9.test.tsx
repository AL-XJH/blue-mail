// node --import ./scripts/dom/setup.mjs --test src/lib/mail-row-cost.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { act, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient } from "@tanstack/react-query"
import { MessageRows } from "../components/mail-message-row"
import type { MailMessage } from "./api-types"
import { applyOptimisticMailFlag, confirmMailStar } from "./mail-message-cache"
import { toggleMailSelection, type MailSelection } from "./mail-selection"

after(() => window.close())

function message(i: number): MailMessage {
  const id = "mail-" + i
  return {
    id,
    mailboxId: "box",
    folderId: "drafts",
    folder: "Drafts",
    messageUid: id,
    imapUid: i + 1,
    imapModseq: 1,
    messageId: "<" + id + "@example.test>",
    subject: "Review " + i,
    from: "author@example.test",
    to: ["reader@example.test"],
    cc: [],
    sentAt: "2026-01-01T00:00:00Z",
    receivedAt: "2026-01-01T00:00:00Z",
    snippet: "Review document",
    isRead: false,
    isStarred: false,
    hasAttachments: false,
    sizeBytes: 512,
  }
}

for (const compact of [false, true]) {
  test(
    (compact ? "compact" : "desktop") +
      " rows isolate selection, scheduling and optimistic cache updates",
    async (t) => {
      const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
      const root = createRoot(document.getElementById("root")!)
      t.after(async () => {
        await act(async () => root.unmount())
        client.clear()
      })
      const key = ["messages", "box", "Drafts"]
      const items = Array.from({ length: 50 }, (_, i) => message(i))
      const data = { pages: [{ items }], pageParams: [""] }
      client.setQueryData(key, data)
      const visible = new Set(items.map((m) => m.id))
      const touched = new Set<string>()
      // A subject is used by both row layouts for accessible and visible text.
      // Observe distinct rows evaluating that text, preserving React Query identities
      // and avoiding any dependence on how many times one row reads its subject.
      const observed = new WeakMap<MailMessage, MailMessage>()
      function observe(row: MailMessage) {
        let tracked = observed.get(row)
        if (!tracked) {
          tracked = new Proxy(row, {
            get(target, key, receiver) {
              if (key === "subject") touched.add(target.id)
              return Reflect.get(target, key, receiver)
            },
          })
          observed.set(row, tracked)
        }
        return tracked
      }
      let selection: MailSelection = { ids: [] }
      let active = "mail-0"
      const scheduled = new Set<string>()
      let lastHandler = ""
      let rollback: () => void = () => assert.fail("missing star mutation")
      async function render(step: string, expected: string[]) {
        const rows = client.getQueryData<typeof data>(key)!.pages[0].items.map(observe)
        touched.clear()
        let duration = 0
        await act(async () =>
          root.render(
            <Profiler
              id="list"
              onRender={(_id, _phase, ms) => {
                duration += ms
              }}
            >
              <MessageRows
                messages={rows}
                compact={compact}
                selectedId={active}
                selectedIds={selection.ids}
                canOrganize
                scheduledDraftIds={new Set(scheduled)}
                onSelect={(id) => {
                  lastHandler = step
                  active = id
                }}
                onToggleSelected={(id, checked, extend) => {
                  selection = toggleMailSelection(selection, visible, id, checked, extend)
                }}
                onStar={(row) => {
                  lastHandler = step
                  rollback = applyOptimisticMailFlag(
                    client,
                    row.id,
                    "isStarred",
                    !row.isStarred,
                    new WeakMap()
                  )
                }}
                onLongPressMenu={() => assert.fail("unexpected menu")}
                onContextMenu={() => assert.fail("unexpected menu")}
              />
            </Profiler>
          )
        )
        t.diagnostic(
          step + ": " + touched.size + " rows, " + duration.toFixed(2) + " ms React render time"
        )
        assert.deepEqual(touched, new Set(expected), step)
      }
      function row(i: number) {
        const node = document.querySelector<HTMLElement>('[data-mail-row-id="mail-' + i + '"]')
        assert.ok(node)
        return node
      }
      function star() {
        const button = row(17).querySelector<HTMLButtonElement>("button.mail-star-hover")
        assert.ok(button)
        return button
      }
      await render("mount", [...visible])
      assert.equal(document.querySelectorAll("[data-mail-row-id]").length, items.length)
      await render("new callbacks", [])
      await act(async () => row(7).click())
      assert.equal(lastHandler, "new callbacks")
      await render("change active row", ["mail-0", "mail-7"])
      await act(async () => {
        row(7).dispatchEvent(new window.KeyboardEvent("keydown", { key: "x", bubbles: true }))
      })
      await render("keyboard selection", ["mail-7"])
      await act(async () => {
        row(10).dispatchEvent(new window.MouseEvent("click", { shiftKey: true, bubbles: true }))
      })
      await render("extend selection", ["mail-8", "mail-9", "mail-10"])
      assert.deepEqual(selection.ids, ["mail-7", "mail-8", "mail-9", "mail-10"])
      assert.equal(document.querySelectorAll('[role="checkbox"][aria-checked="true"]').length, 4)
      scheduled.add("mail-20")
      await render("schedule draft", ["mail-20"])
      assert.ok(row(20).textContent?.includes("已定时"))
      await act(async () => star().click())
      assert.equal(lastHandler, "schedule draft")
      await render("optimistic star", ["mail-17"])
      assert.equal(star().getAttribute("aria-label"), "取消星标")
      await confirmMailStar(client, "mail-18", true, () => true)
      rollback()
      await render("rollback with concurrent confirmation", ["mail-17", "mail-18"])
      assert.equal(star().getAttribute("aria-label"), "添加星标")
      assert.ok(row(18).querySelector('[aria-label="取消星标"]'))
      await confirmMailStar(client, "mail-18", true, () => true)
      await render("replayed confirmation", [])
    }
  )
}
