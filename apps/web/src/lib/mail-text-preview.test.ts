import assert from "node:assert/strict"
import { test } from "node:test"
import {
  decodeTextAttachment,
  isPlainTextAttachment,
  indexTextPreviewLines,
  textPreviewMatches,
  textPreviewEncoding,
} from "./mail-text-preview.js"

test("line lookup uses source offsets and strips only the physical line separator", () => {
  const text = "  first\t\r\n\r\n  📨second \rthird\nend\u2028new\u2029last"
  const lineAt = indexTextPreviewLines(text)
  for (const [needle, number, value] of [
    ["first", 1, "  first\t"],
    ["second", 3, "  📨second "],
    ["third", 4, "third"],
    ["end", 5, "end"],
    ["new", 6, "new"],
    ["last", 7, "last"],
  ] as const) {
    const line = lineAt(text.indexOf(needle))
    assert.equal(line.number, number)
    assert.equal(text.slice(line.start, line.end), value)
  }
  assert.deepEqual(indexTextPreviewLines("x")(0), { number: 1, start: 0, end: 1 })
  const dense = "a\n".repeat(524288)
  assert.deepEqual(indexTextPreviewLines(dense)(dense.length - 2), {
    number: 524288,
    start: dense.length - 2,
    end: dense.length - 1,
  })
})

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

test("attachment text respects MIME charsets and lets users reinterpret the same bytes", () => {
  const bytes = Uint8Array.of(0xd6, 0xd0, 0xce, 0xc4, 0x2c, 0x31).buffer
  assert.equal(decodeTextAttachment(bytes), null)
  for (const mime of [
    "text/csv; charset=GBK",
    'text/plain; CHARSET = "gb2312"; name="a.txt"',
    'text/csv; name="a; charset=UTF-8; b.csv"; charset=gb18030',
    'text/plain; name="a; charset=UTF-8; b.txt"; charset=cp936',
  ]) {
    const encoding = textPreviewEncoding(bytes, mime)
    assert.equal(encoding, "GB18030")
    const text = decodeTextAttachment(bytes, encoding)!
    assert.equal(text, "中文,1")
    assert.deepEqual([...textPreviewMatches(text, "文")], [1])
  }
  assert.equal(decodeTextAttachment(bytes, "UTF-8"), null)
  assert.equal(decodeTextAttachment(Uint8Array.of(0xa4, 0xa4).buffer, "Big5"), "中")
  assert.equal(decodeTextAttachment(Uint8Array.of(0x93, 0xfa).buffer, "Shift_JIS"), "日")
  assert.equal(
    decodeTextAttachment(Uint8Array.of(0x43, 0x61, 0x66, 0xe9).buffer, "Windows-1252"),
    "Café"
  )
  assert.equal(decodeTextAttachment(Uint8Array.of(0, 0x31).buffer, "GB18030"), null)
})

test("byte order marks override declarations and unsupported charsets keep UTF-8 behavior", () => {
  const mime = "text/plain; charset=GBK"
  assert.equal(textPreviewEncoding(Uint8Array.of(0xff, 0xfe).buffer, mime), "UTF-16LE")
  assert.equal(textPreviewEncoding(Uint8Array.of(0xfe, 0xff).buffer, mime), "UTF-16BE")
  assert.equal(textPreviewEncoding(Uint8Array.of(0xef, 0xbb, 0xbf).buffer, mime), "UTF-8")
  for (const value of [
    "text/plain; charset=ISO-2022-JP",
    'text/plain; name="file; charset=gbk; x.txt"',
    "text/plain; charset=not-real",
    "text/plain; x-charset=GBK",
  ]) {
    assert.equal(textPreviewEncoding(new ArrayBuffer(0), value), "UTF-8")
  }
})

test("uncased literal searches preserve Unicode folding and surrogate boundaries", () => {
  const text = "2026 中文📨中文📨 [0.0] kKsſΣσς 𐐀𐐨\ud83d"
  for (const query of ["中文", "📨", "中文📨", "2026", "[0.0]", "k", "s", "σ", "𐐨", "\ud83d"]) {
    const escaped = query.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
    const expected = Array.from(text.matchAll(new RegExp(escaped, "giu")), (match) => match.index)
    assert.deepEqual([...textPreviewMatches(text, query)], expected, query)
  }
  const dense = textPreviewMatches("0".repeat(1024 * 1024), "00")
  assert.equal(dense.length, 524288)
  assert.equal(dense.at(-1), 1048574)
})
