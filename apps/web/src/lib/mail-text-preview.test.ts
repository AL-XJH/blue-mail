import assert from "node:assert/strict"
import { test } from "node:test"
import {
  decodeTextAttachment,
  isPlainTextAttachment,
  textPreviewMatches,
} from "./mail-text-preview.js"

test("plain text fallback respects explicit MIME types", () => {
  assert.equal(isPlainTextAttachment("notes", "TEXT/PLAIN; charset=utf-8"), true)
  assert.equal(isPlainTextAttachment("notes.TXT", " application/octet-stream "), true)
  assert.equal(isPlainTextAttachment("notes.txt", ""), true)
  for (const type of ["text/html", "image/svg+xml", "application/pdf"]) {
    assert.equal(isPlainTextAttachment("notes.txt", type), false)
  }
  assert.equal(isPlainTextAttachment("notes.txt.html", ""), false)
})

test("structured attachments use literal text preview only for allowed or generic MIME", () => {
  for (const mime of [
    "Text/CSV; charset=utf-8",
    "text/tab-separated-values",
    "text/markdown",
    "text/x-markdown",
    " application/json; charset=UTF-8 ",
  ]) {
    assert.equal(isPlainTextAttachment("export", mime), true)
  }
  for (const extension of ["CSV", "tsv", "Md", "markdown", "json", "log"]) {
    const name = "report." + extension
    assert.equal(isPlainTextAttachment(name, ""), true)
    assert.equal(isPlainTextAttachment(name, "application/octet-stream"), true)
    for (const mime of ["text/html", "image/svg+xml", "application/pdf", "text/javascript"]) {
      assert.equal(isPlainTextAttachment(name, mime), false)
    }
    assert.equal(isPlainTextAttachment(name + ".html", ""), false)
  }
  const source = '# 报告\n<img src="cid:image">\n=SUM(A1:A2)\t123\r\n'
  assert.equal(decodeTextAttachment(new TextEncoder().encode(source).buffer), source)
})

test("text preview preserves literal markup and handles UTF byte order marks", () => {
  const plainText = "<b>邮件</b>\n正文"
  assert.equal(
    decodeTextAttachment(new TextEncoder().encode("\ufeff" + plainText).buffer),
    plainText
  )
  assert.equal(decodeTextAttachment(Uint8Array.of(0xff, 0xfe, 0x2d, 0x4e).buffer), "中")
  assert.equal(decodeTextAttachment(Uint8Array.of(0xfe, 0xff, 0x4e, 0x2d).buffer), "中")
  assert.equal(decodeTextAttachment(new ArrayBuffer(0)), "")
  assert.equal(decodeTextAttachment(Uint8Array.of(0xff, 0x00).buffer), null)
  assert.equal(decodeTextAttachment(Uint8Array.of(0, 1).buffer), null)
})

test("preview search treats punctuation and markup as literal text and keeps source offsets", () => {
  const value = "İ📨[a.*]中文[A.*] <img>"
  const hits = textPreviewMatches(value, "[A.*]")
  assert.deepEqual([...hits], [3, 10])
  assert.equal(value.slice(hits[1], hits[1] + 5), "[A.*]")
  for (const query of ["<img>", "(.*)+", "\\", "$^{}|?", "你好", "📨"]) {
    assert.deepEqual([...textPreviewMatches(query + query, query)], [0, query.length])
  }
  assert.deepEqual([...textPreviewMatches("aaa", "aa")], [0])
  assert.equal(textPreviewMatches(value, "").length, 0)
  assert.equal(textPreviewMatches(value, "xyz").length, 0)
})

test("case-sensitive search preserves literal punctuation and UTF-16 positions", () => {
  const text = "📨[ID] [id] [Id] [ID]"
  assert.deepEqual([...textPreviewMatches(text, "[ID]")], [2, 7, 12, 17])
  assert.deepEqual([...textPreviewMatches(text, "[ID]", true)], [2, 17])
  assert.deepEqual([...textPreviewMatches(text, "[id]", true)], [7])
  assert.deepEqual([...textPreviewMatches(text, "[iD]", true)], [])
  assert.deepEqual([...textPreviewMatches("Σσς", "σ", true)], [1])
  assert.deepEqual([...textPreviewMatches(text, "", true)], [])
})

test("dense attachment matches retain a compact index through the last byte", () => {
  const text = "a".repeat(1024 * 1024)
  const offsets = textPreviewMatches(text, "A")
  assert.equal(offsets.length, text.length)
  assert.equal(offsets.at(-1), text.length - 1)
  assert.equal(offsets.byteLength, text.length * 4)
})

test("sparse searches retain a small buffer and growing indexes preserve every offset", () => {
  const text = "Z" + "a".repeat(1024 * 1024 - 2) + "z"
  const sparse = textPreviewMatches(text, "z")
  assert.deepEqual([...sparse], [0, text.length - 1])
  assert.ok(sparse.buffer.byteLength <= 1024)
  const lines = "📨[ID]".repeat(513)
  const expected = Array.from({ length: 513 }, (_, i) => i * 6 + 2)
  assert.deepEqual([...textPreviewMatches(lines, "[ID]", true)], expected)
  assert.deepEqual([...textPreviewMatches(lines, "[id]")], expected)
  assert.deepEqual([...textPreviewMatches("📨\ud83d", "\ud83d", true)], [2])
})
