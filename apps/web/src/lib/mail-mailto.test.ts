import assert from "node:assert/strict"
import { test } from "node:test"
import { splitEmails } from "./compose-address"
import { openReaderMailto, readerMailto } from "./mail-mailto"

test("reader mailto keeps plus aliases and decodes fields once as plain text", () => {
  assert.deepEqual(
    readerMailto(
      "MAILTO:sales+web%40example.org?SubJect=C++%20%26%20%E4%B8%AD%E6%96%87&body=%3Cb%3E%0D%0Ax%3Dy+%2520%23z"
    ),
    {
      to: "sales+web@example.org",
      fields: { subject: "C++ & 中文", text: "<b>\nx=y+%20#z" },
    }
  )
  assert.deepEqual(readerMailto("mailto:user@example.org"), { to: "user@example.org", fields: {} })
  const result = readerMailto("mailto:%E3%80%81name@example.org?body=A%0DB%0AC")
  assert.ok(result)
  assert.deepEqual(splitEmails(result.to), ["<、name@example.org>"])
  assert.deepEqual(result.fields, { text: "A\nB\nC" })
})

test("unsupported or ambiguous mailto links never partially populate a composer", () => {
  const base = "mailto:me@example.org"
  for (const url of [
    "https://example.org",
    "mailto:",
    "mailto://me@example.org",
    "mailto:bad",
    "mailto:%20me@example.org",
    "mailto:a%0A@example.org",
    "mailto:a\u202Eb@example.org",
    "mailto:a%3Cme@example.org%3E",
    "mailto:%E0%A4@example.org",
    base + "#more",
    base + ",more@example.org",
    base + "%2Cmore@example.org",
    base + "?to=more@example.org",
    base + "?cc=more@example.org",
    base + "?subject=a&%62cc=other@example.org",
    base + "?body=one&Body=two",
    base + "?subject=&subject=two",
    base + "?subject=ok%0ABcc:more@example.org",
    base + "?body=%00",
    base + "?subject=%FF",
    base + "?body=a&attachment=abc",
    base + "?body=" + "x".repeat(16384),
  ])
    assert.equal(readerMailto(url), undefined, url.slice(0, 100))
})

test("only a plain primary click with compose access overrides native navigation", () => {
  const calls: unknown[] = []
  const compose = (...args: unknown[]) => calls.push(args)
  const event = {
    button: 0,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    metaKey: false,
    defaultPrevented: false,
    preventDefault: () => calls.push("prevent"),
    stopPropagation: () => calls.push("stop"),
  }
  const url = "mailto:info@example.org?subject=Test"
  openReaderMailto(event, url)
  openReaderMailto(event, "https://example.org", compose)
  for (const change of [
    { button: 1 },
    { ctrlKey: true },
    { altKey: true },
    { shiftKey: true },
    { metaKey: true },
    { defaultPrevented: true },
  ])
    openReaderMailto({ ...event, ...change }, url, compose)
  assert.deepEqual(calls, [])
  openReaderMailto(event, url, compose)
  assert.deepEqual(calls, ["prevent", "stop", ["info@example.org", { subject: "Test" }]])
})
