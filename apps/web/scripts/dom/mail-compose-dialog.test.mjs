import { test } from "node:test"
import { registerHooks } from "node:module"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

for (const key of [
  "DOMParser",
  "FileReader",
  "FormData",
  "HTMLOptionElement",
  "HTMLButtonElement",
  "HTMLCollection",
  "HTMLImageElement",
  "HTMLDivElement",
  "HTMLAnchorElement",
  "KeyboardEvent",
  "MouseEvent",
  "Range",
  "HTMLFormElement",
  "HTMLTextAreaElement",
  "HTMLSelectElement",
  "NodeList",
])
  globalThis[key] = window[key]
Range.prototype.getClientRects = () => []
Range.prototype.getBoundingClientRect = () => new DOMRect()
const { ComposeDialog } = await import("@/components/mail-compose-dialog")
const { api } = await import("@/lib/api")
const { startAuthSession } = await import("@/lib/auth-session")
const { ApiError } = await import("@/lib/ui-errors")
const { useToasts } = await import("@/hooks/use-toast")

async function openComposer(t, overrides = {}) {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: Infinity },
      mutations: { gcTime: Infinity },
    },
  })
  const root = createRoot(document.getElementById("root"))
  const timers = new Map()
  const setTimer = window.setTimeout.bind(window)
  const clearTimer = window.clearTimeout.bind(window)
  t.mock.method(window, "setTimeout", (fn, delay, ...args) => {
    if (delay !== 5000 && delay !== 15000) return setTimer(fn, delay, ...args)
    const id = Symbol()
    timers.set(id, fn)
    return id
  })
  t.mock.method(window, "clearTimeout", (id) => {
    if (!timers.delete(id) && typeof id !== "symbol") clearTimer(id)
  })
  t.mock.method(api, "publicSettings", async () => ({}))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const props = {
    mailbox: { id: "box", address: "me@example.org" },
    open: true,
    canSend: true,
    canManageDrafts: true,
    canSchedule: false,
    canManageSignatures: false,
    canUseContacts: false,
    onOpenChange: t.mock.fn(),
    onSent: t.mock.fn(),
    ...overrides,
  }
  const rerender = (changes) =>
    act(async () =>
      root.render(
        createElement(
          QueryClientProvider,
          { client },
          createElement(ComposeDialog, { ...props, ...changes })
        )
      )
    )
  await rerender()
  const runTimers = () =>
    act(async () => {
      for (const [id, fn] of [...timers]) if (timers.delete(id)) fn()
    })
  return {
    props,
    client,
    runTimers,
    rerender,
    subject: document.querySelector('input[name="subject"]'),
  }
}

test("the schedule form loads on demand, preserves the draft on failure, and restores focus", async (t) => {
  let loads = 0
  const hook = registerHooks({
    resolve(specifier, context, next) {
      if (specifier === "@/lib/compose-schedule-form" && ++loads === 1) {
        throw new Error("schedule chunk unavailable")
      }
      return next(specifier, context)
    },
  })
  t.after(() => hook.deregister())
  const schedule = t.mock.method(api, "scheduleSend", async () => {
    assert.fail("opening or closing the form must not schedule a message")
  })
  const { subject } = await openComposer(t, {
    canSchedule: true,
    draft: { key: "schedule-form", to: "a@example.org", text: "body" },
  })
  await input(subject, "edited subject")
  assert.equal(loads, 0)
  const trigger = button("定时")
  const dialog = () =>
    document.querySelector(
      '[role="dialog"]:has(#schedule-send-at), [role="dialog"]:has([role="alert"])'
    )
  trigger.focus()
  await click(trigger)
  assert.equal(loads, 1)
  assert.ok(dialog().querySelector('[role="alert"]'))
  assert.equal(subject.value, "edited subject")
  await click([...dialog().querySelectorAll("button")].find((node) => node.textContent === "关闭"))
  await act(async () => new Promise((resolve) => setTimeout(resolve, 0)))
  assert.equal(document.activeElement, trigger)
  await click(trigger)
  assert.ok(document.getElementById("schedule-send-at"))
  await click(button("2 小时后"))
  assert.equal(button("2 小时后").getAttribute("aria-pressed"), "true")
  await click([...dialog().querySelectorAll("button")].find((node) => node.textContent === "取消"))
  await act(async () => new Promise((resolve) => setTimeout(resolve, 0)))
  assert.equal(document.activeElement, trigger)
  await click(trigger)
  assert.equal(button("2 小时后").getAttribute("aria-pressed"), "false")
  assert.equal(schedule.mock.callCount(), 0)
})

test("failed close cannot silently retry an autosave under the discard dialog", async (t) => {
  const save = t.mock.method(api, "saveDraft", async () => {
    throw new ApiError(429, "busy")
  })
  const { subject, runTimers, props } = await openComposer(t)
  await input(subject, "edited")
  await click(button("取消"))
  assert.ok(button("仍然关闭"))
  assert.equal(save.mock.callCount(), 1)
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  await click(button("仍然关闭"))
  assert.deepEqual(props.onOpenChange.mock.calls[0].arguments, [false])
})

for (const discard of [true, false]) {
  test("restoring draft permission waits for the discard decision, discard=" + discard, async (t) => {
    const save = t.mock.method(api, "saveDraft", async (payload) => ({
      ...payload,
      id: "saved",
      folder: "Drafts",
      imapModseq: 1,
      bodyText: payload.text,
    }))
    const { props, subject, rerender, runTimers } = await openComposer(t, { canManageDrafts: false })
    await input(subject, "unsaved")
    await click(button("取消"))
    const confirm = button("仍然关闭")
    assert.ok(confirm)
    await rerender({ canManageDrafts: true })
    await runTimers()
    assert.equal(save.mock.callCount(), 0)
    assert.ok(unloadBlocked())
    const cancel = [...confirm.closest("form").querySelectorAll("button")].find(
      (item) => item.textContent === "取消"
    )
    await click(discard ? confirm : cancel)
    await runTimers()
    assert.equal(props.onOpenChange.mock.callCount(), Number(discard))
    assert.equal(save.mock.callCount(), Number(!discard))
    if (!discard) {
      assert.equal(save.mock.calls[0].arguments[0].subject, "unsaved")
      assert.equal(unloadBlocked(), false)
    }
  })
}

test("slow manual save consumes old timers while later edits still schedule a follow-up", async (t) => {
  const gate = Promise.withResolvers()
  const saved = []
  t.mock.method(api, "saveDraft", async (payload, id) => {
    saved.push([payload.subject, id, payload.baseModseq])
    if (!id) await gate.promise
    return {
      ...payload,
      id: "draft",
      folder: "Drafts",
      imapModseq: saved.length,
      bodyText: payload.text,
    }
  })
  const { subject, runTimers } = await openComposer(t)
  await input(subject, "first")
  await click(button("存草稿"))
  await runTimers()
  assert.deepEqual(saved, [["first", undefined, undefined]])
  await input(subject, "second")
  await runTimers()
  await act(async () => gate.resolve())
  assert.deepEqual(saved, [
    ["first", undefined, undefined],
    ["second", "draft", 1],
  ])
  await input(subject, "third")
  await runTimers()
  assert.deepEqual(saved.at(-1), ["third", "draft", 2])
  assert.equal(saved.length, 3)
})

function unloadBlocked() {
  const event = new Event("beforeunload", { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}

test("an unsaved message stays protected until the send receipt is confirmed", async (t) => {
  const gate = Promise.withResolvers()
  const send = t.mock.method(api, "send", async (payload) => {
    await gate.promise
    return { ...payload, id: "sent", folder: "Sent", bodyText: payload.text }
  })
  const { subject, props } = await openComposer(t, {
    draft: { key: "prefill", to: "a@example.org", text: "message" },
  })
  await input(subject, "new subject")
  assert.ok(unloadBlocked())
  await click(button("发送"))
  assert.equal(send.mock.callCount(), 1)
  assert.ok(unloadBlocked())
  await act(async () => gate.resolve())
  assert.equal(props.onSent.mock.callCount(), 1)
  assert.equal(unloadBlocked(), false)
})

test("partial separate delivery still warns during the last request and releases after failed-send autosave", async (t) => {
  const gate = Promise.withResolvers()
  const send = t.mock.method(api, "send", async (payload) => {
    if (payload.to[0] === "b@example.org") await gate.promise
    return { ...payload, id: "sent", folder: "Sent", bodyText: payload.text }
  })
  t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: "draft",
    folder: "Drafts",
    imapModseq: 1,
    bodyText: payload.text,
  }))
  const { subject, props } = await openComposer(t, {
    draft: { key: "prefill", to: "a@example.org,b@example.org", text: "message" },
  })
  await input(subject, "subject")
  await click(document.getElementById("compose-send-separately"))
  await click(button("发送"))
  assert.equal(send.mock.callCount(), 2)
  assert.equal(unloadBlocked(), true)
  await act(async () => gate.reject(new ApiError(429, "busy")))
  assert.equal(props.onSent.mock.callCount(), 0)
  assert.equal(unloadBlocked(), false)
})

test("forwarding a MIME parameter with commas preserves the actual file bytes", async (t) => {
  const file = new window.File(["hello"], "a,b.txt", { type: 'text/plain;name="a,b.txt"' })
  const posted = Promise.withResolvers()
  t.mock.method(api, "send", async (payload) => {
    posted.resolve(payload)
    return {
      ...payload,
      id: "sent",
      folder: "Sent",
      bodyText: payload.text,
      hasAttachments: true,
      attachments: [{ id: "a", messageId: "sent", filename: file.name, sizeBytes: file.size }],
    }
  })
  const { props } = await openComposer(t, {
    draft: { key: "forward", to: "a@example.org", subject: "note", text: "message", files: [file] },
  })
  await act(async () => {
    button("发送").click()
    await posted.promise
  })
  const payload = await posted.promise
  assert.deepEqual(payload.attachments, [
    { filename: file.name, contentType: file.type, contentBase64: btoa("hello") },
  ])
  assert.equal(props.onSent.mock.callCount(), 1)
})

test("a reader abort unblocks the composer without uploading a partial file", async (t) => {
  const file = new window.File(["hello"], "a.txt")
  const send = t.mock.method(api, "send", async () => assert.fail())
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: "d",
    folder: "Drafts",
    imapModseq: 1,
    bodyText: payload.text,
  }))
  const read = t.mock.method(window.FileReader.prototype, "readAsDataURL", function () {
    this.dispatchEvent(new Event("abort"))
  })
  await openComposer(t, {
    draft: { key: "forward", to: "a@example.org", subject: "note", text: "message", files: [file] },
  })
  await click(button("发送"))
  assert.equal(send.mock.callCount(), 0)
  assert.equal(button("发送").disabled, false)
  assert.equal(save.mock.callCount(), 1)
  assert.equal(save.mock.calls[0].arguments[0].attachments, undefined)
  assert.ok(button("重试保存"))
  assert.ok(unloadBlocked())
  await click(button("重试保存"))
  assert.equal(read.mock.callCount(), 3)
  await click(button("取消"))
  assert.ok(button("仍然关闭"))
  assert.equal(save.mock.callCount(), 1, "the body is already saved, only retry the file")
})

test("a forwarded attachment rejected by the server stays dirty until an explicit retry uploads it", async (t) => {
  const file = new window.File(["hello"], "note.txt")
  const fallback = Promise.withResolvers()
  const rejected = Promise.withResolvers()
  const retry = Promise.withResolvers()
  let overLimit = true
  const save = t.mock.method(api, "saveDraft", async (payload, id) => {
    if (overLimit && payload.attachments) {
      if (id) rejected.resolve()
      throw new ApiError(413, "too large")
    }
    if (!id) fallback.resolve()
    else retry.resolve()
    return {
      ...payload,
      id: "draft",
      folder: "Drafts",
      imapModseq: id ? 2 : 1,
      bodyText: payload.text,
      attachments: id
        ? [{ id: "file", messageId: "draft", sizeBytes: 5, filename: file.name }]
        : [],
    }
  })
  await openComposer(t, {
    draft: { key: "forward", subject: "subject", text: "body", files: [file] },
  })
  await act(async () => {
    button("存草稿").click()
    await fallback.promise
  })
  assert.equal(save.mock.callCount(), 2)
  assert.equal(save.mock.calls[1].arguments[0].attachments, undefined)
  assert.ok(unloadBlocked())
  await act(async () => {
    button("重试保存").click()
    await rejected.promise
  })
  assert.equal(save.mock.callCount(), 3, "no second body-only write after another 413")
  assert.ok(unloadBlocked())
  overLimit = false
  await act(async () => {
    button("重试保存").click()
    await retry.promise
  })
  const [payload, id] = save.mock.calls[3].arguments
  assert.equal(id, "draft")
  assert.equal(payload.baseModseq, 1)
  assert.equal(payload.attachments[0].contentBase64, btoa("hello"))
  assert.equal(unloadBlocked(), false)
})

test("a different message to the same recipient cannot authorize sent-draft cleanup", async (t) => {
  const draft = {
    key: "d",
    id: "d",
    mailboxId: "box",
    imapModseq: 1,
    subject: "report",
    text: "current",
    to: "a@example.org",
  }
  t.mock.method(api, "send", async (payload) => ({
    ...payload,
    id: "different",
    folder: "Sent",
    bodyText: "unrelated",
  }))
  t.mock.method(api, "message", async () => ({ ...draft, folder: "Drafts" }))
  const remove = t.mock.method(api, "deleteDraft", async () => ({ ok: true }))
  const { props } = await openComposer(t, { draft })
  await click(button("发送"))
  assert.equal(remove.mock.callCount(), 0)
  assert.equal(props.onSent.mock.callCount(), 0)
  assert.equal(button("发送").disabled, false)
})

test("a delayed send error cannot autosave the previous user's message after an account switch", async (t) => {
  const gate = Promise.withResolvers()
  const send = t.mock.method(api, "send", async () => gate.promise)
  const save = t.mock.method(api, "saveDraft", async () => assert.fail())
  const { subject, runTimers } = await openComposer(t, {
    draft: { key: "d", text: "message", to: "a@example.org" },
  })
  await input(subject, "new subject")
  await click(button("发送"))
  assert.equal(send.mock.callCount(), 1)
  await act(async () => startAuthSession(new QueryClient()))
  await act(async () => gate.reject(new ApiError(401, "unauthorized")))
  await runTimers()
  assert.equal(save.mock.callCount(), 0)
})

test("stale send confirmation cannot submit with new account credentials", async (t) => {
  const send = t.mock.method(api, "send", async () => assert.fail())
  const save = t.mock.method(api, "saveDraft", async () => assert.fail())
  const { props } = await openComposer(t, {
    draft: { key: "d", text: "message", to: "a@example.org" },
  })
  await click(button("发送"))
  const confirm = button("继续发送")
  await act(async () => {
    startAuthSession(new QueryClient())
    confirm.click()
  })
  assert.equal(send.mock.callCount(), 0)
  assert.equal(save.mock.callCount(), 0)
  assert.equal(props.onSent.mock.callCount(), 0)
})

