import { QueryClient } from "@tanstack/react-query"
import { startAuthSession } from "./auth-session"
import assert from "node:assert/strict"
import { test } from "node:test"
import { MAX_TOTAL_ATTACHMENT_BYTES } from "./mail-size"
import { filterMailAttachments, inlineImageSources } from "./mail-format"
import {
  attachmentFilesFromMessage,
  fetchMailAttachment,
  loadAttachmentBlob,
  isPdfAttachment,
  previewImageMime,
  readPreviewBlob,
} from "./mail-attachment-download"

test("PDF extension cannot override a specific MIME or bypass text preview limits", () => {
  for (const type of ["text/plain; charset=utf-8", "text/html", "image/svg+xml", "image/png"]) {
    assert.equal(isPdfAttachment("invoice.pdf", type), false)
  }
  assert.equal(isPdfAttachment("scan", " Application/PDF; name=scan "), true)
  for (const type of ["", " Application/Octet-Stream; name=scan "]) {
    assert.equal(isPdfAttachment("scan.PdF", type), true)
    assert.equal(isPdfAttachment("scan.pdf.html", type), false)
  }
})

test("preview uses a raster image extension only for missing or generic MIME", () => {
  for (const type of ["", " Application/Octet-Stream; name=file "]) {
    assert.equal(previewImageMime("photo.1.JPG", type), "image/jpeg")
    assert.equal(previewImageMime("截图.PnG", type), "image/png")
    assert.equal(previewImageMime("photo.avif", type), "image/avif")
    for (const filename of ["file.svg", "a.jpg.html", "png", "image.heic", "a.constructor"]) {
      assert.equal(previewImageMime(filename, type), "")
    }
  }
  assert.equal(previewImageMime("a.png", "IMAGE/WEBP; x=1"), "image/webp")
  for (const type of ["text/html", "image/svg+xml", "text/plain", "image/unknown"]) {
    assert.equal(previewImageMime("a.png", type), "")
  }
})

const headers = { "Content-Disposition": 'attachment; filename="test.txt"' }
const attachment = {
  id: "a",
  messageId: "m",
  filename: "a.txt",
  contentType: "text/plain",
  sizeBytes: 3,
  createdAt: "",
}
const message = { id: "m", hasAttachments: true, attachments: [attachment] }

test("duplicate part IDs cannot label the same download as two different files", async () => {
  const photo = { ...attachment, contentType: "image/png", contentId: "photo", filename: "a.png" }
  const second = { ...photo, filename: "b.png", contentId: "other" }
  const valid = { ...photo, id: "c", filename: "c.png", contentId: "valid" }
  const foreign = { ...valid, messageId: "elsewhere", filename: "d.png" }
  const source = { ...message, attachments: [photo, valid, second, foreign] }
  assert.deepEqual(filterMailAttachments(source, source.attachments, "b.png"), {
    matches: [],
    total: 1,
    invalidCount: 3,
  })
  assert.deepEqual({ ...inlineImageSources(source) }, { valid: "/api/mail/attachments/c?inline=1" })
  const requests: string[] = []
  const result = await attachmentFilesFromMessage(source, true, async (url) => {
    requests.push(String(url))
    return new Response("abc", { headers })
  })
  assert.deepEqual(requests, ["/api/mail/attachments/c"])
  assert.deepEqual(result.missing, ["a.png", "b.png", "d.png"])
  assert.deepEqual(
    result.files.map((file) => file.name),
    ["c.png"]
  )
})

test("invalid display sizes and blank filenames do not break valid reader rows", () => {
  for (const change of [{ sizeBytes: -1 }, { sizeBytes: {} }, { filename: "  " }]) {
    const bad = { ...attachment, id: "bad", ...change } as typeof attachment
    assert.deepEqual(filterMailAttachments(message, [bad, attachment], ""), {
      matches: [attachment],
      total: 1,
      invalidCount: 1,
    })
  }
})

