import assert from "node:assert/strict"
import { test } from "node:test"
import { stripRemoteCss } from "./mail-remote-css"

test("deep image sets are dropped without losing neighboring local layers", () => {
  const nested = (depth: number) => "image-set(".repeat(depth) + "url(cid:logo)" + ")".repeat(depth)
  assert.equal(stripRemoteCss("background:" + nested(3)), null)
  assert.equal(
    stripRemoteCss("background:url(cid:left)," + nested(12000) + ",url(cid:right);color:red"),
    "background:url(cid:left),url(cid:right);color:red"
  )
})

test("ordinary styles and local images need no replacement", () => {
  for (const css of [
    "padding: 4px; color: #333;",
    "color:rgb(0, 0, 0)",
    "background:url(#gradient),url('cid:logo')",
    'background:image-set("data:image/png;base64,AAAA" 1x, url(cid:x) 2x)',
    '@import "data:text/css,body{}";',
    "font-family: My\\ Font",
  ]) {
    assert.equal(stripRemoteCss(css), null, css)
  }
})

test("remove remote imports, functions and nested image sets while preserving local layers", () => {
  assert.equal(stripRemoteCss('@IMPORT "https://example.org/a";'), "")
  assert.equal(
    stripRemoteCss("background:URL(//example.org/x),url(cid:y)"),
    "background:url(cid:y)"
  )
  assert.equal(
    stripRemoteCss('background:url(#x),-webkit-image-set(image-set("/tracker" 2x) 1x);'),
    "background:url(#x);"
  )
})

test("escaped fetches still trigger the remote image prompt without rewriting escaped CSS", () => {
  for (const css of [
    "background:u\\72l(https://example.org/a)",
    "background:url\\28 https://example.org/a\\29 ",
    '\\40 import "https://example.org/a";',
  ]) {
    assert.equal(stripRemoteCss(css), css)
  }
})