test("rejecting a calendar file at the attachment cap leaves the card out and the form intact", async (t) => {
  const files = Array.from({ length: 20 }, (_, i) => new window.File([""], i + ".txt"))
  await openComposer(t, { draft: { key: "d", text: "message", files } })
  const editor = document.querySelector(".ProseMirror").editor
  await click(document.querySelector('[aria-label="日程"]'))
  const title = document.querySelector('input[name="title"]')
  await input(title, "Meeting with QA")
  await click(button("确定"))
  assert.equal(editor.getText(), "message")
  assert.equal(document.querySelector('input[name="title"]').value, "Meeting with QA")
})

test("accepting a calendar adds one matching attachment and one card without sending", async (t) => {
  const send = t.mock.method(api, "send", async () => assert.fail())
  await openComposer(t, {
    draft: { key: "d", text: "message", to: "a@example.org", subject: "note" },
  })
  const editor = document.querySelector(".ProseMirror").editor
  await click(document.querySelector('[aria-label="日程"]'))
  await input(document.querySelector('input[name="title"]'), "Review")
  await click(button("确定"))
  assert.ok(editor.getText().includes("Review"))
  assert.equal(document.querySelectorAll("[data-schedule-card]").length, 1)
  assert.equal(document.querySelector('input[name="title"]'), null)
  assert.ok(document.body.textContent.includes("Review.ics"))
  assert.equal(send.mock.callCount(), 0)
})

for (const scheduled of [false, true]) {
  test(
    (scheduled ? "scheduled" : "immediate") +
      " delivery without missing files preserves the original draft",
    async (t) => {
      const draft = {
        key: "original",
        id: "original",
        mailboxId: "box",
        imapModseq: 2,
        subject: "note",
        text: "message",
        to: "a@example.org",
        ...(scheduled
          ? { attachmentsDetailUnavailable: true }
          : { missingAttachments: ["notes.txt"] }),
      }
      const remove = t.mock.method(api, "deleteDraft", async () => ({ ok: true }))
      t.mock.method(api, "scheduledSends", async () => ({ items: [] }))
      t.mock.method(api, "message", async () => ({ ...draft, folder: "Drafts" }))
      const submit = t.mock.method(api, scheduled ? "scheduleSend" : "send", async (payload) => ({
        ...payload,
        id: "delivery",
        folder: "Sent",
        bodyText: payload.text,
        snippet: payload.text,
        status: "pending",
      }))
      const { props } = await openComposer(t, { draft, canSchedule: true })
      await click(button(scheduled ? "定时" : "发送"))
      if (scheduled) await click(button("确认定时"))
      assert.equal(submit.mock.callCount(), 0)
      await click(button(scheduled ? "继续定时发送" : "继续发送"))
      assert.equal(props.onSent.mock.callCount(), 1)
      assert.equal(submit.mock.calls[0].arguments[0].draftId, undefined)
      assert.equal(remove.mock.callCount(), 0)
    }
  )
}

test("an expired schedule with a missing receipt points to delivery history and cannot reschedule", async (t) => {
  let now = Date.parse("2026-12-28T10:00:00Z")
  t.mock.method(Date, "now", () => now)
  const submit = t.mock.method(api, "scheduleSend", async () => {
    throw new ApiError(0, "timeout")
  })
  const { props } = await openComposer(t, {
    canSchedule: true,
    canManageDrafts: false,
    draft: { key: "expired-schedule", to: "a@example.org", subject: "note", text: "body" },
  })
  await click(button("定时"))
  const originalTime = document.getElementById("schedule-send-at").value
  await click(button("确认定时"))
  assert.equal(submit.mock.callCount(), 1)

  now = Date.parse(submit.mock.calls[0].arguments[0].sendAt)
  await click(button("定时"))
  const field = document.getElementById("schedule-send-at")
  assert.equal(field.value, originalTime)
  assert.ok(field.readOnly)
  assert.equal(button("30 分钟后"), undefined)
  assert.match(document.getElementById("schedule-send-feedback").textContent, /定时发送.*已发送/)
  const retry = button("重试原排期")
  assert.ok(retry.disabled)
  await click(retry)
  assert.equal(submit.mock.callCount(), 1)
  assert.equal(props.onSent.mock.callCount(), 0)
})

for (const retry of [false, true]) {
  test("an expired confirmation stops before reading attachments, retry=" + retry, async (t) => {
    let now = Date.parse("2026-12-28T10:00:00Z")
    t.mock.method(Date, "now", () => now)
    const file = new window.File(["note"], "note.txt")
    const read = t.mock.method(window.FileReader.prototype, "readAsDataURL", function () {
      Object.defineProperty(this, "result", { value: "data:text/plain;base64,bm90ZQ==" })
      this.dispatchEvent(new Event("load"))
    })
    const submit = t.mock.method(api, "scheduleSend", async () => {
      throw new ApiError(0, "timeout")
    })
    const { props } = await openComposer(t, {
      canSchedule: true,
      canManageDrafts: false,
      draft: {
        key: "expire-on-confirm",
        to: "a@example.org",
        subject: retry ? "note" : "",
        text: "body",
        files: [file],
      },
    })
    await click(button("定时"))
    if (retry) {
      await click(button("确认定时"))
      assert.equal(submit.mock.callCount(), 1)
      await click(button("定时"))
    }
    const value = document.getElementById("schedule-send-at").value
    await click(button(retry ? "重试原排期" : "确认定时"))
    const confirm = button("继续定时发送")
    assert.ok(confirm)
    now = new Date(value).getTime() - 60_000
    await click(confirm)
    assert.equal(read.mock.callCount(), retry ? 1 : 0)
    assert.equal(submit.mock.callCount(), retry ? 1 : 0)
    assert.equal(props.onSent.mock.callCount(), 0)
    assert.equal(button("定时").disabled, false)
    assert.ok(document.querySelector('[aria-label="移除附件 note.txt"]'))
    if (retry) {
      await click(button("定时"))
      assert.ok(button("重试原排期").disabled)
      assert.equal(document.getElementById("schedule-send-at").value, value)
    }
  })
}

test("schedule verification that outlives the selected time cannot submit", async (t) => {
  let now = Date.parse("2026-12-28T10:00:00Z")
  t.mock.method(Date, "now", () => now)
  const gate = Promise.withResolvers()
  const original = {
    key: "d",
    id: "d",
    mailboxId: "box",
    imapModseq: 1,
    subject: "note",
    text: "body",
    to: "a@example.org",
  }
  t.mock.method(api, "scheduledSends", async () => ({ items: [] }))
  const message = t.mock.method(api, "message", async () => {
    await gate.promise
    return { ...original, folder: "Drafts" }
  })
  const submit = t.mock.method(api, "scheduleSend", async (payload) => ({
    ...payload,
    id: "scheduled",
    status: "pending",
    snippet: payload.text,
  }))
  const { props } = await openComposer(t, { canSchedule: true, draft: original })
  await click(button("定时"))
  const value = document.getElementById("schedule-send-at").value
  await click(button("确认定时"))
  assert.equal(message.mock.callCount(), 1)
  assert.equal(submit.mock.callCount(), 0)
  now = new Date(value).getTime() - 60_000
  await act(async () => gate.resolve())
  assert.equal(submit.mock.callCount(), 0)
  assert.equal(props.onSent.mock.callCount(), 0)
  assert.equal(button("定时").disabled, false)
  await click(button("定时"))
  await click(button("2 小时后"))
  await click(button("确认定时"))
  assert.equal(submit.mock.callCount(), 1)
  assert.equal(submit.mock.calls[0].arguments[0].draftId, original.id)
  assert.equal(props.onSent.mock.callCount(), 1)
})

test("an expired separate schedule rolls back confirmed rows without posting the next row", async (t) => {
  let now = Date.parse("2026-12-28T10:00:00Z")
  t.mock.method(Date, "now", () => now)
  const first = Promise.withResolvers()
  const submit = t.mock.method(api, "scheduleSend", async (payload) => {
    if (submit.mock.callCount() === 0) await first.promise
    return { ...payload, id: "row-" + payload.to[0][0], status: "pending", snippet: payload.text }
  })
  const cancel = t.mock.method(api, "cancelScheduledSend", async () => ({ ok: true }))
  const { props } = await openComposer(t, {
    canSchedule: true,
    canManageDrafts: false,
    draft: { key: "split-expiry", to: "a@example.org,b@example.org", subject: "note", text: "body" },
  })
  await click(document.getElementById("compose-send-separately"))
  await click(button("定时"))
  await click(button("确认定时"))
  assert.equal(submit.mock.callCount(), 1)
  const [original] = submit.mock.calls[0].arguments
  now = Date.parse(original.sendAt) - 60_000
  await act(async () => first.resolve())
  assert.equal(submit.mock.callCount(), 1)
  assert.deepEqual(cancel.mock.calls.map(({ arguments: args }) => args), [["row-a"]])
  assert.equal(props.onSent.mock.callCount(), 0)

  // The canceled row still occupies its ID, so a new attempt needs a new batch ID.
  await click(button("2 小时后"))
  await click(button("确认定时"))
  assert.equal(submit.mock.callCount(), 3)
  const [next] = submit.mock.calls[1].arguments
  assert.notEqual(next.batchId, original.batchId)
  assert.equal(props.onSent.mock.callCount(), 1)
})

for (const edit of ["subject", "recipient", "none"]) {
  test(
    "uncertain schedule only allows an identical retry, edit=" + edit,
    async (t) => {
      const previousTimezone = process.env.TZ
      process.env.TZ = "America/New_York"
      t.after(() => {
        if (previousTimezone === undefined) delete process.env.TZ
        else process.env.TZ = previousTimezone
      })
      let now = Date.parse("2026-11-01T04:30:00Z")
      t.mock.method(Date, "now", () => now)
      const draft = {
        key: "draft",
        id: "d",
        imapModseq: 1,
        mailboxId: "box",
        subject: "note",
        text: "body",
        to: "a@example.org",
      }
      const schedules = t.mock.method(api, "scheduledSends", async () => ({
        items:
          schedules.mock.callCount() > 0
            ? [{ mailboxId: "box", draftId: "d", status: "pending" }]
            : [],
      }))
      t.mock.method(api, "message", async () => ({ ...draft, folder: "Drafts" }))
      const submit = t.mock.method(api, "scheduleSend", async (payload) => {
        if (submit.mock.callCount() === 0) throw new Error("timeout")
        return { ...payload, id: "schedule", status: "pending", snippet: payload.text }
      })
      const { subject, props } = await openComposer(t, { draft, canSchedule: true })
      await click(button("定时"))
      await click(button("2 小时后"))
      assert.equal(document.getElementById("schedule-send-at").value, "2026-11-01T01:30")
      await click(button("确认定时"))
      assert.equal(submit.mock.callCount(), 1)
      assert.equal(submit.mock.calls[0].arguments[0].sendAt, "2026-11-01T06:30:00.000Z")
      assert.ok(button("另存草稿"))
      if (edit === "subject") await input(subject, "edit")
      if (edit === "recipient")
        await input(document.querySelector('input[name="to"]'), "b@example.org")
      now += 10 * 60_000
      await click(button("定时"))
      assert.equal(document.getElementById("schedule-send-at").value, "2026-11-01T01:30")
      assert.equal(button("30 分钟后"), undefined)
      await click(button("重试原排期"))
      if (edit === "none") {
        await click(button("继续定时发送"))
        assert.deepEqual(submit.mock.calls[1].arguments[0], submit.mock.calls[0].arguments[0])
      } else {
        assert.equal(button("继续定时发送"), undefined)
      }
      assert.equal(schedules.mock.callCount(), 1)
      assert.equal(submit.mock.callCount(), edit === "none" ? 2 : 1)
      assert.equal(props.onSent.mock.callCount(), edit === "none" ? 1 : 0)
    }
  )
}

for (const retry of ["send", "copy"]) {
  test("a missing schedule receipt blocks a new delivery, retry=" + retry, async (t) => {
    const original = {
      key: "draft",
      id: "d",
      imapModseq: 1,
      mailboxId: "box",
      subject: "note",
      text: "body",
      to: "a@example.org",
    }
    const receipt = Promise.withResolvers()
    const schedules = t.mock.method(api, "scheduledSends", async () => ({ items: [] }))
    const schedule = t.mock.method(api, "scheduleSend", async (payload) => {
      if (schedule.mock.callCount() === 0) await receipt.promise
      return { ...payload, id: "schedule", status: "pending", snippet: payload.text }
    })
    const send = t.mock.method(api, "send", async (payload) => ({
      ...payload,
      id: "sent",
      folder: "Sent",
      bodyText: payload.text,
    }))
    t.mock.method(api, "message", async (id) => ({ ...original, id, folder: "Drafts" }))
    const save = t.mock.method(api, "saveDraft", async (payload) => ({
      ...payload,
      id: "copy",
      folder: "Drafts",
      imapModseq: 1,
      bodyText: payload.text,
    }))
    const { props, subject, runTimers } = await openComposer(t, {
      draft: original,
      canSchedule: true,
    })
    await click(button("定时"))
    await click(button("确认定时"))
    assert.equal(schedule.mock.callCount(), 1)
    await act(async () => receipt.reject(new ApiError(0, "timeout")))
    assert.ok(button("另存草稿"))
    if (retry === "copy") {
      await input(subject, "edited")
      await click(button("另存草稿"))
      assert.equal(save.mock.callCount(), 1)
      assert.equal(save.mock.calls[0].arguments[1], undefined)
      assert.equal(save.mock.calls[0].arguments[0].subject, "edited")
    }
    await click(button("发送"))
    const confirm = button("继续发送")
    if (confirm) await click(confirm)
    // The empty list could have been read before the original POST committed.
    assert.equal(send.mock.callCount(), 0)
    assert.equal(schedule.mock.callCount(), 1)
    assert.equal(props.onSent.mock.callCount(), 0)
    assert.equal(schedules.mock.callCount(), 1)
    await runTimers()
    assert.equal(save.mock.callCount(), retry === "copy" ? 1 : 0)
  })
}

