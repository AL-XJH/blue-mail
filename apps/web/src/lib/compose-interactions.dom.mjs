// Run with the optional jsdom dependency from scripts/README.md:
// NODE_PATH="$dom_deps/node_modules" node --test src/lib/compose-interactions.dom.mjs
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { button, click, input } from "../../scripts/dom/setup.mjs"
import { act, createElement as h, useState } from "react"
import { createRoot } from "react-dom/client"

const { RecipientInput } = await import("@/components/recipient-input")
const { MailBodyComposer } = await import("@/components/mail-body-composer")
const { renameDraftFile } = await import("@/lib/draft-file-name")

globalThis.DOMParser = window.DOMParser
window.HTMLElement.prototype.scrollIntoView = () => {}
after(() => window.close())

async function mount(t, element) {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  await act(async () => root.render(element))
}

function key(element, key, options = {}) {
  return act(async () => {
    element.dispatchEvent(
      new window.KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...options })
    )
  })
}

test("selecting a suggestion by keyboard changes only the middle address and restores the caret", async (t) => {
  const contacts = [
    { id: "a", name: "Alice", email: "alice@example.org" },
    { id: "b", name: "Alina", email: "alina@example.org" },
    { id: "c", name: "Ali", email: "last@example.org" },
  ]
  function Header() {
    const [value, setValue] = useState("first@example.org, ali, last@example.org")
    return h(RecipientInput, { contacts, value, onChange: setValue })
  }
  await mount(t, h(Header))
  const field = document.querySelector('[role="combobox"]')
  const select = (start, end) =>
    act(async () => {
      field.focus()
      field.setSelectionRange(start, end)
      document.dispatchEvent(new Event("selectionchange"))
    })
  const end = field.value.indexOf("ali") + 3
  await select(0, end)
  assert.equal(field.getAttribute("aria-expanded"), "false")
  await select(end, end)
  assert.equal(document.querySelectorAll('[role="option"]').length, 2)
  await key(field, "ArrowDown")
  await key(field, "Enter", { isComposing: true })
  assert.equal(field.selectionStart, end)
  await key(field, "Enter")
  assert.equal(field.value, "first@example.org, Alina <alina@example.org>, last@example.org")
  assert.equal(field.value.slice(field.selectionStart), ", last@example.org")
  assert.equal(field.getAttribute("aria-expanded"), "false")
})

test("composer previews local text, searches it and renames the attachment without submitting mail", async (t) => {
  let submissions = 0
  let edits = 0
  const file = new File(["Alpha <b>test</b> Alpha"], "notes.txt", { type: "text/plain" })
  function Composer() {
    const [files, setFiles] = useState([file])
    return h(
      "form",
      {
        onSubmit: (event) => {
          event.preventDefault()
          submissions++
        },
      },
      h(MailBodyComposer, {
        defaultValue: "",
        files,
        missingAttachments: [],
        signatureText: "",
        maxAttachmentText: "25 MB",
        onChange: () => {},
        onRenameFile: (index, current, name) => {
          const next = renameDraftFile(files, index, current, name)
          if (!next) return false
          setFiles(next)
          edits++
          return true
        },
      })
    )
  }
  await mount(t, h(Composer))
  const byLabel = (label) => document.querySelector('[aria-label="' + label + '"]')
  await click(byLabel("预览附件 notes.txt"))
  assert.equal(document.querySelector("pre").textContent, "Alpha <b>test</b> Alpha")
  assert.equal(document.querySelector("pre b"), null)
  const search = byLabel("在附件中查找")
  await act(async () => search.focus())
  await input(search, "alpha")
  await key(search, "Enter")
  assert.equal(document.querySelector("mark").previousSibling.textContent, "Alpha <b>test</b> ")
  await key(search, "Escape")
  assert.equal(search.value, "")
  assert.ok(document.querySelector('[role="dialog"]'))
  await key(search, "Escape")
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(edits, 0)
  await click(byLabel("重命名附件 notes.txt"))
  const name = document.querySelector('[role="dialog"] input')
  await t.waitFor(() => {
    assert.equal(name.value.slice(name.selectionStart, name.selectionEnd), "notes")
  })
  await input(name, "test.html")
  assert.ok(button("重命名").disabled)
  await input(name, "新版.txt")
  await click(button("重命名"))
  assert.ok(byLabel("预览附件 新版.txt"))
  assert.equal(file.name, "notes.txt")
  assert.equal(edits, 1)
  assert.equal(submissions, 0)
})

