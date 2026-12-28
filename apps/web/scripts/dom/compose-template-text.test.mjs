import { test } from "node:test"
import assert from "node:assert/strict"
import "./setup.mjs"
import purify from "dompurify"

globalThis.DOMParser = window.DOMParser
const { templateText } = await import("@/lib/compose-template-text")

test("draft templates extract text from one sanitized document without reviving hidden text or quotes", (t) => {
  const sanitize = t.mock.method(purify, "sanitize")
  assert.equal(templateText("<p>authored</p>", null), "authored")
  assert.equal(templateText("", "<b>literal</b>"), "<b>literal</b>")
  for (const [source, expected] of [
    ["", "plain fallback"],
    ["<p><br></p>", "plain fallback"],
    ["<p>A<br>B</p><div>C &amp; D<script>hidden()</script></div>", "A\nB\nC & D"],
    [
      '<blockquote class="blue-mail-compose-quote">note</blockquote><blockquote>old</blockquote>',
      "note",
    ],
    ["<blockquote>old</blockquote>", null],
    ['<p style="visibility: hidden">private</p>', null],
    ['<div style="DISPLAY:NONE !important"><p>internal</p></div>', null],
    ['<p style="visibility:HIDDEN">private</p><p>shown</p>', "shown"],
    ['<span style="content-visibility: hidden">private</span>', null],
    ['<table><tr style="visibility:collapse"><td>internal</td></tr></table>', null],
    ['<span style="display:inline;visibility:visible">public</span>', "public"],
    ['<img src="cid:photo">', null],
  ]) {
    sanitize.mock.resetCalls()
    assert.equal(templateText(source, "plain fallback"), expected ?? "")
    assert.equal(sanitize.mock.callCount(), source ? 1 : 0)
  }
})