test("a rejected replay keeps the original separately scheduled batch available for recovery", async (t) => {
  const draft = {
    key: "split-schedule",
    id: "draft",
    imapModseq: 1,
    mailboxId: "box",
    subject: "note",
    text: "body",
    to: "a@example.org, b@example.org, c@example.org",
  }
  const rows = new Map()
  const requests = []
  const cancels = []
  const receipt = Promise.withResolvers()
  t.mock.method(api, "scheduledSends", async () => ({ items: [...rows.values()] }))
  t.mock.method(api, "message", async () => ({ ...draft, folder: "Drafts" }))
  t.mock.method(api, "scheduleSend", async (payload) => {
    requests.push(payload)
    if (requests.length === 4) throw new ApiError(429, "busy")
    const id = payload.batchId + "-" + payload.to[0][0]
    const existing = rows.get(id)
    if (existing?.status === "canceled") throw new ApiError(409, "canceled")
    if (existing) return existing
    const row = { ...payload, id, status: "pending", snippet: payload.text }
    rows.set(id, row)
    if (requests.length === 2) await receipt.promise
    return row
  })
  t.mock.method(api, "cancelScheduledSend", async (id) => {
    cancels.push(id)
    rows.get(id).status = "canceled"
    return { ok: true }
  })
  const { props } = await openComposer(t, { draft, canSchedule: true })
  await click(document.getElementById("compose-send-separately"))
  await click(button("定时"))
  await click(button("2 小时后"))
  const time = document.getElementById("schedule-send-at").value
  await click(button("确认定时"))
  assert.equal(requests.length, 2)
  await act(async () => receipt.reject(new ApiError(0, "timeout")))

  const replay = async () => {
    await click(button("定时"))
    assert.equal(document.getElementById("schedule-send-at").value, time)
    await click(button("重试原排期"))
    await click(button("继续分别定时发送"))
  }
  await replay()
  assert.equal(requests.length, 4)
  assert.deepEqual(cancels, [])
  assert.equal(props.onSent.mock.callCount(), 0)
  await replay()
  assert.deepEqual(requests.slice(2, 4), requests.slice(0, 2))
  assert.deepEqual(requests.slice(4, 6), requests.slice(0, 2))
  assert.deepEqual([...rows.values()].map((row) => row.to[0]), [
    "a@example.org",
    "b@example.org",
    "c@example.org",
  ])
  assert.equal(new Set(requests.map((payload) => payload.batchId)).size, 1)
  assert.ok([...rows.values()].every((row) => row.status === "pending"))
  assert.deepEqual(cancels, [])
  assert.deepEqual(props.onSent.mock.calls.map(({ arguments: args }) => args), [["scheduled", "box"]])
})

for (const canManageDrafts of [true, false]) {
  test(
    "a failed prefilled send stays recoverable without typing, draft access=" + canManageDrafts,
    async (t) => {
      const draft = { key: "prefill", to: "a@example.org", subject: "prefilled", text: "message" }
      t.mock.method(api, "send", async () => {
        throw new ApiError(429, "busy")
      })
      const save = t.mock.method(api, "saveDraft", async (payload) => {
        if (save.mock.callCount() === 0) throw new ApiError(429, "busy")
        return { ...payload, id: "d", folder: "Drafts", imapModseq: 1, bodyText: payload.text }
      })
      const { props, runTimers } = await openComposer(t, { draft, canManageDrafts })
      await runTimers()
      assert.equal(save.mock.callCount(), 0)
      assert.equal(unloadBlocked(), false)
      await click(button("发送"))
      assert.equal(props.onSent.mock.callCount(), 0)
      assert.ok(unloadBlocked())
      if (canManageDrafts) {
        assert.equal(save.mock.callCount(), 1)
        await click(button("重试保存"))
        assert.equal(save.mock.callCount(), 2)
        const [payload] = save.mock.calls[1].arguments
        assert.equal(payload.text, draft.text)
        assert.deepEqual(payload.to, [draft.to])
        assert.equal(unloadBlocked(), false)
      } else {
        await click(button("取消"))
        assert.ok(button("仍然关闭"))
        assert.equal(props.onOpenChange.mock.callCount(), 0)
        assert.equal(save.mock.callCount(), 0)
      }
    }
  )
}

test("separate retry cannot reuse a previous recipient's receipt to finish or delete the draft", async (t) => {
  const draft = {
    key: "draft",
    id: "d",
    mailboxId: "box",
    imapModseq: 2,
    subject: "note",
    text: "body",
    to: "a@example.org,b@example.org",
  }
  t.mock.method(api, "message", async () => ({ ...draft, folder: "Drafts" }))
  const remove = t.mock.method(api, "deleteDraft", async () => ({ ok: true }))
  const posted = []
  t.mock.method(api, "send", async (payload) => {
    posted.push(payload.to[0])
    if (posted.length === 2) throw new ApiError(429, "busy")
    return {
      ...payload,
      folder: "Sent",
      bodyText: payload.text,
      id: posted.length < 4 ? "sentA" : "sentB",
    }
  })
  const { props } = await openComposer(t, { draft })
  await click(document.getElementById("compose-send-separately"))
  await click(button("发送"))
  assert.deepEqual(posted, ["a@example.org", "b@example.org"])
  await click(button("发送"))
  assert.equal(props.onSent.mock.callCount(), 0)
  assert.equal(remove.mock.callCount(), 0)
  await click(button("发送"))
  assert.deepEqual(posted, ["a@example.org", "b@example.org", "b@example.org", "b@example.org"])
  assert.equal(props.onSent.mock.callCount(), 1)
  assert.equal(remove.mock.callCount(), 1)
})

for (const close of [true, false]) {
  test(
    "undoing a removal during a body-only save recognizes preserved originals, close=" + close,
    async (t) => {
      HTMLElement.prototype.scrollIntoView ??= () => {}
      const gate = Promise.withResolvers()
      const draft = {
        key: "d",
        id: "d",
        mailboxId: "box",
        imapModseq: 2,
        text: "body",
        subject: "note",
        attachmentIds: ["a", "b"],
        files: [new window.File(["first"], "a.txt")],
        missingAttachments: ["b.txt"],
      }
      const save = t.mock.method(api, "saveDraft", async (payload) => {
        await gate.promise
        return {
          ...payload,
          id: "d",
          folder: "Drafts",
          imapModseq: 3,
          bodyText: payload.text,
          attachments: draft.attachmentIds.map((id) => ({ id, messageId: "d" })),
        }
      })
      const { subject, props, runTimers } = await openComposer(t, { draft })
      await input(subject, "changed")
      await click(document.querySelector('[aria-label="移除附件 a.txt"]'))
      await click(button("存草稿"))
      assert.equal(save.mock.calls[0].arguments[0].attachments, undefined)
      await click(button("撤销移除"))
      if (close) await click(button("取消"))
      await act(async () => gate.resolve())
      await runTimers()
      assert.equal(save.mock.callCount(), 1)
      assert.equal(unloadBlocked(), false)
      assert.equal(props.onOpenChange.mock.callCount(), Number(close))
      assert.equal(button("仍然关闭"), undefined)
      assert.equal(button("存草稿").disabled, false)
      assert.ok(document.body.textContent.includes("草稿已保存"))
    }
  )
}

test("contacts load only for an active final segment and stop refreshing on blur", async (t) => {
  const contacts = t.mock.method(api, "contacts", async () => ({
    items: [{ id: "one", name: "Alice", email: "alice@example.org" }],
  }))
  const { client, subject } = await openComposer(t, {
    canUseContacts: true,
    draft: { key: "contact", to: "old@example.org" },
  })
  const field = document.querySelector('input[name="to"]')
  await act(async () => field.focus())
  await input(field, "")
  await input(field, "first@example.org, ")
  assert.equal(contacts.mock.callCount(), 0)
  await input(field, "first@example.org, a")
  await input(field, "first@example.org, al")
  assert.equal(contacts.mock.callCount(), 1)
  await act(async () => subject.focus())
  await act(async () => client.invalidateQueries({ queryKey: ["contacts"] }))
  assert.equal(contacts.mock.callCount(), 1)
  await act(async () => field.focus())
  assert.equal(contacts.mock.callCount(), 2)
  assert.equal(field.getAttribute("aria-expanded"), "true")
  await act(async () => {
    field.setSelectionRange(1, 1)
    document.dispatchEvent(new Event("selectionchange"))
  })
  await act(async () => client.invalidateQueries({ queryKey: ["contacts"] }))
  assert.equal(contacts.mock.callCount(), 2)
})

for (const modifier of ["ctrlKey", "metaKey"]) {
  test(
    "the send shortcut keeps the typed address while a contact is suggested (" + modifier + ")",
    async (t) => {
      const address = "alice@example.org"
      const send = t.mock.method(api, "send", async (payload) => ({
        ...payload,
        id: "sent",
        subject: "(no subject)",
        folder: "Sent",
        bodyText: payload.text,
      }))
      const { props, client } = await openComposer(t, {
        canUseContacts: true,
        draft: { key: "contact-shortcut", text: "message" },
      })
      client.setQueryData(["contacts"], {
        items: [{ id: "one", name: "Alice", email: address + ".uk" }],
      })
      const field = document.querySelector('input[name="to"]')
      await act(async () => field.focus())
      await input(field, address)
      const press = (options = {}) =>
        act(async () => {
          field.dispatchEvent(
            new window.KeyboardEvent("keydown", {
              key: "Enter",
              bubbles: true,
              cancelable: true,
              [modifier]: true,
              ...options,
            })
          )
        })
      assert.equal(field.getAttribute("aria-expanded"), "true")
      await press({ repeat: true })
      assert.equal(field.value, address)
      assert.equal(button("继续发送"), undefined)
      await press()
      assert.equal(field.value, address)
      assert.equal(send.mock.callCount(), 0)
      const confirm = button("继续发送")
      assert.ok(confirm)
      await click(confirm)
      assert.equal(send.mock.callCount(), 1)
      assert.deepEqual(send.mock.calls[0].arguments[0].to, [address])
      assert.equal(props.onSent.mock.callCount(), 1)
    }
  )
}

test("unfinished recipient edits skip identical draft writes and schedule checks without losing exit protection", async (t) => {
  const schedules = t.mock.method(api, "scheduledSends", async () => ({ items: [] }))
  const writes = []
  t.mock.method(api, "saveDraft", async (payload, id) => {
    writes.push(payload.to)
    return {
      ...payload,
      id,
      folder: "Drafts",
      imapModseq: 1 + writes.length,
      bodyText: payload.text,
    }
  })
  const { runTimers, props } = await openComposer(t, {
    draft: {
      key: "draft",
      id: "draft",
      imapModseq: 1,
      mailboxId: "box",
      subject: "note",
      to: "a@example.org",
    },
    canSchedule: true,
  })
  const field = document.querySelector('input[name="to"]')
  for (const fragment of ["b", "b@", "b@example"]) {
    await input(field, "a@example.org, " + fragment)
    await runTimers()
    assert.ok(unloadBlocked())
  }
  assert.deepEqual([schedules.mock.callCount(), writes.length], [0, 0])
  await input(field, "a@example.org, b@example.org")
  await runTimers()
  assert.equal(unloadBlocked(), false)
  await input(field, "a@example.org, b@")
  await runTimers()
  assert.deepEqual(writes, [["a@example.org", "b@example.org"], ["a@example.org"]])
  assert.equal(schedules.mock.callCount(), 2)
  await input(field, "a@example.org, b@e")
  await click(button("取消"))
  assert.ok(button("仍然关闭"))
  assert.equal(props.onOpenChange.mock.callCount(), 0)
  assert.equal(schedules.mock.callCount(), 2)
  assert.equal(writes.length, 2)
})

test("a prefilled message saves once while an unfinished recipient changes during creation", async (t) => {
  const gate = Promise.withResolvers()
  const save = t.mock.method(api, "saveDraft", async (payload, id) => {
    await gate.promise
    return {
      ...payload,
      id: id ?? "new-draft",
      folder: "Drafts",
      imapModseq: 1,
      bodyText: payload.text,
    }
  })
  const { runTimers } = await openComposer(t, {
    draft: { key: "prefill", subject: "reply", text: "keep this" },
  })
  const field = document.querySelector('input[name="to"]')
  await input(field, "partial")
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  assert.deepEqual(save.mock.calls[0].arguments[0].to, [])
  assert.equal(save.mock.calls[0].arguments[0].text, "keep this")
  await input(field, "partial@")
  await runTimers()
  await act(async () => gate.resolve())
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  assert.ok(unloadBlocked())
  assert.ok(document.body.textContent.includes("格式不完整的收件人未保存"))
})

test("draft preparation retains the sanitized editor body, line breaks and read-only quotes", async () => {
  const { prepareDraftBody } = await import("@/lib/compose-draft-body")
  const { htmlComposerValue, plainTextComposerValue } = await import("@/components/mail-content")
  const { splitQuotedComposerHtml } = await import("@/lib/composer-helpers")
  for (const html of [
    "<p>one<br>two</p><ul><li>item</li></ul>",
    "<p>hi</p><script>bad()</script><img onerror=bad()>",
    "<p>safe</p><BLOCKQUOTE><table><tr><td>original</td></tr></table></BLOCKQUOTE>",
    "<blockquote>quoted only</blockquote>",
    "<p>&lt;blockquote&gt;</p>",
    "<p>reply</p><p>--- Original Message ---</p><blockquote>first</blockquote><blockquote>second</blockquote>",
  ]) {
    const expected = splitQuotedComposerHtml(html)
    const actual = prepareDraftBody(html, "ignored")
    assert.deepEqual(actual.body, htmlComposerValue(expected.html))
    assert.equal(actual.quotedHtml, expected.quotedHtml)
    assert.equal(actual.quotedText, expected.quotedText)
    assert.ok(!actual.body.html.includes("bad()"))
  }
  const text = "<literal>\n\n  line"
  assert.deepEqual(prepareDraftBody("", text).body, plainTextComposerValue(text))
})

test("saving a conflict as a copy cancels stale overwrite and reuploads the original file once", async (t) => {
  const draft = {
    key: "conflict",
    id: "original",
    mailboxId: "box",
    imapModseq: 8,
    subject: "before",
    text: "body",
    attachmentIds: ["a"],
    files: [new window.File(["first"], "a.txt")],
  }
  const gate = Promise.withResolvers()
  const message = t.mock.method(api, "message", () => gate.promise)
  const created = Promise.withResolvers()
  const calls = []
  t.mock.method(api, "saveDraft", async (payload, id) => {
    calls.push({ payload, id })
    if (id === draft.id) throw new ApiError(409, "conflict")
    if (!id) created.resolve()
    return {
      ...payload,
      id: "copy",
      folder: "Drafts",
      imapModseq: id ? 2 : 1,
      bodyText: payload.text,
      attachments: [{ id: "newFile", messageId: "copy", sizeBytes: 5, filename: "a.txt" }],
    }
  })
  const { subject, runTimers } = await openComposer(t, { draft })
  await input(subject, "mine")
  await runTimers()
  assert.ok(unloadBlocked())
  assert.equal(calls[0].payload.baseModseq, 8)
  assert.equal(calls[0].payload.attachments, undefined)
  await click(button("覆盖保存"))
  const signal = message.mock.calls[0].arguments[1].signal
  await input(subject, "latest")
  await runTimers()
  assert.equal(calls.length, 1)
  await act(async () => {
    button("另存草稿").click()
    await created.promise
  })
  assert.ok(signal.aborted)
  await act(async () => gate.resolve({ ...draft, folder: "Drafts", imapModseq: 9 }))
  assert.equal(calls.length, 2)
  const copy = calls[1]
  assert.equal(copy.id, undefined)
  assert.equal(copy.payload.baseModseq, undefined)
  assert.notEqual(copy.payload.clientToken, calls[0].payload.clientToken)
  assert.equal(copy.payload.subject, "latest")
  assert.equal(copy.payload.attachments[0].filename, "a.txt")
  assert.equal(unloadBlocked(), false)
  await input(subject, "after")
  await runTimers()
  assert.equal(calls.length, 3)
  assert.equal(calls[2].id, "copy")
  assert.equal(calls[2].payload.baseModseq, 1)
  assert.equal(calls[2].payload.attachments, undefined)
  assert.equal(unloadBlocked(), false)
})