test("preview and compose reject partial, empty-status, error and HTML fallback responses", async () => {
  for (const response of [
    new Response(null, { status: 204, headers }),
    new Response("a", { status: 206, headers }),
    new Response("bad", { status: 403 }),
    new Response("login"),
    new Response("a", { headers: { ...headers, "Content-Range": "bytes 0-0/3" } }),
  ]) {
    await assert.rejects(fetchMailAttachment("/test", undefined, async () => response))
  }
})

test("missing permission skips requests and preserves the missing-file warning", async () => {
  let calls = 0
  const result = await attachmentFilesFromMessage(message, false, async () => {
    calls++
    return new Response("abc", { headers })
  })
  assert.equal(calls, 0)
  assert.deepEqual(result, { files: [], missing: ["a.txt"], detailUnavailable: false })
})

test("drafts and forwards report broken entries in order and download only usable files", async () => {
  const attachments = [
    null,
    { ...attachment, id: "b", filename: "bad.txt", contentType: {} },
    attachment,
    { ...attachment, id: "c", filename: { name: "c.txt" } },
    { ...attachment, id: "d", filename: "d.txt", contentType: undefined },
  ] as unknown as typeof message.attachments
  const source = { ...message, attachments }
  const requests: string[] = []
  const request = async (url: RequestInfo | URL) => {
    requests.push(String(url))
    return new Response("abc", { headers: { ...headers, "Content-Type": "text/plain" } })
  }
  const denied = await attachmentFilesFromMessage(source, false, request)
  assert.deepEqual(requests, [])
  assert.deepEqual(denied.missing, ["未命名附件", "bad.txt", "a.txt", "未命名附件", "d.txt"])
  const loaded = await attachmentFilesFromMessage(source, true, request)
  assert.deepEqual(requests, ["/api/mail/attachments/a", "/api/mail/attachments/d"])
  assert.deepEqual(loaded.missing, ["未命名附件", "bad.txt", "未命名附件"])
  assert.deepEqual(
    loaded.files.map((file) => file.name),
    ["a.txt", "d.txt"]
  )
  assert.equal(loaded.files[1].type, "text/plain")
  assert.equal(await loaded.files[1].text(), "abc")
})

test("an unreadable attachment list keeps the draft protection even without the summary flag", async () => {
  const attachments = {} as unknown as typeof message.attachments
  for (const allowed of [true, false]) {
    const result = await attachmentFilesFromMessage(
      { id: "m", hasAttachments: false, attachments },
      allowed
    )
    assert.deepEqual(result, { files: [], missing: [], detailUnavailable: true })
  }
})

test("a truncated local file cannot replace the original and valid empty files survive", async (t) => {
  t.mock.method(console, "warn", () => {})
  const result = await attachmentFilesFromMessage(
    {
      ...message,
      attachments: [attachment, { ...attachment, id: "b", filename: "b.txt", sizeBytes: 0 }],
    },
    true,
    async (url, init) => {
      assert.equal(init?.redirect, "error")
      assert.equal(init?.credentials, "same-origin")
      return new Response(String(url).endsWith("/b") ? "" : "ab", { headers })
    }
  )
  assert.deepEqual(result.missing, ["a.txt"])
  assert.deepEqual(
    result.files.map((f) => [f.name, f.size]),
    [["b.txt", 0]]
  )
  const remote = await attachmentFilesFromMessage(
    { ...message, externalAccountId: "imap" },
    true,
    async () => new Response("ab", { headers })
  )
  assert.equal(await remote.files[0].text(), "ab")
})

