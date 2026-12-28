// With the optional jsdom setup in scripts/README.md, run from apps/web using
// node --import ./scripts/dom/setup.mjs --test src/lib/attachment-reader.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test, type TestContext } from "node:test"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MessageAttachments } from "../components/mail-attachment"
import type { Attachment } from "./api-types"

window.HTMLElement.prototype.scrollIntoView = () => {}
after(() => window.close())

const file: Attachment = {
  id: "part-1",
  messageId: "letter",
  filename: "计划 Ｑ４.txt",
  contentType: "text/plain; charset=utf-8",
  sizeBytes: 5,
  createdAt: "2026-01-01T00:00:00Z",
}

function reader(t: TestContext, attachments: Attachment[]) {
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
  })
  return async (allowed: boolean, externalAccountId?: string) => {
    await act(async () =>
      root.render(
        <MessageAttachments
          id={file.messageId}
          attachments={attachments}
          allowed={allowed}
          externalAccountId={externalAccountId}
          storedLocally={!externalAccountId}
        />
      )
    )
  }
}

function download(body: BodyInit) {
  return new Response(body, { headers: { "Content-Disposition": "attachment" } })
}

function button(label: string) {
  const found = [...document.querySelectorAll("button")].find(
    (node) =>
      !node.closest("[hidden]") &&
      (node.textContent === label || node.getAttribute("aria-label") === label)
  )
  assert.ok(found, "button: " + label)
  return found
}

async function click(label: string) {
  const target = button(label)
  assert.equal(target.disabled, false)
  await act(async () => target.click())
}

async function input(node: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(node, value)
    node.dispatchEvent(new Event("input", { bubbles: true }))
  })
}

async function key(node: Element, key: string, options: KeyboardEventInit = {}) {
  const event = new window.KeyboardEvent("keydown", {
    key,
    bubbles: true,
    cancelable: true,
    ...options,
  })
  await act(async () => {
    node.dispatchEvent(event)
  })
  return event.defaultPrevented
}

test("filter to a valid file, retry a short transfer and search the decoded text without refetching", async (t) => {
  const text = "İ 计划 Q4 <b>q4</b> Q4"
  const bytes = Buffer.from("\ufeff" + text, "utf16le")
  const render = reader(t, [
    { ...file, id: "q3", filename: "计划 Q3.txt" },
    { ...file, sizeBytes: bytes.byteLength },
    { ...file, id: "wrong", messageId: "other" },
    { ...file, id: "dup" },
    { ...file, id: "dup", filename: "duplicate.txt" },
  ])
  const requests: string[] = []
  t.mock.method(globalThis, "fetch", async (path: string) => {
    requests.push(path)
    return download(requests.length === 1 ? bytes.subarray(0, 4) : bytes)
  })
  await render(true)
  const filter = document.querySelector<HTMLInputElement>('[role="searchbox"]')!
  await input(filter, "q4  计划")
  assert.equal(document.querySelector('[role="status"]')?.textContent, "1 / 2 个附件")
  assert.match(document.body.textContent!, /3 个附件信息异常/)
  assert.deepEqual(
    [...document.querySelectorAll("a[download]")]
      .filter((a) => !a.closest("[hidden]"))
      .map((a) => a.getAttribute("href")),
    ["/api/mail/attachments/part-1"]
  )
  assert.equal(requests.length, 0)
  await click("预览")
  assert.match(document.querySelector('[role="alert"]')?.textContent ?? "", /附件大小与记录不符/)
  assert.equal(document.querySelector("pre"), null)
  await click("重试")
  const dialog = document.querySelector('[role="dialog"]')!
  const preview = dialog.querySelector("pre")!
  assert.equal(preview.textContent, text)
  assert.equal(preview.querySelector("b"), null)
  assert.equal(await key(preview, "f", { ctrlKey: true }), true)
  const search = dialog.querySelector<HTMLInputElement>('input[type="search"]')!
  assert.ok(document.activeElement === search)
  await input(search, "Q4")
  const match = (position: string, token: string) => {
    assert.equal(dialog.querySelector('[role="status"]')?.textContent, position)
    assert.equal(preview.querySelector("mark")?.textContent, token)
    assert.equal(preview.textContent, text)
  }
  match("1 / 3", "Q4")
  await key(search, "Enter", { isComposing: true })
  match("1 / 3", "Q4")
  await key(search, "Enter")
  match("2 / 3", "q4")
  await click("区分大小写")
  match("1 / 2", "Q4")
  await key(search, "Enter", { shiftKey: true })
  match("2 / 2", "Q4")
  await key(search, "Escape")
  assert.equal(search.value, "")
  assert.equal(preview.querySelector("mark"), null)
  assert.ok(dialog.isConnected)
  await key(search, "Escape")
  assert.ok(!dialog.isConnected)
  assert.equal(filter.value, "q4  计划")
  await key(filter, "Escape")
  assert.equal(filter.value, "")
  assert.equal(document.querySelector('[role="status"]')?.textContent, "2 / 2 个附件")
  assert.deepEqual(requests, Array(2).fill("/api/mail/attachments/part-1"))
})