test("recreating a deleted draft refuses a stale receipt for the deleted ID", async (t) => {
  const draft = { key: "gone", id: "gone", mailboxId: "box", imapModseq: 7, subject: "before" }
  const calls = []
  t.mock.method(api, "saveDraft", async (payload, id) => {
    calls.push(id)
    if (id) throw new ApiError(404, "gone")
    return {
      ...payload,
      id: calls.length === 2 ? draft.id : "new",
      folder: "Drafts",
      imapModseq: 8,
      bodyText: payload.text,
    }
  })
  const { subject, runTimers } = await openComposer(t, { draft })
  await input(subject, "changed")
  await runTimers()
  assert.deepEqual(calls, ["gone", undefined])
  assert.ok(unloadBlocked())
  await click(button("另存草稿"))
  assert.deepEqual(calls, ["gone", undefined, undefined])
  assert.equal(unloadBlocked(), false)
})

test("a subject edit keeps the literal text alternative when draft HTML is empty after filtering", async (t) => {
  const text = "<literal>\n\n\n  indented"
  const draft = {
    key: "plain-fallback",
    id: "original",
    mailboxId: "box",
    imapModseq: 1,
    html: "<script>ignored</script><p><br></p>",
    text,
  }
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: draft.id,
    folder: "Drafts",
    imapModseq: 2,
    bodyText: payload.text,
  }))
  const { subject, runTimers } = await openComposer(t, { draft })
  await input(subject, "updated")
  await runTimers()
  const [payload] = save.mock.calls[0].arguments
  assert.equal(payload.text, text)
  assert.ok(payload.html.includes("&lt;literal&gt;"))
  assert.ok(!payload.html.includes("ignored"))
  assert.equal(
    document.querySelector(".ProseMirror").editor.getText({ blockSeparator: "\n" }),
    text
  )
  assert.equal(unloadBlocked(), false)
})

test("a pending schedule keeps the submitted time visible and restores controls after rejection", async (t) => {
  const gate = Promise.withResolvers()
  const submit = t.mock.method(api, "scheduleSend", async () => gate.promise)
  const { props } = await openComposer(t, {
    canSchedule: true,
    canManageDrafts: false,
    draft: { key: "timing", subject: "note", text: "body", to: "a@example.org" },
  })
  await click(button("定时"))
  const time = document.getElementById("schedule-send-at")
  const initial = time.value
  await click(button("确认定时"))
  assert.equal(submit.mock.callCount(), 1)
  await click(button("2 小时后"))
  assert.equal(time.value, initial)
  assert.ok(time.disabled)
  await act(async () => gate.reject(new ApiError(429, "busy")))
  assert.equal(props.onSent.mock.callCount(), 0)
  assert.equal(time.disabled, false)
  await click(button("2 小时后"))
  assert.notEqual(time.value, initial)
})

for (const result of ["YQ==", "YWI=", "Y!Jj"]) {
  test(
    "a damaged four-character encoding cannot replace a three-byte attachment: " + result,
    async (t) => {
      const file = new window.File(["abc"], "sample.txt")
      t.mock.method(window.FileReader.prototype, "readAsDataURL", function () {
        Object.defineProperty(this, "result", { value: "data:text/plain;base64," + result })
        this.dispatchEvent(new Event("load"))
      })
      const send = t.mock.method(api, "send", async () => {
        throw new Error("unexpected")
      })
      const save = t.mock.method(api, "saveDraft", async (payload) => ({
        ...payload,
        id: "saved",
        folder: "Drafts",
        imapModseq: 1,
        bodyText: payload.text,
      }))
      await openComposer(t, {
        draft: {
          key: "sample",
          to: "test@example.org",
          subject: "test",
          text: "abc",
          files: [file],
        },
      })
      await click(button("发送"))
      assert.equal(send.mock.callCount(), 0)
      assert.equal(save.mock.callCount(), 1)
      assert.equal(save.mock.calls[0].arguments[0].attachments, undefined)
      assert.ok(unloadBlocked())
      assert.ok(button("重试保存"))
    }
  )
}

test("closing a draft with a stalled local reader recovers the body and still warns about unsaved files", async (t) => {
  const file = new window.File(["abc"], "note.txt")
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: "saved",
    folder: "Drafts",
    imapModseq: 1,
    bodyText: payload.text,
  }))
  const { subject, props } = await openComposer(t, {
    draft: { key: "stalled", text: "recover me", files: [file] },
  })
  let reader
  t.mock.method(window.FileReader.prototype, "readAsDataURL", function () {
    reader = this
  })
  const abort = t.mock.method(window.FileReader.prototype, "abort", () => {})
  const timers = new Map()
  const start = window.setTimeout
  const stop = window.clearTimeout
  t.mock.method(window, "setTimeout", (fn, delay, ...args) => {
    if (delay !== 60_000) return start(fn, delay, ...args)
    const id = Symbol()
    timers.set(id, fn)
    return id
  })
  t.mock.method(window, "clearTimeout", (id) => {
    if (!timers.delete(id)) stop(id)
  })
  await input(subject, "edited")
  await click(button("取消"))
  assert.equal(save.mock.callCount(), 0)
  const initial = [...timers.keys()][0]
  reader.dispatchEvent(new window.ProgressEvent("progress", { loaded: 1 }))
  assert.equal(timers.has(initial), false)
  await act(async () => {
    for (const fn of [...timers.values()]) fn()
  })
  assert.equal(save.mock.callCount(), 1)
  assert.equal(abort.mock.callCount(), 1)
  assert.equal(timers.size, 0)
  const [payload] = save.mock.calls[0].arguments
  assert.equal(payload.text, "recover me")
  assert.equal(payload.attachments, undefined)
  assert.equal(props.onOpenChange.mock.callCount(), 0)
  assert.ok(unloadBlocked())
  assert.ok(button("仍然关闭"))
})

test("a recipient committed at compositionend participates in autosave even without a final input event", async (t) => {
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: "saved",
    folder: "Drafts",
    imapModseq: 1,
    bodyText: payload.text,
  }))
  const { runTimers } = await openComposer(t, { draft: { key: "ime", subject: "note" } })
  const field = document.querySelector('input[name="to"]')
  const address = "小明 <ming@example.org>"
  await act(async () => {
    field.focus()
    field.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }))
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(field, address)
    field.dispatchEvent(
      new window.CompositionEvent("compositionend", { bubbles: true, data: address })
    )
  })
  assert.equal(field.value, address)
  assert.ok(unloadBlocked())
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  assert.deepEqual(save.mock.calls[0].arguments[0].to, [address])
  assert.equal(unloadBlocked(), false)
})

for (const followUpFails of [true, false]) {
  test(
    "closing during a rejected save drains newer edits before discard, second failure=" +
      followUpFails,
    async (t) => {
      const gate = Promise.withResolvers()
      const writes = []
      t.mock.method(api, "saveDraft", async (payload) => {
        writes.push(payload.subject)
        if (writes.length === 1) await gate.promise
        if (followUpFails) throw new ApiError(429, "busy")
        return { ...payload, id: "d", folder: "Drafts", imapModseq: 1, bodyText: payload.text }
      })
      const { subject, props, runTimers } = await openComposer(t)
      await input(subject, "first")
      await click(button("存草稿"))
      await input(subject, "second")
      await click(button("取消"))
      assert.deepEqual(writes, ["first"])
      await act(async () => gate.reject(new ApiError(429, "busy")))
      assert.deepEqual(writes, ["first", "second"])
      assert.equal(!!button("仍然关闭"), followUpFails)
      assert.equal(props.onOpenChange.mock.callCount(), Number(!followUpFails))
      await runTimers()
      assert.deepEqual(writes, ["first", "second"])
    }
  )
}

test("reverting to an in-flight snapshot cannot retry a rejected write under the discard dialog", async (t) => {
  const gate = Promise.withResolvers()
  const save = t.mock.method(api, "saveDraft", () => gate.promise)
  const { subject, runTimers } = await openComposer(t)
  await input(subject, "first")
  await click(button("存草稿"))
  await input(subject, "second")
  await input(subject, "first")
  await click(button("取消"))
  await act(async () => gate.reject(new ApiError(429, "busy")))
  assert.ok(button("仍然关闭"))
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
})

test("a rejected edit reverted to the saved draft needs no discard or extra write", async (t) => {
  const gate = Promise.withResolvers()
  const save = t.mock.method(api, "saveDraft", () => gate.promise)
  const { subject, props, runTimers } = await openComposer(t, {
    draft: { key: "d", id: "d", mailboxId: "box", subject: "saved", imapModseq: 1 },
  })
  await input(subject, "editing")
  await click(button("存草稿"))
  await input(subject, "saved")
  await click(button("取消"))
  await act(async () => gate.reject(new ApiError(429, "busy")))
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  assert.equal(unloadBlocked(), false)
  assert.equal(props.onOpenChange.mock.callCount(), 1)
  assert.equal(button("仍然关闭"), undefined)
})

test("a failed file stops stalled siblings in both the send and its body-only recovery", async (t) => {
  const stalled = new window.File(["wait"], "slow.txt")
  const broken = new window.File(["gone"], "gone.txt")
  const readers = []
  t.mock.method(window.FileReader.prototype, "readAsDataURL", function (file) {
    if (file === stalled) readers.push(this)
    else this.dispatchEvent(new Event("error"))
  })
  const abort = t.mock.method(window.FileReader.prototype, "abort", () => {})
  t.after(() => readers.forEach((reader) => reader.dispatchEvent(new Event("abort"))))
  const send = t.mock.method(api, "send", async () => assert.fail())
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: "d",
    folder: "Drafts",
    imapModseq: 1,
    bodyText: payload.text,
  }))
  await openComposer(t, {
    draft: {
      key: "forward",
      subject: "note",
      text: "body",
      to: "a@example.org",
      files: [stalled, broken],
    },
  })
  await click(button("发送"))
  assert.equal(send.mock.callCount(), 0)
  assert.equal(save.mock.callCount(), 1)
  assert.equal(save.mock.calls[0].arguments[0].attachments, undefined)
  assert.equal(readers.length, 2)
  assert.equal(abort.mock.callCount(), readers.length)
  readers.forEach((reader, index) => assert.equal(abort.mock.calls[index].this, reader))
  assert.ok(readers.every((reader) => reader.onload === null && reader.onprogress === null))
  assert.ok(unloadBlocked())
})

test("canceling send stops its reader while an independent draft save can finish", async (t) => {
  const file = new window.File(["abc"], "note.txt")
  const readers = []
  t.mock.method(window.FileReader.prototype, "readAsDataURL", function () {
    readers.push(this)
  })
  const abort = t.mock.method(window.FileReader.prototype, "abort", () => {})
  t.after(() => readers.forEach((reader) => reader.dispatchEvent(new Event("abort"))))
  const send = t.mock.method(api, "send", async () => assert.fail())
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: "d",
    folder: "Drafts",
    imapModseq: 1,
    bodyText: payload.text,
    attachments: [{ id: "one", messageId: "d", filename: file.name, sizeBytes: file.size }],
  }))
  const { props } = await openComposer(t, {
    draft: { key: "forward", subject: "note", text: "body", to: "a@example.org", files: [file] },
  })
  await click(button("存草稿"))
  await click(button("发送"))
  assert.equal(readers.length, 2)
  await click(button("取消"))
  assert.equal(abort.mock.callCount(), 1)
  assert.equal(abort.mock.calls[0].this, readers[1])
  assert.equal(readers[1].onload, null)
  assert.equal(props.onOpenChange.mock.callCount(), 0)
  await act(async () => {
    Object.defineProperty(readers[0], "result", { value: "data:text/plain;base64,YWJj" })
    readers[0].dispatchEvent(new Event("load"))
  })
  assert.equal(save.mock.callCount(), 1)
  assert.equal(save.mock.calls[0].arguments[0].attachments[0].contentBase64, "YWJj")
  assert.equal(send.mock.callCount(), 0)
  assert.equal(props.onOpenChange.mock.callCount(), 1)
})

function finishRecipientComposition(field, address) {
  return act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(field, address)
    field.dispatchEvent(
      new window.CompositionEvent("compositionend", { bubbles: true, data: address })
    )
  })
}

test("a recipient completed after the discard prompt cancels the stale close and saves", async (t) => {
  const save = t.mock.method(api, "saveDraft", async (payload, id) => ({
    ...payload,
    id,
    folder: "Drafts",
    imapModseq: 2,
    bodyText: payload.text,
  }))
  const { props, runTimers } = await openComposer(t, {
    draft: { key: "d", id: "d", mailboxId: "box", subject: "note", imapModseq: 1 },
  })
  const field = document.querySelector('input[name="to"]')
  await input(field, "new@")
  await click(button("取消"))
  const discard = button("仍然关闭")
  assert.ok(discard)
  await finishRecipientComposition(field, "new@example.org")
  if (discard.isConnected) await click(discard)
  assert.equal(props.onOpenChange.mock.callCount(), 0)
  assert.equal(button("仍然关闭"), undefined)
  assert.ok(unloadBlocked())
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  assert.deepEqual(save.mock.calls[0].arguments[0].to, ["new@example.org"])
  assert.equal(unloadBlocked(), false)
  await click(button("取消"))
  assert.equal(props.onOpenChange.mock.callCount(), 1)
})