const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query")
const { ComposeDialog } = await import("@/components/mail-compose-dialog")
const { api } = await import("@/lib/api")
const { ApiError } = await import("@/lib/ui-errors")
globalThis.FileReader = window.FileReader

for (const linked of [false, true]) {
  test(
    "413 on draft save rechecks schedules and " +
      (linked ? "protects the newly scheduled draft" : "keeps unsaved files in the editor"),
    async (t) => {
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: Infinity } },
      })
      t.after(() => client.clear())
      const requests = []
      let checks = 0
      t.mock.method(api, "publicSettings", async () => ({}))
      t.mock.method(api, "scheduledSends", async () => {
        checks++
        return {
          items:
            linked && checks === 2
              ? [{ mailboxId: "box", draftId: "draft", status: "pending" }]
              : [],
        }
      })
      t.mock.method(api, "saveDraft", async (payload, id) => {
        requests.push({ payload, id })
        if (payload.attachments) throw new ApiError(413, "too large")
        return {
          id,
          folder: "Drafts",
          mailboxId: "box",
          imapModseq: 6,
          subject: payload.subject,
          bodyText: payload.text,
          to: [],
          cc: [],
        }
      })
      await mount(
        t,
        h(
          QueryClientProvider,
          { client },
          h(ComposeDialog, {
            mailbox: { id: "box", address: "user@example.org" },
            draft: {
              key: "edit",
              id: "draft",
              mailboxId: "box",
              imapModseq: 5,
              subject: "Original draft",
              files: [],
            },
            open: true,
            canSend: true,
            canManageDrafts: true,
            canSchedule: true,
            canUseContacts: false,
            canManageSignatures: false,
            onOpenChange: () => {},
            onSent: () => {},
          })
        )
      )
      const picker = document.querySelector("input[type=file][multiple]")
      Object.defineProperty(picker, "files", {
        value: [new window.File(["data"], "test.txt", { type: "text/plain" })],
      })
      await act(async () => picker.dispatchEvent(new Event("change", { bubbles: true })))
      assert.ok(document.querySelector('[aria-label="移除附件 test.txt"]'))
      await input(document.querySelector('input[name="subject"]'), "Keep my text")
      await click(button("存草稿"))
      await act(async () => {
        await t.waitFor(() => {
          assert.equal(checks, 2)
          assert.equal(requests.length, linked ? 1 : 2)
        }, { interval: 10, timeout: 2000 })
      })
      assert.equal(checks, 2)
      assert.equal(requests.length, linked ? 1 : 2)
      for (const { payload, id } of requests) {
        assert.equal(id, "draft")
        assert.equal(payload.subject, "Keep my text")
        assert.equal(payload.baseModseq, 5)
      }
      assert.equal(requests[0].payload.attachments[0].contentBase64, "ZGF0YQ==")
      assert.ok(document.querySelector('[aria-label="移除附件 test.txt"]'))
      if (linked) {
        assert.ok(button("另存草稿"))
      } else {
        assert.equal("attachments" in requests[1].payload, false)
        assert.ok(button("重试保存"))
        assert.ok(document.body.textContent.includes("附件修改未保存"))
        const leave = new Event("beforeunload", { cancelable: true })
        window.dispatchEvent(leave)
        assert.equal(leave.defaultPrevented, true)
      }
    }
  )
}

test("a preloaded attachment over the sender limit is flagged before send and again after undo", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  t.after(() => client.clear())
  t.mock.method(api, "publicSettings", async () => ({}))
  const file = new File([new Uint8Array(1024 * 1024 + 1)], "large.bin")
  await mount(
    t,
    h(
      QueryClientProvider,
      { client },
      h(ComposeDialog, {
        mailbox: { id: "box", address: "user@example.org" },
        limits: { maxAttachmentMb: 1 },
        draft: { key: "forward", files: [file] },
        open: true,
        canSend: true,
        canManageDrafts: false,
        canSchedule: false,
        canUseContacts: false,
        canManageSignatures: false,
        onOpenChange: () => {},
        onSent: () => {},
      })
    )
  )
  const warning = () => document.body.textContent.includes("超过单件上限")
  assert.ok(document.body.textContent.includes("· 超限"))
  await act(async () => {
    await new Promise((resolve) => window.setTimeout(resolve, 420))
  })
  assert.ok(warning())
  await click(document.querySelector('[aria-label="移除附件 large.bin"]'))
  assert.equal(warning(), false)
  await click(button("撤销移除"))
  assert.ok(document.body.textContent.includes("· 超限"))
})