test("forwarding synced IMAP files checks stored bytes while direct IMAP allows encoded sizes", async (t) => {
  t.mock.method(console, "warn", () => {})
  const external = { ...message, externalAccountId: "imap" }
  const request = async () => new Response("ab", { headers })
  const local = { id: "imap", storageMode: "local" as const }
  const result = await attachmentFilesFromMessage(external, true, request, undefined, local)
  assert.deepEqual(result, { files: [], missing: ["a.txt"], detailUnavailable: false })
  const complete = await attachmentFilesFromMessage(
    external,
    true,
    async () => new Response("abc", { headers }),
    undefined,
    local
  )
  assert.equal(await complete.files[0].text(), "abc")
  for (const account of [
    { ...local, storageMode: "remote" as const },
    { ...local, id: "other" },
  ]) {
    const direct = await attachmentFilesFromMessage(external, true, request, undefined, account)
    assert.equal(await direct.files[0].text(), "ab")
  }
})

test("only the synced IMAP original accounts for a synthetic attachment flag", async () => {
  const raw = { ...attachment, id: "raw", contentType: "message/rfc822", filename: "mail.eml" }
  const external = { ...message, externalAccountId: "imap", attachments: [raw] }
  const local = { id: "imap", storageMode: "local" as const }
  let calls = 0
  const request = async () => {
    calls++
    return new Response("abc", { headers })
  }
  const result = await attachmentFilesFromMessage(external, true, request, undefined, local)
  assert.deepEqual(result, { files: [], missing: [], detailUnavailable: false })
  const remote = await attachmentFilesFromMessage(external, true, request, undefined, {
    ...local,
    storageMode: "remote",
  })
  assert.equal(remote.detailUnavailable, true)
  const missing = await attachmentFilesFromMessage(
    { ...external, attachments: [] },
    true,
    request,
    undefined,
    local
  )
  assert.equal(missing.detailUnavailable, true)
  assert.equal(calls, 0)
})

test("superseding compose cancels every attachment without returning a partial draft", async () => {
  const controller = new AbortController()
  let aborted = 0
  const pending = attachmentFilesFromMessage(
    { ...message, attachments: [attachment, { ...attachment, id: "b" }] },
    true,
    async (_, init) =>
      new Promise<Response>((_, reject) => {
        init?.signal?.addEventListener("abort", () => {
          aborted++
          reject(init.signal?.reason)
        })
      }),
    controller.signal
  )
  controller.abort()
  await assert.rejects(pending, { name: "AbortError" })
  assert.equal(aborted, 2)
  let requested = false
  await assert.rejects(
    attachmentFilesFromMessage(
      message,
      true,
      async () => {
        requested = true
        return new Response()
      },
      controller.signal
    ),
    { name: "AbortError" }
  )
  assert.equal(requested, false)
})

const manyAttachments = Array.from({ length: 12 }, (_, index) => ({
  ...attachment,
  id: String(index),
  filename: index + ".txt",
}))

test("forwarding limits concurrent downloads and preserves order across failures", async (t) => {
  t.mock.method(console, "warn", () => {})
  let active = 0
  let peak = 0
  let release!: () => void
  const gate = new Promise<void>((resolve) => {
    release = resolve
  })
  const result = await attachmentFilesFromMessage(
    { ...message, attachments: manyAttachments },
    true,
    async (url) => {
      active++
      peak = Math.max(peak, active)
      const id = Number(String(url).split("/").at(-1))
      await Promise.resolve()
      if (id === 0) await gate
      if (id === 6) release()
      active--
      if (id === 1 || id === 8) throw new Error("missing")
      return new Response("abc", { headers })
    }
  )
  assert.equal(peak, 4)
  assert.deepEqual(result.missing, ["1.txt", "8.txt"])
  assert.deepEqual(
    result.files.map((file) => file.name),
    manyAttachments.map((item) => item.filename).filter((name) => !result.missing.includes(name))
  )
})

test("aborting a draft stops queued downloads even if running requests ignore cancellation", async () => {
  const controller = new AbortController()
  let started = 0
  const pending = attachmentFilesFromMessage(
    { ...message, attachments: manyAttachments },
    true,
    async () => {
      started++
      return new Response("abc", { headers })
    },
    controller.signal
  )
  controller.abort()
  await assert.rejects(pending, { name: "AbortError" })
  assert.equal(started, 4)
})