test("a recipient committed while send awaits draft creation invalidates the old delivery", async (t) => {
  const gate = Promise.withResolvers()
  const draft = { key: "ime", subject: "note", to: "old@example.org", text: "body" }
  const writes = []
  t.mock.method(api, "saveDraft", async (payload) => {
    writes.push(payload.to)
    await gate.promise
    return {
      ...payload,
      id: "d",
      folder: "Drafts",
      imapModseq: writes.length,
      bodyText: payload.text,
    }
  })
  const send = t.mock.method(api, "send", async (payload) => ({
    ...payload,
    id: "sent",
    folder: "Sent",
    bodyText: payload.text,
  }))
  t.mock.method(api, "message", async () => ({
    id: "d",
    mailboxId: "box",
    folder: "Drafts",
    imapModseq: 2,
  }))
  const remove = t.mock.method(api, "deleteDraft", async () => ({ ok: true }))
  const { props } = await openComposer(t, { draft })
  await click(button("存草稿"))
  const field = document.querySelector('input[name="to"]')
  await act(async () => {
    field.focus()
    field.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }))
  })
  await click(button("发送"))
  await finishRecipientComposition(field, "new@example.org")
  await act(async () => gate.resolve())
  assert.deepEqual(writes, [[draft.to], ["new@example.org"]])
  assert.equal(send.mock.callCount(), 0)
  assert.equal(remove.mock.callCount(), 0)
  assert.equal(props.onSent.mock.callCount(), 0)
  await click(button("发送"))
  assert.deepEqual(send.mock.calls[0].arguments[0].to, ["new@example.org"])
  assert.equal(props.onSent.mock.callCount(), 1)
})

for (const scheduled of [true, false]) {
  test(
    "a late default signature cannot silently change an open send confirmation, scheduled=" +
      scheduled,
    async (t) => {
      const gate = Promise.withResolvers()
      t.mock.method(api, "defaultSignature", () => gate.promise)
      const submit = t.mock.method(api, scheduled ? "scheduleSend" : "send", async (payload) => ({
        ...payload,
        id: "sent",
        folder: "Sent",
        bodyText: payload.text,
        status: "pending",
        snippet: "",
      }))
      const { props } = await openComposer(t, {
        draft: { key: "signature", to: "a@example.org", subject: "note" },
        canManageSignatures: true,
        canSchedule: true,
      })
      await click(button(scheduled ? "定时" : "发送"))
      if (scheduled) await click(button("确认定时"))
      const confirm = button(scheduled ? "继续定时发送" : "继续发送")
      assert.ok(confirm)
      await act(async () => {
        gate.resolve({ signature: { mailboxId: "box", isDefault: true, content: "New signature" } })
        await new Promise((resolve) => setTimeout(resolve, 20))
      })
      assert.ok(document.querySelector(".ProseMirror").textContent.includes("New signature"))
      if (confirm.isConnected) await click(confirm)
      assert.equal(submit.mock.callCount(), 0)
      assert.equal(props.onSent.mock.callCount(), 0)
      assert.equal(button("发送").disabled, false)
    }
  )
}

test("a late recipient change during schedule verification prevents the pending POST", async (t) => {
  const gate = Promise.withResolvers()
  const draft = {
    key: "d",
    id: "d",
    mailboxId: "box",
    imapModseq: 1,
    subject: "note",
    to: "old@example.org",
    text: "body",
  }
  const schedules = t.mock.method(api, "scheduledSends", () => gate.promise)
  const send = t.mock.method(api, "send", async () => assert.fail())
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: "d",
    folder: "Drafts",
    imapModseq: 2,
    bodyText: payload.text,
  }))
  const { props } = await openComposer(t, { draft, canSchedule: true })
  const field = document.querySelector('input[name="to"]')
  await click(button("发送"))
  assert.equal(schedules.mock.callCount(), 1)
  await finishRecipientComposition(field, "new@example.org")
  await act(async () => gate.resolve({ items: [] }))
  assert.equal(send.mock.callCount(), 0)
  assert.equal(props.onSent.mock.callCount(), 0)
  assert.equal(save.mock.callCount(), 1)
  assert.deepEqual(save.mock.calls[0].arguments[0].to, ["new@example.org"])
  assert.equal(unloadBlocked(), false)
})

test("IME preedit does not fetch or refresh contacts until a recipient search is committed", async (t) => {
  const contacts = t.mock.method(api, "contacts", async () => ({
    items: [{ id: "one", name: "小蓝", email: "blue@example.org" }],
  }))
  const { client } = await openComposer(t, { canUseContacts: true })
  const field = document.querySelector('input[name="to"]')
  const compose = (type) =>
    act(async () => field.dispatchEvent(new window.CompositionEvent(type, { bubbles: true })))
  await act(async () => field.focus())
  await compose("compositionstart")
  await input(field, "x")
  await input(field, "xiao")
  await act(async () => client.invalidateQueries({ queryKey: ["contacts"] }))
  assert.equal(contacts.mock.callCount(), 0)
  await input(field, "小")
  await compose("compositionend")
  assert.equal(contacts.mock.callCount(), 1)
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
  assert.equal(field.getAttribute("aria-expanded"), "true")
  await compose("compositionstart")
  await input(field, "小l")
  await act(async () => client.invalidateQueries({ queryKey: ["contacts"] }))
  assert.equal(contacts.mock.callCount(), 1)
  assert.equal(field.getAttribute("aria-expanded"), "false")
  await input(field, "小蓝")
  await compose("compositionend")
  assert.equal(contacts.mock.callCount(), 2)
  await click(document.querySelector('[role="option"]'))
  assert.equal(field.value, "小蓝 <blue@example.org>, ")
})

for (const scheduled of [false, true]) {
  test(
    "a rejected delivery saves the already read attachment once, scheduled=" + scheduled,
    async (t) => {
      const files = [new window.File(["first"], "same.txt"), new window.File(["other"], "same.txt")]
      const read = t.mock.method(window.FileReader.prototype, "readAsDataURL")
      const saved = Promise.withResolvers()
      const submit = t.mock.method(api, scheduled ? "scheduleSend" : "send", async () => {
        throw new ApiError(429, "busy")
      })
      const save = t.mock.method(api, "saveDraft", async (payload) => {
        saved.resolve(payload)
        return {
          ...payload,
          id: "draft",
          folder: "Drafts",
          imapModseq: 1,
          bodyText: payload.text,
          attachments: files.map((file, i) => ({
            id: "file" + i,
            messageId: "draft",
            filename: file.name,
            sizeBytes: file.size,
          })),
        }
      })
      await openComposer(t, {
        canSchedule: scheduled,
        draft: { key: "forward", subject: "note", text: "body", to: "a@example.org", files },
      })
      if (scheduled) await click(button("定时"))
      await act(async () => {
        button(scheduled ? "确认定时" : "发送").click()
        await saved.promise
      })
      assert.equal(submit.mock.callCount(), 1)
      assert.equal(save.mock.callCount(), 1)
      const payload = await saved.promise
      assert.deepEqual(
        payload.attachments.map((item) => atob(item.contentBase64)),
        ["first", "other"]
      )
      assert.equal(unloadBlocked(), false)
      assert.equal(read.mock.callCount(), files.length)
    }
  )
}

for (const scheduled of [false, true]) {
  test(
    "delivery cache releases settled attachment payloads while the composer stays mounted, scheduled=" +
      scheduled,
    async (t) => {
      const file = new window.File(["x".repeat(192 * 1024)], "notes.txt")
      const started = Promise.withResolvers()
      const gate = Promise.withResolvers()
      t.mock.method(api, scheduled ? "scheduleSend" : "send", (payload) => {
        started.resolve(payload)
        return gate.promise
      })
      const { client, props } = await openComposer(t, {
        canSchedule: scheduled,
        canManageDrafts: false,
        draft: { key: "d", subject: "note", text: "body", to: "a@example.org", files: [file] },
      })
      const cache = client.getMutationCache()
      if (scheduled) await click(button("定时"))
      await act(async () => {
        button(scheduled ? "确认定时" : "发送").click()
        await started.promise
      })
      const payload = await started.promise
      const cachedBytes = () =>
        cache
          .getAll()
          .reduce(
            (bytes, mutation) =>
              bytes + mutation.state.variables.payloads[0].attachments[0].contentBase64.length,
            0
          )
      assert.equal(cachedBytes(), 256 * 1024)
      await act(async () => {
        if (scheduled) gate.reject(new ApiError(429, "busy"))
        else
          gate.resolve({
            ...payload,
            id: "sent",
            folder: "Sent",
            bodyText: payload.text,
            attachments: [
              { id: "file", messageId: "sent", filename: file.name, sizeBytes: file.size },
            ],
          })
      })
      assert.equal(props.onSent.mock.callCount(), scheduled ? 0 : 1)
      await new Promise((resolve) => setTimeout(resolve, 1200))
      assert.equal(cachedBytes(), 0)
    }
  )
}

test("recipient review loads only when expanded and can recover without losing edits", async (t) => {
  let loads = 0
  const hook = registerHooks({
    resolve(specifier, context, next) {
      if (specifier === "@/lib/compose-recipient-review" && ++loads === 1)
        throw new Error("review chunk unavailable")
      return next(specifier, context)
    },
  })
  t.after(() => hook.deregister())
  const { subject } = await openComposer(t, {
    draft: { key: "deferred-review", to: "one@example.org, two@example.org" },
  })
  await input(subject, "unsaved")
  const field = document.querySelector('input[name="to"]')
  await input(field, "one@example.org, two@example.org, broken")
  const review = [...document.querySelectorAll("button")].find((node) =>
    node.textContent.includes("核对收件人")
  )
  assert.match(review.textContent, /1 项格式不完整/)
  assert.equal(loads, 0)
  await click(review)
  assert.equal(loads, 1)
  assert.ok(review.parentElement.querySelector('[role="alert"]'))
  await click(review)
  await input(field, "one@example.org, two@example.org, three@example.org")
  await click(review)
  const remove = document.querySelector('[aria-label="从收件人移除 three@example.org"]')
  await click(remove)
  assert.equal(field.value, "one@example.org, two@example.org")
  assert.equal(subject.value, "unsaved")
  assert.ok(unloadBlocked())
})

test("a filtered recipient move reports all matching copies and collapses them into the chosen field", async (t) => {
  await openComposer(t, {
    draft: {
      key: "review",
      to: "Sales <A@example.org>, other@example.org",
      cc: "a@example.org",
      bcc: "Private <a@example.org>",
    },
  })
  const review = [...document.querySelectorAll("button")].find((node) =>
    node.textContent.includes("核对收件人")
  )
  await click(review)
  await click(button("只看重复"))
  await input(document.querySelector('[aria-label="筛选收件人姓名或邮箱"]'), "sales")
  await click(button("移动"))
  assert.ok(document.body.textContent.includes("同一邮箱的 3 项会合并为选中的地址"))
  await click(button("移至密送"))
  assert.equal(document.querySelector('input[name="to"]').value, "other@example.org")
  assert.equal(document.querySelector('input[name="cc"]').value, "")
  assert.equal(document.querySelector('input[name="bcc"]').value, "Sales <A@example.org>")
})

async function chooseFiles(picker, files) {
  await act(async () => {
    Object.defineProperty(picker, "files", { value: files, configurable: true })
    picker.dispatchEvent(new Event("change", { bubbles: true }))
  })
}

const replacementPicker = () => document.querySelector('input[aria-label="选择替换文件"]')

test("replacement at the attachment cap preserves order and sends only the selected namesake's new bytes", async (t) => {
  HTMLElement.prototype.scrollIntoView ??= () => {}
  const files = Array.from({ length: 20 }, (_, i) => new window.File([String(i)], "same.txt"))
  const posted = Promise.withResolvers()
  t.mock.method(api, "send", async (payload) => {
    posted.resolve(payload)
    return {
      ...payload,
      id: "sent",
      folder: "Sent",
      bodyText: payload.text,
      hasAttachments: true,
      attachments: payload.attachments.map(({ filename, contentBase64 }, i) => ({
        id: String(i + 1),
        messageId: "sent",
        filename,
        sizeBytes: atob(contentBase64).length,
      })),
    }
  })
  const { props } = await openComposer(t, {
    draft: { key: "forward", to: "a@example.org", subject: "note", text: "message", files },
    limits: { maxAttachmentMb: 1 },
  })
  const pick = async (file) => {
    await click(document.querySelectorAll('[aria-label="替换附件 same.txt"]')[7])
    await chooseFiles(replacementPicker(), [file])
  }
  await pick(new window.File([new Uint8Array(1024 * 1024 + 1)], "large.txt"))
  assert.equal(button("撤销替换"), undefined)
  assert.equal(unloadBlocked(), false)
  await pick(new window.File(["old"], "other.txt"))
  assert.equal(document.activeElement, button("撤销替换"))
  await click(button("撤销替换"))
  assert.equal(document.querySelectorAll('[aria-label="替换附件 same.txt"]').length, 20)
  await pick(new window.File(["new"], "same.txt"))
  await act(async () => {
    button("发送").click()
    await posted.promise
  })
  const payload = await posted.promise
  assert.deepEqual(
    payload.attachments.map((a) => atob(a.contentBase64)),
    files.map((_, i) => (i === 7 ? "new" : String(i)))
  )
  assert.equal(props.onSent.mock.callCount(), 1)
})

test("replacing a loaded original never clears a missing namesake or overwrites server attachments", async (t) => {
  HTMLElement.prototype.scrollIntoView ??= () => {}
  const files = [new window.File(["old"], "note.txt")]
  const schedules = t.mock.method(api, "scheduledSends", async () => ({ items: [] }))
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload,
    id: "d",
    folder: "Drafts",
    imapModseq: 3,
    bodyText: payload.text,
    attachments: ["a", "b"].map((id) => ({ id, messageId: "d" })),
  }))
  const { subject, runTimers } = await openComposer(t, {
    canSchedule: true,
    draft: {
      key: "d",
      id: "d",
      mailboxId: "box",
      imapModseq: 2,
      text: "body",
      subject: "note",
      attachmentIds: ["a", "b"],
      files,
      missingAttachments: ["note.txt"],
    },
  })
  await click(document.querySelector('[aria-label="替换附件 note.txt"]'))
  await chooseFiles(replacementPicker(), [new window.File(["new"], "note.txt")])
  assert.ok(document.body.textContent.includes("1 个附件无法加载"))
  await click(button("存草稿"))
  assert.ok(button("重试保存"))
  assert.ok(unloadBlocked())
  await click(button("重试保存"))
  assert.deepEqual([schedules.mock.callCount(), save.mock.callCount()], [0, 0])
  await input(subject, "updated")
  await runTimers()
  assert.equal(schedules.mock.callCount(), 1)
  assert.equal(save.mock.calls[0].arguments[0].subject, "updated")
  assert.equal(save.mock.calls[0].arguments[0].attachments, undefined)
  assert.ok(unloadBlocked())
  await click(button("撤销替换"))
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  assert.equal(unloadBlocked(), false)
})