test("revoking attachment access closes a pending preview and restoring it requires a fresh click", async (t) => {
  const render = reader(t, [file])
  let finish!: (value: Response) => void
  const pending = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const signals: AbortSignal[] = []
  t.mock.method(globalThis, "fetch", async (_path: string, init: RequestInit) => {
    signals.push(init.signal!)
    return signals.length === 1 ? pending : download("fresh")
  })
  t.after(() => finish(download("stale")))
  await render(true)
  await click("预览")
  assert.equal(signals[0].aborted, false)
  await render(false)
  assert.equal(signals[0].aborted, true)
  assert.equal(document.querySelector('[role="dialog"],a[download],button'), null)
  await render(true)
  assert.equal(signals.length, 1)
  assert.equal(document.querySelector('[role="dialog"]'), null)
  await click("预览")
  assert.equal(document.querySelector("pre")?.textContent, "fresh")
  await act(async () => {
    finish(download("stale"))
  })
  assert.equal(document.querySelector("pre")?.textContent, "fresh")
  assert.equal(signals.length, 2)
  await render(false)
  assert.equal(document.querySelector('pre,[role="dialog"],a[download]'), null)
})

test("switching IMAP accounts with matching part IDs releases the old PDF and reads the new account on demand", async (t) => {
  const render = reader(t, [
    { ...file, filename: "report.pdf", contentType: "application/pdf", sizeBytes: 1024 },
  ])
  const requests: string[] = []
  const blobs: Blob[] = []
  const revoked: string[] = []
  t.mock.method(globalThis, "fetch", async (path: string) => {
    requests.push(path)
    // IMAP reports an encoded size. The decoded response is much shorter.
    return download("%PDF-1.4\naccount " + requests.length + "\n%%EOF")
  })
  t.mock.method(URL, "createObjectURL", (blob: Blob) => "blob:preview-" + blobs.push(blob))
  t.mock.method(URL, "revokeObjectURL", (url: string) => {
    revoked.push(url)
  })
  await render(true, "first")
  await click("预览")
  assert.equal(document.querySelector("iframe")?.getAttribute("src"), "blob:preview-1")
  await render(true, "second")
  assert.deepEqual(revoked, ["blob:preview-1"])
  assert.equal(document.querySelector('iframe,[role="dialog"]'), null)
  assert.equal(requests.length, 1)
  await click("预览")
  assert.deepEqual(
    requests,
    ["first", "second"].map(
      (account) => "/api/mail/external-accounts/" + account + "/attachments/letter/part-1"
    )
  )
  assert.equal(document.querySelector("iframe")?.getAttribute("src"), "blob:preview-2")
  assert.equal(blobs[1].type, "application/pdf")
  assert.match(await blobs[1].text(), /account 2/)
  await click("关闭")
  assert.deepEqual(revoked, ["blob:preview-1", "blob:preview-2"])
})