test("only attachments belonging to the message can be inlined or copied into compose", async () => {
  const image = { ...attachment, contentId: "photo", contentType: "image/png" }
  for (const externalAccountId of [undefined, "imap"]) {
    const source = {
      ...message,
      externalAccountId,
      attachments: [
        image,
        { ...image, id: "b", messageId: "other", filename: "private.png" },
        { ...image, id: "..", contentId: "bad", filename: "bad.png" },
      ],
    }
    const requests: string[] = []
    const result = await attachmentFilesFromMessage(source, true, async (url) => {
      requests.push(String(url))
      return new Response("abc", { headers })
    })
    const href = externalAccountId
      ? "/api/mail/external-accounts/imap/attachments/m/a"
      : "/api/mail/attachments/a"
    assert.deepEqual(requests, [href])
    assert.deepEqual({ ...inlineImageSources(source) }, { photo: href + "?inline=1" })
    assert.deepEqual(result.missing, ["private.png", "bad.png"])
    assert.equal(result.files.length, 1)
  }
})

test("preview verifies stored bytes even when a truncated file was served as a complete response", async () => {
  const truncated = new Response("ab", { headers: { "Content-Length": "2" } })
  await assert.rejects(readPreviewBlob(truncated, 10, 3), /大小与记录不符/)
  assert.ok(truncated.bodyUsed)
  await assert.rejects(readPreviewBlob(new Response("ab"), 10, 3), /大小与记录不符/)
  await assert.rejects(readPreviewBlob(new Response(null), 10, 3), /大小与记录不符/)
  assert.equal((await readPreviewBlob(new Response(null), 10, 0)).size, 0)
  assert.equal(await (await readPreviewBlob(new Response("邮"), 3, 3)).text(), "邮")
})

test("direct IMAP preview checks HTTP lengths only before content decoding", async () => {
  const headers = { "Content-Length": "5" }
  await assert.rejects(readPreviewBlob(new Response("abc", { headers }), 6), /大小与记录不符/)
  const decoded = new Response("abc", { headers: { ...headers, "Content-Encoding": "gzip" } })
  assert.equal(await (await readPreviewBlob(decoded, 3)).text(), "abc")
})

test("streamed preview stops reading as soon as actual bytes exceed the applicable limit", async () => {
  for (const storedSize of [undefined, 2]) {
    let canceled = false
    const stream = new ReadableStream({
      pull(controller) {
        controller.enqueue(Uint8Array.of(1, 2))
      },
      cancel() {
        canceled = true
      },
    })
    await assert.rejects(
      readPreviewBlob(new Response(stream), 5, storedSize),
      storedSize === undefined ? /超过/ : /大小与记录不符/
    )
    assert.equal(canceled, true)
    assert.equal(stream.locked, false)
  }
})

test("compose skips oversized stored files and cancels mismatched downloads before buffering", async (t) => {
  t.mock.method(console, "warn", () => {})
  const oversized = { ...attachment, sizeBytes: MAX_TOTAL_ATTACHMENT_BYTES + 1 }
  const skipped = await attachmentFilesFromMessage(
    { ...message, attachments: [oversized] },
    true,
    async () => assert.fail()
  )
  assert.deepEqual(skipped.missing, [attachment.filename])
  for (const externalAccountId of [undefined, "imap"]) {
    let canceled = false
    let chunks = 0
    const stream = new ReadableStream({
      pull(controller) {
        if (++chunks > 4) controller.close()
        else controller.enqueue(Uint8Array.of(1, 2))
      },
      cancel() {
        canceled = true
      },
    })
    const result = await attachmentFilesFromMessage(
      { ...message, externalAccountId },
      true,
      async () => new Response(stream, { headers: { ...headers, "Content-Length": "3" } })
    )
    assert.equal(canceled, true)
    assert.deepEqual(result.missing, [attachment.filename])
  }
})