test("a late file picker result cannot replace a different attachment after removal", async (t) => {
  HTMLElement.prototype.scrollIntoView ??= () => {}
  const files = ["one.txt", "two.txt"].map((name) => new window.File([name], name))
  await openComposer(t, { draft: { key: "forward", files } })
  await click(document.querySelector('[aria-label="替换附件 one.txt"]'))
  await click(document.querySelector('[aria-label="移除附件 one.txt"]'))
  await chooseFiles(replacementPicker(), [new window.File(["new"], "new.txt")])
  assert.ok(button("撤销移除"))
  assert.ok(document.querySelector('[aria-label="替换附件 two.txt"]'))
})

const attachmentPicker = () => document.querySelector('input[type="file"][multiple]')
const rejectedList = () => document.querySelector('[aria-label="未添加的文件"]')

test("a full attachment batch reports the slot limit and recalculates retry after removal", async (t) => {
  HTMLElement.prototype.scrollIntoView ??= () => {}
  const mb = 1024 * 1024
  const files = [
    new window.File([new Uint8Array(20 * mb)], "existing.bin"),
    ...Array.from({ length: 18 }, (_, i) => new window.File([], i + ".txt")),
  ]
  await openComposer(t, { draft: { key: "batch-limits", files } })
  function Notice() {
    return createElement("output", null, useToasts()[0]?.title)
  }
  const host = document.createElement("div")
  document.body.append(host)
  const notices = createRoot(host)
  t.after(async () => {
    await act(async () => notices.unmount())
    host.remove()
  })
  await act(async () => notices.render(createElement(Notice)))
  await chooseFiles(attachmentPicker(), [
    new window.File([new Uint8Array(mb)], "fits.bin"),
    new window.File([new Uint8Array(5 * mb)], "retry.bin"),
    new window.File([new Uint8Array(5 * mb)], "wait.bin"),
  ])
  assert.equal(host.textContent, "附件数量已达上限")
  assert.ok(document.querySelector('[aria-label="移除附件 fits.bin"]'))
  assert.equal(rejectedList().querySelectorAll('[aria-label^="重试添加"]').length, 0)
  await click(document.querySelector('[aria-label="移除附件 0.txt"]'))
  assert.match(rejectedList().textContent, /剩余空间/)
  assert.equal(rejectedList().querySelectorAll('[aria-label^="重试添加"]').length, 0)
  await click(document.querySelector('[aria-label="移除附件 existing.bin"]'))
  await click(document.querySelector('[aria-label="重试添加 retry.bin"]'))
  assert.ok(document.querySelector('[aria-label="移除附件 retry.bin"]'))
  assert.ok(rejectedList().querySelector('[aria-label="重试添加 wait.bin"]'))
})

test("repeated retry before a render cannot attach the same skipped file twice or discard its neighbor", async (t) => {
  HTMLElement.prototype.scrollIntoView ??= () => {}
  const files = Array.from({ length: 20 }, (_, i) => new window.File(["x"], i + ".txt"))
  await openComposer(t, { draft: { key: "retry", subject: "note", files } })
  await chooseFiles(attachmentPicker(), [
    new window.File(["one"], "first.txt"),
    new window.File(["two"], "second.txt"),
  ])
  await click(document.querySelector('[aria-label="移除附件 0.txt"]'))
  await click(document.querySelector('[aria-label="移除附件 1.txt"]'))
  const retry = document.querySelector('[aria-label="重试添加 first.txt"]')
  await act(async () => {
    retry.click()
    retry.click()
  })
  assert.equal(document.querySelectorAll('[aria-label="移除附件 first.txt"]').length, 1)
  assert.ok(rejectedList().querySelector('[aria-label="重试添加 second.txt"]'))
  await click(document.querySelector('[aria-label="重试添加 second.txt"]'))
  assert.equal(rejectedList(), null)
  assert.equal(document.querySelectorAll('[aria-label="移除附件 second.txt"]').length, 1)
})

test("a mixed batch keeps only rejected files for explicit retry and submits the chosen namesake", async (t) => {
  HTMLElement.prototype.scrollIntoView ??= () => {}
  const files = Array.from({ length: 19 }, (_, i) => new window.File([String(i)], i + ".txt"))
  const posted = Promise.withResolvers()
  const save = t.mock.method(api, "saveDraft", async (payload) => {
    posted.resolve(payload)
    return {
      ...payload,
      id: "d",
      imapModseq: 1,
      folder: "Drafts",
      bodyText: payload.text,
      attachments: payload.attachments.map(({ filename, contentBase64 }, i) => ({
        id: String(i + 1),
        messageId: "d",
        filename,
        sizeBytes: atob(contentBase64).length,
      })),
    }
  })
  await openComposer(t, {
    draft: { key: "forward", subject: "note", files },
    limits: { maxAttachmentMb: 1 },
  })
  await chooseFiles(attachmentPicker(), [
    new window.File([new Uint8Array(1024 * 1024 + 1)], "oversize.txt"),
    new window.File(["one"], "same.txt"),
    new window.File(["two"], "same.txt"),
  ])
  assert.ok(rejectedList().textContent.includes("2 个文件未添加"))
  assert.ok(rejectedList().textContent.includes("超过单个附件上限"))
  assert.ok(rejectedList().textContent.includes("附件数量已达上限"))
  assert.equal(button("重试添加"), undefined)
  await click(document.querySelector('[aria-label="移除附件 0.txt"]'))
  await click(document.querySelector('[aria-label="重试添加 same.txt"]'))
  assert.ok(rejectedList().textContent.includes("1 个文件未添加"))
  assert.equal(button("重试添加"), undefined)
  await act(async () => {
    button("存草稿").click()
    await posted.promise
  })
  const payload = await posted.promise
  assert.equal(save.mock.callCount(), 1)
  assert.deepEqual(
    payload.attachments.map((a) => atob(a.contentBase64)),
    [...files.slice(1).map((_, i) => String(i + 1)), "one", "two"]
  )
  assert.equal(unloadBlocked(), false)
  await click(document.querySelector('[aria-label="忽略 oversize.txt"]'))
  assert.equal(rejectedList(), null)
  assert.equal(unloadBlocked(), false)
})

for (const scheduled of [false, true]) {
  test(
    "rejected files require review before delivery and never enter the request, scheduled=" +
      scheduled,
    async (t) => {
      const submit = t.mock.method(api, scheduled ? "scheduleSend" : "send", async (payload) => ({
        ...payload,
        id: "delivery",
        folder: "Sent",
        bodyText: payload.text,
        snippet: payload.text,
        status: "pending",
      }))
      const { props } = await openComposer(t, {
        draft: { key: "prefill", subject: "note", text: "message", to: "a@example.org" },
        canSchedule: true,
        limits: { maxAttachmentMb: 1 },
      })
      await chooseFiles(attachmentPicker(), [
        new window.File([new Uint8Array(1024 * 1024 + 1)], "large.txt"),
      ])
      assert.equal(unloadBlocked(), false)
      await click(button(scheduled ? "定时" : "发送"))
      if (scheduled) await click(button("确认定时"))
      assert.ok(document.body.textContent.includes("有 1 个文件未添加，不会随邮件发送。"))
      assert.equal(submit.mock.callCount(), 0)
      await click(button(scheduled ? "继续定时发送" : "继续发送"))
      assert.deepEqual(submit.mock.calls[0].arguments[0].attachments, [])
      assert.equal(props.onSent.mock.callCount(), 1)
      assert.equal(rejectedList(), null)
    }
  )
}

test("a reduced attachment limit during confirmation stops delivery before reading files", async (t) => {
  const file = new window.File([new Uint8Array(1024 * 1024 + 1)], "large.txt")
  const read = t.mock.method(window.FileReader.prototype, "readAsDataURL", () => {})
  const send = t.mock.method(api, "send", async () => assert.fail())
  const { rerender, props } = await openComposer(t, {
    canManageDrafts: false,
    draft: { key: "limit-confirm", to: "a@example.org", text: "note", files: [file] },
    limits: { maxAttachmentMb: 2 },
  })
  await click(button("发送"))
  const confirm = button("继续发送")
  assert.ok(confirm)
  await rerender({ limits: { maxAttachmentMb: 1 } })
  await click(confirm)
  assert.equal(read.mock.callCount(), 0)
  assert.equal(send.mock.callCount(), 0)
  assert.equal(props.onSent.mock.callCount(), 0)
  assert.equal(button("发送").disabled, false)
  assert.ok(document.querySelector('[aria-label="移除附件 large.txt"]'))
})

for (const scheduled of [false, true]) {
  test("a reduced attachment limit during preflight stops delivery, scheduled=" + scheduled, async (t) => {
    const file = new window.File([new Uint8Array(1024 * 1024 + 1)], "large.txt")
    t.mock.method(window.FileReader.prototype, "readAsDataURL", function () {
      const bytes = btoa("a".repeat(file.size))
      Object.defineProperty(this, "result", { value: "data:text/plain;base64," + bytes })
      this.dispatchEvent(new Event("load"))
    })
    const gate = Promise.withResolvers()
    const preflight = t.mock.method(api, "scheduledSends", () => gate.promise)
    const submit = t.mock.method(api, scheduled ? "scheduleSend" : "send", async () => assert.fail())
    const draft = {
      key: "limit-preflight",
      id: "d",
      mailboxId: "box",
      imapModseq: 1,
      subject: "subject",
      text: "note",
      to: "a@example.org",
      files: [file],
    }
    t.mock.method(api, "message", async () => ({ ...draft, folder: "Drafts" }))
    const { rerender, props } = await openComposer(t, {
      draft,
      canSchedule: true,
      canManageDrafts: false,
      limits: { maxAttachmentMb: 2 },
    })
    if (scheduled) await click(button("定时"))
    await click(button(scheduled ? "确认定时" : "发送"))
    assert.equal(preflight.mock.callCount(), 1)
    await rerender({ limits: { maxAttachmentMb: 1 } })
    await act(async () => gate.resolve({ items: [] }))
    assert.equal(submit.mock.callCount(), 0)
    assert.equal(props.onSent.mock.callCount(), 0)
    assert.ok(document.querySelector('[aria-label="移除附件 large.txt"]'))
  })
}

for (const stage of ["encoding", "preflight"]) {
  test("a reduced draft attachment limit preserves the edited body and original files during " + stage, async (t) => {
    const original = new window.File(["old"], "old.txt")
    const large = new window.File([new Uint8Array(1024 * 1024 + 1)], "large.txt")
    const readers = []
    t.mock.method(window.FileReader.prototype, "readAsDataURL", function (file) {
      readers.push({ reader: this, file })
    })
    const finishReads = () => act(async () => {
      for (const { reader, file } of readers.splice(0)) {
        const bytes = file === original ? btoa("old") : btoa("a".repeat(file.size))
        Object.defineProperty(reader, "result", { value: "data:text/plain;base64," + bytes })
        reader.dispatchEvent(new Event("load"))
      }
    })
    const gate = Promise.withResolvers()
    const preflight = t.mock.method(api, "scheduledSends", () => gate.promise)
    const attachments = [{ id: "original", messageId: "d", filename: original.name, sizeBytes: original.size }]
    const save = t.mock.method(api, "saveDraft", async (payload) => {
      if (payload.attachments?.some((item) => item.filename === large.name)) {
        throw new ApiError(400, "attachment size exceeds permission limit: max 1 MB")
      }
      return { ...payload, id: "d", folder: "Drafts", imapModseq: 2, bodyText: payload.text, attachments }
    })
    const { rerender, subject } = await openComposer(t, {
      canSchedule: true,
      limits: { maxAttachmentMb: 2 },
      draft: {
        key: "draft-limit",
        id: "d",
        mailboxId: "box",
        imapModseq: 1,
        text: "keep this body",
        subject: "original",
        files: [original],
        attachmentIds: ["original"],
      },
    })
    await chooseFiles(attachmentPicker(), [large])
    await input(subject, "edited")
    await click(button("存草稿"))
    assert.equal(readers.length, 2)
    if (stage === "preflight") {
      await finishReads()
      assert.equal(preflight.mock.callCount(), 1)
    }
    await rerender({ limits: { maxAttachmentMb: 1 } })
    if (stage === "encoding") await finishReads()
    await act(async () => gate.resolve({ items: [] }))

    assert.equal(save.mock.callCount(), 1)
    assert.equal(preflight.mock.callCount(), 1)
    const [payload, id] = save.mock.calls[0].arguments
    assert.equal(id, "d")
    assert.equal(payload.baseModseq, 1)
    assert.equal(payload.subject, "edited")
    assert.equal(payload.text, "keep this body")
    assert.equal(payload.attachments, undefined)
    assert.ok(button("重试保存"))
    assert.ok(unloadBlocked())
    assert.ok(document.querySelector('[aria-label="移除附件 large.txt"]'))
  })
}

test("switching accounts unmounts the previous message and aborts a pending attachment read", async (t) => {
  const read = t.mock.method(window.FileReader.prototype, "readAsDataURL", () => {})
  const abort = t.mock.method(window.FileReader.prototype, "abort")
  const save = t.mock.method(api, "saveDraft", async () => assert.fail())
  const { client, subject, runTimers } = await openComposer(t, {
    draft: { key: "old", text: "previous message", files: [new window.File(["x"], "notes.txt")] },
  })
  await input(subject, "edited")
  await click(button("存草稿"))
  assert.equal(read.mock.callCount(), 1)
  assert.ok(unloadBlocked())
  await act(async () => startAuthSession(client))
  assert.equal(subject.isConnected, false)
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(abort.mock.callCount(), 1)
  assert.equal(unloadBlocked(), false)
  await runTimers()
  assert.equal(save.mock.callCount(), 0)
})

const templateMailbox = { id: "box", address: "me@example.org", status: "active", userId: "owner" }
const templatePermissions = ["mail.access", "mail.messages.read", "mail.messages.drafts"]
async function openTemplates(
  t,
  { mailbox = templateMailbox, permissions = templatePermissions, draft, verified = true, selection } = {}
) {
  const result = await openComposer(t, { mailbox, draft })
  const identity = { user: { id: "owner", role: "user", permissions } }
  if (verified) {
    t.mock.method(api, "me", async () => identity)
    const { fetchMe } = await import("@/hooks/use-me")
    await result.client.fetchQuery({ queryKey: ["me"], queryFn: fetchMe })
  } else result.client.setQueryData(["me"], identity)
  if (selection) {
    const editor = document.querySelector(".ProseMirror").editor
    await act(async () => editor.commands.setTextSelection(selection))
  }
  await click(document.querySelector('[aria-label="模板"]'))
  return result
}

const templateRow = (id) => ({
  id,
  mailboxId: "box",
  folder: "Drafts",
  subject: id,
  from: "me@example.org",
  snippet: "sample",
  isRead: false,
  isStarred: false,
  imapModseq: 2,
})
const previewDraft = (id) => document.querySelector('[aria-label="预览草稿 ' + id + '"]')
const useDraftSubject = () => document.querySelector('[role="checkbox"][aria-label="同时填入草稿主题"]')

