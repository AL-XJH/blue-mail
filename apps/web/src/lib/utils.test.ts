import assert from "node:assert/strict"
import { test } from "node:test"
import { decodeMimeHeader, formatDateTimeFull, formatListDate } from "./utils"

test("share expiry and audit timestamps retain the local date and time down to seconds", () => {
  const when = new Date(2026, 2, 18, 14, 23, 37)
  const next = new Date(when.getTime() + 1000)
  for (const language of ["zh-CN", "zh-TW", "en"] as const) {
    const text = formatDateTimeFull(when.toISOString(), language)
    assert.match(text, /2026/)
    assert.match(text, /14:23:37/)
    assert.notEqual(text, formatDateTimeFull(next.toISOString(), language))
    assert.equal(formatDateTimeFull("invalid", language), "")
  }
})

test("sender names use the actual codecs for common East Asian mail labels", () => {
  assert.equal(decodeMimeHeader("=?CP936?Q?=D6=D0=CE=C4?="), "中文")
  assert.equal(decodeMimeHeader("=?CP932?Q?=93=FA=96=7B?="), "日本")
  assert.equal(decodeMimeHeader("=?CP950?Q?=A4=A4=A4=E5?="), "中文")
  assert.equal(decodeMimeHeader("=?utf-8*zh?B?5Lit5paH?="), "中文")
})

test("only whitespace between successfully decoded words is discarded", () => {
  const first = "=?UTF-8?Q?Team_=26_?="
  const last = "=?UTF-8?B?TWFpbA==?="
  assert.equal(decodeMimeHeader(first + "\r\n  " + last), "Team & Mail")
  assert.equal(decodeMimeHeader("literal?=  " + last), "literal?=  Mail")
  for (const broken of [
    "=?unknown?Q?name?=",
    "=?UTF-8?B?!!?=",
    "=?UTF-8?Q?=FF?=",
    "=?UTF-8?Q?=GG?=",
  ]) {
    assert.equal(decodeMimeHeader(first + " " + broken + " " + last), "Team &  " + broken + " Mail")
  }
})

test("list dates follow local calendar boundaries even as the year changes", (t) => {
  const when = new Date(2026, 0, 1, 0, 10)
  t.mock.timers.enable({ apis: ["Date"], now: when.getTime() })
  for (const lang of ["en", "zh-TW", "zh-CN"] as const) {
    const yesterday = new Date(2025, 11, 31, 1, 0)
    const older = new Date(2025, 11, 30, 23, 55)
    const later = new Date(2026, 0, 2)
    assert.equal(
      formatListDate(when.toISOString(), lang),
      new Intl.DateTimeFormat(lang, {
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
      }).format(when)
    )
    assert.equal(
      formatListDate(yesterday.toISOString(), lang),
      lang === "en" ? "Yesterday" : "昨天"
    )
    assert.equal(
      formatListDate(older.toISOString(), lang),
      new Intl.DateTimeFormat(lang, {
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
      }).format(older)
    )
    assert.equal(
      formatListDate(later.toISOString(), lang),
      new Intl.DateTimeFormat(lang, {
        month: "2-digit",
        day: "2-digit",
      }).format(later)
    )
    assert.equal(formatListDate("invalid", lang), "")
  }
  t.mock.timers.tick(24 * 60 * 60 * 1000)
  assert.equal(formatListDate(when.toISOString(), "en"), "Yesterday")
})

test("MIME decoder reuse isolates failed byte sequences and BOM state across messages", () => {
  const incomplete = "=?UTF-8?Q?=E4=B8?="
  const continuation = "=?UTF-8?Q?=AD?="
  const chinese = "=?UTF-8?Q?=EF=BB=BF=E4=B8=AD?="
  for (let i = 0; i < 3; i++) {
    assert.equal(decodeMimeHeader(incomplete), incomplete)
    assert.equal(decodeMimeHeader(continuation), continuation)
    assert.equal(decodeMimeHeader(chinese + " " + chinese), "中中")
    assert.equal(decodeMimeHeader("=?CP936?Q?=D6=D0?="), "中")
    assert.equal(decodeMimeHeader("=?UTF-8?Q?=D6=D0?="), "=?UTF-8?Q?=D6=D0?=")
  }
})