test("forwarding direct IMAP verifies HTTP length and retains the response MIME after decoding", async (t) => {
  t.mock.method(console, "warn", () => {})
  const source = {
    ...message,
    externalAccountId: "imap",
    attachments: [{ ...attachment, sizeBytes: MAX_TOTAL_ATTACHMENT_BYTES + 1, contentType: "" }],
  }
  const http = { ...headers, "Content-Length": "8", "Content-Type": "text/plain" }
  const partial = await attachmentFilesFromMessage(
    source,
    true,
    async () => new Response("abc", { headers: http })
  )
  assert.deepEqual(partial.missing, [attachment.filename])
  const decoded = await attachmentFilesFromMessage(
    source,
    true,
    async () => new Response("abc", { headers: { ...http, "Content-Encoding": "gzip" } })
  )
  assert.equal(decoded.files[0].type, "text/plain")
  assert.equal(await decoded.files[0].text(), "abc")
})

test("a stalled attachment does not hold the entire draft open", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"] })
  t.mock.method(performance, "now", () => Date.now())
  t.mock.method(console, "warn", () => {})
  const pending = attachmentFilesFromMessage(
    { ...message, attachments: [attachment, { ...attachment, id: "b", filename: "b.txt" }] },
    true,
    async (href, init) => {
      if (String(href).endsWith("/b")) return new Response("abc", { headers })
      return new Promise<Response>((_, reject) => {
        init?.signal?.addEventListener("abort", () => reject(init.signal?.reason))
      })
    }
  )
  await new Promise<void>((resolve) => setImmediate(resolve))
  t.mock.timers.tick(60_000)
  const result = await pending
  assert.deepEqual(result.missing, ["a.txt"])
  assert.equal(await result.files[0].text(), "abc")
})

test("a burst of attachment chunks shares one idle timer and clears it on completion", async (t) => {
  const timer = t.mock.method(globalThis, "setTimeout")
  const clear = t.mock.method(globalThis, "clearTimeout")
  const { blob } = await loadAttachmentBlob("/test", 256, 256, undefined, async () => {
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        for (let i = 0; i < 256; i++) controller.enqueue(Uint8Array.of(i))
        controller.close()
      },
    })
    return new Response(body, { headers })
  })
  assert.deepEqual(
    new Uint8Array(await blob.arrayBuffer()),
    Uint8Array.from({ length: 256 }, (_, i) => i)
  )
  const timers = timer.mock.calls.filter(({ arguments: args }) => args[1] === 60_000)
  assert.equal(timers.length, 1)
  assert.ok(clear.mock.calls.some(({ arguments: args }) => args[0] === timers[0].result))
})

test("preview timeout covers the stream and restarts when data arrives", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"] })
  t.mock.method(performance, "now", () => Date.now())
  let stream!: ReadableStreamDefaultController<Uint8Array>
  let aborted = false
  const pending = loadAttachmentBlob("/test", 10, 3, undefined, async (_, init) => {
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        stream = controller
      },
    })
    init?.signal?.addEventListener("abort", () => {
      aborted = true
      stream.error(init.signal?.reason)
    })
    return new Response(body, { headers })
  })
  await new Promise<void>((resolve) => setImmediate(resolve))
  t.mock.timers.tick(50_000)
  stream.enqueue(Uint8Array.of(1))
  await new Promise<void>((resolve) => setImmediate(resolve))
  t.mock.timers.tick(50_000)
  assert.equal(aborted, false)
  t.mock.timers.tick(10_000)
  await assert.rejects(pending, /超时/)
  assert.equal(aborted, true)
})

test("switching accounts discards pending preview bytes even when the network completes", async () => {
  const pending = loadAttachmentBlob(
    "/test",
    10,
    3,
    undefined,
    async () => new Response("abc", { headers })
  )
  startAuthSession(new QueryClient())
  await assert.rejects(pending, { name: "AbortError" })
})