test("draft template subject is opt-in and uses only the verified detail when inserted", async (t) => {
  const rows = [templateRow("source"), templateRow("untitled")]
  t.mock.method(api, "messages", async () => ({ items: rows }))
  t.mock.method(api, "message", async (id) => ({
    ...templateRow(id),
    subject: id === "source" ? "  更新\r\n  计划\tQ1  " : "(无主题)",
    to: ["other@example.org"],
    bcc: ["private@example.org"],
    hasAttachments: true,
    bodyText: "draft body",
  }))
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload, id: "copy", imapModseq: 1, folder: "Drafts", bodyText: payload.text,
  }))
  const { subject, runTimers } = await openTemplates(t, {
    draft: { key: "use-subject", to: "me@example.org" },
  })
  await click(button("从当前邮箱的草稿中选择"))
  await click(previewDraft("untitled"))
  assert.equal(useDraftSubject(), null)
  await click(button("返回列表"))
  await click(previewDraft("source"))
  assert.equal(useDraftSubject().getAttribute("aria-checked"), "false")
  await click(useDraftSubject())
  await runTimers()
  assert.equal(subject.value, "")
  assert.equal(save.mock.callCount(), 0)
  await click(button("返回列表"))
  await click(previewDraft("source"))
  assert.equal(useDraftSubject().getAttribute("aria-checked"), "false")
  await click(useDraftSubject())
  await click(button("插入正文"))
  assert.equal(subject.value, "更新 计划 Q1")
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  const [payload, id] = save.mock.calls[0].arguments
  assert.equal(id, undefined)
  assert.equal(payload.subject, subject.value)
  assert.equal(payload.text, "draft body")
  assert.deepEqual(payload.to, ["me@example.org"])
  assert.deepEqual(payload.bcc, [])
  assert.equal(payload.attachments, undefined)
  assert.equal(unloadBlocked(), false)
})

test("replacing a selection with identical draft text still saves the chosen subject", async (t) => {
  const row = templateRow("subject")
  t.mock.method(api, "messages", async () => ({ items: [row] }))
  t.mock.method(api, "message", async () => ({ ...row, bodyText: "same" }))
  const save = t.mock.method(api, "saveDraft", async (payload) => ({
    ...payload, id: "new", imapModseq: 1, folder: "Drafts", bodyText: payload.text,
  }))
  const { subject, runTimers } = await openTemplates(t, {
    draft: { key: "same", text: "same" },
    selection: { from: 1, to: 5 },
  })
  const editor = document.querySelector(".ProseMirror").editor
  await click(button("从当前邮箱的草稿中选择"))
  await click(previewDraft("subject"))
  await click(useDraftSubject())
  await click(button("替换选中文本"))
  assert.equal(subject.value, "subject")
  assert.equal(editor.getText(), "same")
  assert.ok(unloadBlocked())
  await runTimers()
  assert.equal(save.mock.callCount(), 1)
  assert.equal(save.mock.calls[0].arguments[0].subject, "subject")
})

for (const change of ["late subject", "body changed", "no opt-in"]) {
  test("draft template protects the current subject on " + change, async (t) => {
    t.mock.method(api, "messages", async () => ({ items: [templateRow("source")] }))
    t.mock.method(api, "message", async () => ({ ...templateRow("source"), bodyText: "template" }))
    const { subject } = await openTemplates(t)
    await click(button("从当前邮箱的草稿中选择"))
    await click(previewDraft("source"))
    assert.ok(useDraftSubject())
    if (change !== "no opt-in") await click(useDraftSubject())
    if (change === "late subject") {
      await input(subject, "keep me")
      assert.equal(useDraftSubject(), null)
    }
    const editor = document.querySelector(".ProseMirror").editor
    if (change === "body changed") await act(async () => editor.commands.insertContent("new"))
    await click(button("插入正文"))
    assert.equal(subject.value, change === "late subject" ? "keep me" : "")
    assert.equal(editor.getText(), change === "body changed" ? "new" : "template")
  })
}

test("search and page through own draft templates, preview only the authored text and save into the current draft", async (t) => {
  const list = t.mock.method(api, "messages", async (_folder, q, cursor) => {
    if (!q) return { items: [templateRow("current")] }
    return cursor
      ? { items: [templateRow("source")] }
      : { items: [templateRow("first")], nextCursor: "next" }
  })
  const detail = t.mock.method(api, "message", async (id) => ({
    ...templateRow(id),
    to: ["other@example.org"],
    bcc: ["private@example.org"],
    hasAttachments: true,
    bodyText: "hello\noriginal quote",
    bodyHtml: "<p><strong>hello</strong> &lt;tag&gt;</p><blockquote>original quote</blockquote>",
  }))
  const save = t.mock.method(api, "saveDraft", async (payload, id) => ({
    ...payload,
    id,
    bodyText: payload.text,
    folder: "Drafts",
    imapModseq: 3,
  }))
  const send = t.mock.method(api, "send", async () => assert.fail())
  const { client, runTimers } = await openTemplates(t, {
    draft: {
      key: "current",
      id: "current",
      mailboxId: "box",
      imapModseq: 2,
      subject: "keep",
      to: "a@example.org",
      text: " tail",
    },
  })
  assert.equal(list.mock.callCount(), 0)
  await click(button("从当前邮箱的草稿中选择"))
  assert.equal(previewDraft("current"), null)
  await input(document.querySelector('[aria-label="搜索草稿"]'), "  report ")
  await click(button("搜索"))
  assert.ok(previewDraft("first"))
  await click(button("下一页"))
  assert.deepEqual(list.mock.calls.at(-1).arguments.slice(0, 4), [
    "Drafts",
    "report",
    "next",
    "box",
  ])
  assert.equal(detail.mock.callCount(), 0)
  await click(previewDraft("source"))
  assert.equal(detail.mock.calls[0].arguments[1].markRead, false)
  assert.equal(document.getElementById("compose-template-text").value, "hello <tag>")
  assert.equal(useDraftSubject(), null)
  assert.equal(save.mock.callCount(), 0)
  await click(button("插入正文"))
  await runTimers()
  assert.equal(send.mock.callCount(), 0)
  assert.equal(save.mock.callCount(), 1)
  const [payload, id] = save.mock.calls[0].arguments
  assert.equal(id, "current")
  assert.equal(payload.subject, "keep")
  assert.equal(payload.text, "hello <tag> tail")
  assert.deepEqual(payload.to, ["a@example.org"])
  assert.deepEqual(payload.bcc, [])
  assert.equal(payload.attachments, undefined)
  assert.equal(
    client
      .getQueryCache()
      .getAll()
      .some((q) => q.queryKey.includes("source")),
    false
  )
})

test("copying an edited draft template preserves the compose body and supports retry", async (t) => {
  const row = templateRow("source")
  t.mock.method(api, "messages", async () => ({ items: [row] }))
  t.mock.method(api, "message", async () => ({ ...row, bodyText: "source text" }))
  const save = t.mock.method(api, "saveDraft", async () => assert.fail("copy must not save"))
  let denied = true
  const writeText = t.mock.fn(async () => {
    if (denied) throw new Error("clipboard denied")
  })
  const secureContext = Object.getOwnPropertyDescriptor(window, "isSecureContext")
  const clipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard")
  Object.defineProperty(window, "isSecureContext", { configurable: true, value: true })
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } })
  t.after(() => {
    if (secureContext) Object.defineProperty(window, "isSecureContext", secureContext)
    else delete window.isSecureContext
    if (clipboard) Object.defineProperty(navigator, "clipboard", clipboard)
    else delete navigator.clipboard
  })
  const { runTimers } = await openTemplates(t, {
    draft: { key: "copy-template", text: "original compose body" },
  })
  function Notice() {
    return createElement("output", null, useToasts()[0]?.title)
  }
  const host = document.createElement("div")
  document.body.append(host)
  const notices = createRoot(host)
  t.after(async () => {
    await act(async () => notices.unmount())
    host.remove()
  })
  await act(async () => notices.render(createElement(Notice)))
  await click(button("从当前邮箱的草稿中选择"))
  await click(previewDraft("source"))
  const editor = document.getElementById("compose-template-text")
  const setText = (value) =>
    act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(editor, value)
      editor.dispatchEvent(new Event("input", { bubbles: true }))
    })
  await setText("  ")
  assert.ok(button("复制文本").disabled)
  const edited = " edited <text>\nsecond line "
  await setText(edited)
  await click(button("复制文本"))
  assert.equal(host.textContent, "复制失败，请手动选择文本")
  assert.equal(editor.value, edited)
  denied = false
  await click(button("复制文本"))
  assert.equal(host.textContent, "已复制")
  assert.deepEqual(writeText.mock.calls.map(({ arguments: args }) => args), [[edited], [edited]])
  assert.equal(document.querySelector(".tiptap").textContent, "original compose body")
  assert.ok(editor.isConnected)
  await runTimers()
  assert.equal(save.mock.callCount(), 0)
})

test("template details fail closed on wrong ownership, moved drafts and snippet-only responses", async (t) => {
  const row = templateRow("source")
  t.mock.method(api, "messages", async () => ({ items: [row] }))
  let response
  t.mock.method(api, "message", async () => response)
  await openTemplates(t)
  await click(button("从当前邮箱的草稿中选择"))
  for (const change of [
    { mailboxId: "elsewhere" },
    { id: "other" },
    { folder: "Sent" },
    { externalAccountId: "other" },
    { bodyText: undefined },
  ]) {
    response = { ...row, bodyText: "do not insert", ...change }
    await click(previewDraft("source"))
    assert.equal(document.getElementById("compose-template-text"), null)
    assert.ok(document.body.textContent.includes("无法加载草稿正文"))
  }
  assert.equal(unloadBlocked(), false)
})

test("new template choices cancel prior previews and ignore out-of-order responses", async (t) => {
  const gate = Promise.withResolvers()
  t.mock.method(api, "messages", async () => ({ items: [templateRow("one"), templateRow("two")] }))
  const detail = t.mock.method(api, "message", async (id) => {
    if (id === "one") await gate.promise
    return { ...templateRow(id), bodyText: id }
  })
  await openTemplates(t)
  await click(button("从当前邮箱的草稿中选择"))
  await click(previewDraft("one"))
  await click(previewDraft("two"))
  assert.equal(detail.mock.calls[0].arguments[1].signal.aborted, true)
  await act(async () => gate.resolve())
  assert.equal(document.getElementById("compose-template-text").value, "two")
  await click(button("返回列表"))
  assert.ok(previewDraft("one"))
  assert.equal(unloadBlocked(), false)
})

for (const [reason, options] of [
  ["unverified identity", { verified: false }],
  ["no read permission", { permissions: ["mail.access", "mail.messages.drafts"] }],
  ["shared mailbox", { mailbox: { ...templateMailbox, access: "read" } }],
  ["other mailbox owner", { mailbox: { ...templateMailbox, userId: "other" } }],
]) {
  test("built-in templates remain available without draft reads for " + reason, async (t) => {
    const list = t.mock.method(api, "messages", async () => assert.fail())
    await openTemplates(t, options)
    assert.equal(button("从当前邮箱的草稿中选择"), undefined)
    assert.ok(document.querySelector('[aria-label="会议纪要"]'))
    assert.equal(list.mock.callCount(), 0)
  })
}

test("draft template search cancels stale pages and rejects crossed mailbox results before rendering", async (t) => {
  const gate = Promise.withResolvers()
  const list = t.mock.method(api, "messages", async (_folder, q) => {
    if (!q) await gate.promise
    if (q === "bad") return { items: [{ ...templateRow("wrong"), mailboxId: "other" }] }
    return { items: [templateRow(q || "stale")] }
  })
  await openTemplates(t)
  await click(button("从当前邮箱的草稿中选择"))
  const search = document.querySelector('[aria-label="搜索草稿"]')
  await input(search, "latest")
  await click(button("搜索"))
  assert.equal(list.mock.calls[0].arguments.at(-1).aborted, true)
  await act(async () => gate.resolve())
  assert.ok(previewDraft("latest"))
  assert.equal(previewDraft("stale"), null)
  await input(search, "bad")
  await click(button("搜索"))
  assert.equal(previewDraft("latest"), null)
  assert.equal(previewDraft("wrong"), null)
  assert.ok(button("重试"))
})

for (const stage of ["send", "schedule", "cleanup"]) {
  test(
    "a recipient committed during " + stage + " survives the original receipt in a new draft",
    async (t) => {
      const draft = {
        key: "d",
        id: "d",
        mailboxId: "box",
        imapModseq: 1,
        subject: "note",
        text: "body",
        to: "old@example.org",
      }
      const gate = Promise.withResolvers()
      const scheduled = stage === "schedule"
      t.mock.method(api, "scheduledSends", async () => ({ items: [] }))
      const submit = t.mock.method(api, scheduled ? "scheduleSend" : "send", async (payload) => {
        if (stage !== "cleanup") await gate.promise
        return {
          ...payload,
          id: "sent",
          folder: "Sent",
          bodyText: payload.text,
          snippet: payload.text,
          status: "pending",
        }
      })
      const read = t.mock.method(api, "message", async () => {
        if (stage === "cleanup") await gate.promise
        return { ...draft, folder: "Drafts" }
      })
      const remove = t.mock.method(api, "deleteDraft", async () => ({ ok: true }))
      const save = t.mock.method(api, "saveDraft", async (payload) => ({
        ...payload,
        id: "copy",
        folder: "Drafts",
        imapModseq: 2,
        bodyText: payload.text,
      }))
      const { props, runTimers } = await openComposer(t, { draft, canSchedule: scheduled })
      if (scheduled) await click(button("定时"))
      await click(button(scheduled ? "确认定时" : "发送"))
      assert.equal(submit.mock.callCount(), 1)
      if (stage === "cleanup") assert.equal(read.mock.callCount(), 1)
      await finishRecipientComposition(
        document.querySelector('input[name="to"]'),
        "new@example.org"
      )
      assert.ok(unloadBlocked())
      await act(async () => gate.resolve())
      await runTimers()
      assert.equal(props.onSent.mock.callCount(), 0)
      assert.equal(remove.mock.callCount(), 0)
      assert.equal(save.mock.callCount(), 1)
      const [copy, id] = save.mock.calls[0].arguments
      assert.equal(id, undefined)
      assert.equal(copy.baseModseq, undefined)
      assert.deepEqual(copy.to, ["new@example.org"])
      assert.notEqual(copy.clientToken, submit.mock.calls[0].arguments[0].clientToken)
      assert.equal(unloadBlocked(), false)
      await click(button("发送"))
      assert.ok(button("继续发送"))
      assert.equal(submit.mock.callCount(), 1)
    }
  )
}