test("a previous account's forward cannot start queued downloads or return a partial draft", async () => {
  let started = 0
  const pending = attachmentFilesFromMessage(
    { ...message, attachments: manyAttachments },
    true,
    async () => {
      started++
      return new Response("abc", { headers })
    }
  )
  assert.equal(started, 4)
  startAuthSession(new QueryClient())
  await assert.rejects(pending, { name: "AbortError" })
  assert.equal(started, 4)
})

test("superseding a draft releases a stalled stream even when transport cancellation hangs", async () => {
  const controller = new AbortController()
  let canceled = 0
  const stream = new ReadableStream<Uint8Array>({
    start(source) {
      source.enqueue(Uint8Array.of(1))
    },
    cancel() {
      canceled++
      return new Promise<void>(() => {})
    },
  })
  const task = loadAttachmentBlob(
    "/test",
    10,
    3,
    controller.signal,
    async () => new Response(stream, { headers })
  )
  const result = assert.rejects(task, { name: "AbortError" })
  await new Promise<void>((resolve) => setImmediate(resolve))
  assert.ok(stream.locked)
  controller.abort()
  await new Promise<void>((resolve) => setImmediate(resolve))
  assert.equal(canceled, 1)
  assert.equal(stream.locked, false)
  await result
})

test("a rejected response does not hold up a forward while its body is being canceled", async () => {
  const stream = new ReadableStream<Uint8Array>({ cancel: () => new Promise<void>(() => {}) })
  const pending = attachmentFilesFromMessage(
    message,
    true,
    async () => new Response(stream, { status: 206, headers })
  )
  const result = await Promise.race([
    pending,
    new Promise<null>((resolve) => setImmediate(() => resolve(null))),
  ])
  assert.deepEqual(result?.missing, [attachment.filename])
})

test("switching accounts interrupts a continuing stream at the next chunk", async () => {
  let source!: ReadableStreamDefaultController<Uint8Array>
  let canceled = false
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      source = controller
    },
    cancel() {
      canceled = true
    },
  })
  const task = loadAttachmentBlob(
    "/test",
    10,
    undefined,
    undefined,
    async () => new Response(stream, { headers })
  )
  const result = assert.rejects(task, { name: "AbortError" })
  await new Promise<void>((resolve) => setImmediate(resolve))
  assert.ok(stream.locked)
  startAuthSession(new QueryClient())
  source.enqueue(Uint8Array.of(1))
  await new Promise<void>((resolve) => setImmediate(resolve))
  assert.ok(canceled)
  assert.equal(stream.locked, false)
  await result
})

for (const stop of ["timeout", "abort"]) {
  test("attachment " + stop + " stops waiting for headers and discards late bytes", async (t) => {
    t.mock.timers.enable({ apis: ["setTimeout", "Date"] })
    t.mock.method(performance, "now", () => Date.now())
    const controller = new AbortController()
    let respond!: (response: Response) => void
    const pending = loadAttachmentBlob(
      "/test",
      10,
      3,
      controller.signal,
      () =>
        new Promise<Response>((resolve) => {
          respond = resolve
        })
    )
    const result = pending.catch((error: unknown) => error)
    if (stop === "timeout") t.mock.timers.tick(60_000)
    else controller.abort()
    const early = await Promise.race([
      result,
      new Promise<null>((resolve) => setImmediate(() => resolve(null))),
    ])
    let canceled = false
    respond(
      new Response(
        new ReadableStream({
          cancel() {
            canceled = true
          },
        }),
        { headers }
      )
    )
    await new Promise<void>((resolve) => setImmediate(resolve))
    assert.ok(early instanceof Error)
    if (stop === "timeout") assert.match(early.message, /超时/)
    else assert.equal(early.name, "AbortError")
    assert.ok(canceled)
  })
}