test("without draft permission a late edit remains protected after delivery", async (t) => {
  const gate = Promise.withResolvers()
  t.mock.method(api, "send", async (payload) => {
    await gate.promise
    return { ...payload, id: "sent", folder: "Sent", bodyText: payload.text }
  })
  const save = t.mock.method(api, "saveDraft", async () => assert.fail())
  const { props } = await openComposer(t, {
    draft: { key: "new", subject: "note", text: "body", to: "old@example.org" },
    canManageDrafts: false,
  })
  await click(button("发送"))
  await finishRecipientComposition(document.querySelector('input[name="to"]'), "new@example.org")
  await act(async () => gate.resolve())
  assert.ok(unloadBlocked())
  assert.equal(props.onSent.mock.callCount(), 0)
  await click(button("取消"))
  assert.ok(button("仍然关闭"))
  assert.equal(save.mock.callCount(), 0)
})

test("draft template preview keeps table cells distinct and omits hidden content and styles", async (t) => {
  const row = templateRow("source")
  t.mock.method(api, "messages", async () => ({ items: [row] }))
  t.mock.method(api, "message", async () => ({
    ...row,
    bodyHtml: [
      "<p>Report</p><style>p{color:red}</style>",
      '<div hidden>private</div><span style="display: none">internal</span>',
      "<table><tr><th>Units</th><th>Price</th></tr><tr><td>1</td><td>20</td></tr></table>",
      "<blockquote>original</blockquote>",
    ].join(""),
  }))
  await openTemplates(t)
  await click(button("从当前邮箱的草稿中选择"))
  await click(previewDraft("source"))
  const expected = "Report\nUnits\tPrice\n1\t20"
  assert.equal(document.getElementById("compose-template-text").value, expected)
  await click(button("插入正文"))
  assert.equal(
    document.querySelector(".ProseMirror").editor.getText({ blockSeparator: "\n" }),
    expected
  )
})

for (const pending of [true, false]) {
  test(
    "autosave cannot turn the current draft into its own template, pending=" + pending,
    async (t) => {
      const save = Promise.withResolvers()
      const detail = Promise.withResolvers()
      const row = templateRow("creating")
      t.mock.method(api, "messages", async () => ({ items: [row, templateRow("other")] }))
      const read = t.mock.method(api, "message", async () => {
        if (pending) await detail.promise
        return { ...row, bodyText: "my own draft" }
      })
      t.mock.method(api, "saveDraft", async (payload) => {
        await save.promise
        return { ...row, ...payload, bodyText: payload.text }
      })
      const { subject, runTimers } = await openTemplates(t, {
        draft: { key: "compose", text: "my own draft" },
      })
      await input(subject, "creating")
      await runTimers()
      await click(button("从当前邮箱的草稿中选择"))
      await click(previewDraft("creating"))
      assert.equal(!!document.getElementById("compose-template-text"), !pending)
      await act(async () => save.resolve())
      if (pending) assert.ok(read.mock.calls[0].arguments[1].signal.aborted)
      await act(async () => detail.resolve())
      if (!pending) {
        assert.ok(button("插入正文").disabled)
        assert.ok(document.body.textContent.includes("这是正在编辑的草稿"))
        await click(button("返回列表"))
      }
      assert.ok(!document.getElementById("compose-template-text"))
      assert.equal(previewDraft("creating"), null)
      assert.ok(previewDraft("other"))
    }
  )
}

test("draft template paging reuses recent summaries, refreshes on search and always rereads the source", async (t) => {
  const list = t.mock.method(api, "messages", async (_folder, q, cursor) => ({
    items: [templateRow((q || "all") + (cursor || "first"))],
    nextCursor: cursor ? undefined : "second",
  }))
  let text = "first version"
  const detail = t.mock.method(api, "message", async (id) => ({
    ...templateRow(id),
    bodyText: text,
  }))
  await openTemplates(t)
  await click(button("从当前邮箱的草稿中选择"))
  const search = document.querySelector('[aria-label="搜索草稿"]')
  for (let i = 0; i < 2; i++) {
    await click(button("下一页"))
    assert.ok(previewDraft("allsecond"))
    await click(button("上一页"))
    assert.ok(previewDraft("allfirst"))
  }
  assert.equal(list.mock.callCount(), 2)
  for (const version of ["first version", "updated"]) {
    text = version
    await click(previewDraft("allfirst"))
    assert.equal(document.getElementById("compose-template-text").value, version)
    await click(button("返回列表"))
  }
  assert.equal(detail.mock.callCount(), 2)
  await input(search, "  report  ")
  await click(button("搜索"))
  assert.equal(search.value, "report")
  assert.ok(previewDraft("reportfirst"))
  await input(search, "unsubmitted")
  await click(button("下一页"))
  assert.equal(search.value, "report")
  assert.ok(previewDraft("reportsecond"))
  await click(button("上一页"))
  await click(button("搜索"))
  assert.equal(list.mock.callCount(), 5)
  await click(button("返回模板"))
  await click(button("从当前邮箱的草稿中选择"))
  assert.equal(list.mock.callCount(), 6)
  assert.ok(previewDraft("allfirst"))
})

test("draft template focus follows search, preview and return without reloading the list", async (t) => {
  const list = t.mock.method(api, "messages", async () => ({
    items: [templateRow("one"), templateRow("two")],
  }))
  t.mock.method(api, "message", async (id) => ({ ...templateRow(id), bodyText: id }))
  await openTemplates(t)
  await click(button("从当前邮箱的草稿中选择"))
  const search = document.querySelector('[aria-label="搜索草稿"]')
  assert.ok(document.activeElement === search, "entering draft mode focuses search")
  const source = previewDraft("two")
  await act(async () => source.focus())
  await click(source)
  const editor = document.getElementById("compose-template-text")
  assert.ok(document.activeElement === editor, "opening a draft focuses the preview editor")
  await act(async () => {
    Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, "value").set.call(
      editor,
      "reviewed"
    )
    editor.dispatchEvent(new Event("input", { bubbles: true }))
  })
  assert.ok(document.activeElement === editor, "editing keeps focus in the preview editor")
  assert.ok(unloadBlocked())
  await click(button("返回列表"))
  assert.equal(editor.value, "reviewed")
  await click(button("放弃修改"))
  assert.equal(unloadBlocked(), false)
  assert.ok(document.activeElement === source, "returning to the list focuses the source row")
  assert.equal(list.mock.callCount(), 1)
  await click(button("返回模板"))
  assert.ok(document.activeElement === button("从当前邮箱的草稿中选择"))
})

test("Escape clears draft search without dismissing templates or fetching for unsubmitted input", async (t) => {
  const list = t.mock.method(api, "messages", async () => ({ items: [templateRow("one")] }))
  await openTemplates(t)
  await click(button("从当前邮箱的草稿中选择"))
  const search = document.querySelector('[aria-label="搜索草稿"]')
  const escape = (options = {}) =>
    act(async () => {
      search.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true, ...options })
      )
    })
  await input(search, "editing")
  await escape({ isComposing: true })
  await escape({ keyCode: 229 })
  assert.ok(search.isConnected)
  assert.equal(search.value, "editing")
  await escape()
  assert.ok(search.isConnected)
  assert.equal(search.value, "")
  assert.ok(previewDraft("one"))
  assert.equal(list.mock.callCount(), 1)
  await input(search, "report")
  await click(button("搜索"))
  await input(search, "")
  await escape()
  assert.ok(search.isConnected)
  assert.deepEqual(list.mock.calls.map((call) => call.arguments[1]), ["", "report", ""])
  await escape()
  assert.ok(!search.isConnected)
  assert.ok(document.querySelector(".ProseMirror"))
})

for (const pending of ["page", "preview"]) {
  test("clearing a paged draft filter ignores a late " + pending, async (t) => {
    const gate = Promise.withResolvers()
    const list = t.mock.method(api, "messages", async (_folder, q, cursor) => {
      if (cursor && pending === "page") await gate.promise
      return { items: [templateRow(cursor || q || "all")], nextCursor: cursor ? undefined : "more" }
    })
    const detail = t.mock.method(api, "message", async (id) => {
      await gate.promise
      return { ...templateRow(id), bodyText: "late preview" }
    })
    await openTemplates(t)
    await click(button("从当前邮箱的草稿中选择"))
    const search = document.querySelector('[aria-label="搜索草稿"]')
    await input(search, "report")
    await click(button("搜索"))
    await click(button("下一页"))
    if (pending === "preview") await click(previewDraft("more"))
    const signal =
      pending === "preview"
        ? detail.mock.calls[0].arguments[1].signal
        : list.mock.calls.at(-1).arguments.at(-1)
    await click(document.querySelector('[aria-label="清除草稿搜索"]'))
    assert.ok(signal.aborted)
    await act(async () => gate.resolve())
    assert.equal(search.value, "")
    assert.ok(document.activeElement === search)
    assert.ok(previewDraft("all"))
    assert.equal(button("上一页"), undefined)
    assert.equal(document.getElementById("compose-template-text"), null)
    assert.equal(list.mock.callCount(), 4)
    assert.deepEqual(list.mock.calls.at(-1).arguments.slice(1, 3), ["", ""])
  })
}

test("draft template searches share the pending first page and expire old summaries", async (t) => {
  let now = performance.now()
  t.mock.method(performance, "now", () => now)
  const gate = Promise.withResolvers()
  const list = t.mock.method(api, "messages", async (_folder, q, cursor) => {
    await gate.promise
    return { items: [templateRow(cursor || "start")], nextCursor: cursor ? undefined : "more" }
  })
  await openTemplates(t)
  await click(button("从当前邮箱的草稿中选择"))
  await click(button("搜索"))
  assert.equal(list.mock.callCount(), 1)
  assert.equal(list.mock.calls[0].arguments.at(-1).aborted, false)
  await act(async () => gate.resolve())
  await click(button("下一页"))
  now += 30_000
  await click(button("上一页"))
  assert.equal(list.mock.callCount(), 3)
  assert.ok(previewDraft("start"))
})

test("a calendar can omit reminders, restore custom minutes and reset after insertion", async (t) => {
  const scroll = HTMLElement.prototype.scrollIntoView
  HTMLElement.prototype.scrollIntoView = () => {}
  t.after(() => {
    if (scroll) HTMLElement.prototype.scrollIntoView = scroll
    else delete HTMLElement.prototype.scrollIntoView
  })
  await openComposer(t)
  const calendar = document.querySelector('[aria-label="日程"]')
  await click(calendar)
  await input(document.querySelector('input[name="title"]'), "Quiet event")
  const reminder = () => document.querySelector('[role="combobox"][aria-label="提醒"]')
  const key = (element, key) => act(async () => {
    element.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }))
  })
  await key(reminder(), "Enter")
  const none = [...document.querySelectorAll('[role="option"]')].find((el) => el.textContent === "不提醒")
  await key(none, "Enter")
  assert.equal(reminder().textContent, "不提醒")
  for (const name of ["Duration", "Reminder"]) {
    const toggle = document.getElementById("schedule-custom-" + name.toLowerCase())
    const minutes = () => document.querySelector('input[name="custom' + name + '"]')
    await click(toggle)
    await input(minutes(), "47")
    await click(toggle)
    await click(toggle)
    assert.equal(minutes().value, "47")
    if (name === "Reminder") await click(toggle)
  }
  assert.equal(reminder().textContent, "不提醒")
  await click(button("确定"))
  const card = document.querySelector("[data-schedule-card]")
  assert.match(card.textContent, /提醒：不提醒/)
  assert.match(card.textContent, /持续：47分钟/)
  assert.ok(document.body.textContent.includes("Quiet-event.ics"))
  await click(calendar)
  assert.equal(reminder().textContent, "15分钟前")
  await click(document.getElementById("schedule-custom-duration"))
  assert.equal(document.querySelector('input[name="customDuration"]').value, "60")
})

test("calendar lunar reference updates with the first day and clearly labels Gregorian recurrence", async (t) => {
  await openComposer(t)
  await click(document.querySelector('[aria-label="日程"]'))
  await input(document.querySelector('input[name="title"]'), "Holiday")
  await click(document.getElementById("schedule-all-day"))
  const start = document.querySelector('input[name="start"]')
  await input(start, "2026-02-18")
  await click(document.getElementById("schedule-lunar"))
  const note = () => start.form.querySelector('[role="status"]').textContent
  assert.match(note(), /公历/)
  const first = note()
  await input(start, "2026-02-17")
  assert.notEqual(note(), first)
  assert.match(note(), /正月/)
  await click(button("确定"))
  assert.match(document.querySelector("[data-schedule-card]").textContent, /首日农历.*正月/)
})

test("an unused custom duration cannot block an all-day calendar attachment", async (t) => {
  await openComposer(t)
  await click(document.querySelector('[aria-label="日程"]'))
  await input(document.querySelector('input[name="title"]'), "Retreat")
  await click(document.getElementById("schedule-custom-duration"))
  const duration = document.querySelector('input[name="customDuration"]')
  await input(duration, "")
  assert.equal(duration.checkValidity(), false)
  const allDay = document.getElementById("schedule-all-day")
  await click(allDay)
  assert.ok(duration.form.checkValidity())
  await click(allDay)
  assert.equal(duration.checkValidity(), false)
  await click(allDay)
  await click(button("确定"))
  assert.ok(document.querySelector("[data-schedule-card]").textContent.includes("全天"))
  assert.ok(document.body.textContent.includes("Retreat.ics"))
})

for (const scheduled of [false, true]) {
  test(
    "a late edit stays protected when delivery fails without recovery, scheduled=" + scheduled,
    async (t) => {
      const draft = {
        key: "existing",
        id: "d",
        imapModseq: 1,
        mailboxId: "box",
        subject: "note",
        text: "body",
        to: "old@example.org",
      }
      const gate = Promise.withResolvers()
      t.mock.method(api, "scheduledSends", async () => ({ items: [] }))
      t.mock.method(api, "message", async () => ({ ...draft, folder: "Drafts" }))
      const submit = t.mock.method(api, scheduled ? "scheduleSend" : "send", () => gate.promise)
      const save = t.mock.method(api, "saveDraft", async () => assert.fail())
      const { props, runTimers } = await openComposer(t, {
        draft,
        canSchedule: scheduled,
        canManageDrafts: scheduled,
      })
      if (scheduled) await click(button("定时"))
      await click(button(scheduled ? "确认定时" : "发送"))
      assert.equal(submit.mock.callCount(), 1)
      await finishRecipientComposition(
        document.querySelector('input[name="to"]'),
        "new@example.org"
      )
      await act(async () => gate.reject(new ApiError(0, "timeout")))
      await runTimers()
      assert.ok(unloadBlocked())
      await click(button("取消"))
      assert.ok(button("仍然关闭"))
      assert.equal(save.mock.callCount(), 0)
      assert.equal(props.onOpenChange.mock.callCount(), 0)
    }
  )
}
