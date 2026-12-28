import assert from "node:assert/strict"
import { test } from "node:test"
import { mobileFlushSelectors, paddingNeedsMobileFlush } from "./mobile-padding"

test("mobile padding follows the final left and right declarations and their priorities", () => {
  for (const style of [
    "padding: 48px; padding: 40px 12px",
    "padding-left: 48px; padding: 0 12px 0 8px",
    "padding: 12px !important; padding-right: 48px",
    "padding: 60px; padding-left: 8px; padding-right: 12px",
    "padding: 48px; padding: 1rem",
    "padding: 0 24px",
  ])
    assert.equal(paddingNeedsMobileFlush(style), false, style)
  for (const style of [
    "padding: 48px; padding-left: 8px",
    "padding-left: 36pt !important; padding: 12px",
    "padding: 12px !important; padding-right: 2pc !important",
    "padding: 12px 0 16px 28px",
    "padding: 0 /* right */ 30px",
  ])
    assert.equal(paddingNeedsMobileFlush(style), true, style)
})

test("function arguments and quoted strings cannot become padding components", () => {
  assert.equal(paddingNeedsMobileFlush('content: "; padding: 80px;"'), false)
  assert.equal(paddingNeedsMobileFlush("padding: 2px var(--pad, 8px) 60px 16px"), false)
  assert.equal(paddingNeedsMobileFlush("padding: calc(100% - 2em) 48px"), true)
  assert.equal(paddingNeedsMobileFlush("padding: 0 calc(10% + 38px)"), false)
})

test("mobile stylesheet marking skips nested rules and respects later identical selectors", () => {
  const css = [
    '@import url("test;css");',
    ".narrow, .wide { padding: 52px; }",
    ".narrow { padding: 8px 12px }",
    '@media screen { .a { content: "}"; } .skip { padding: 88px } }',
    '.other { content: "{ "; padding-right: 25px }',
    ".wide { padding-left: 32px }",
    ".complex :is(.inner, .nested) { padding: 96px }",
  ].join("\n")
  assert.deepEqual(mobileFlushSelectors(css), [".wide", ".other"])
})

test("inline image data, escapes and unfinished comments cannot leak declarations", () => {
  const image = "data:image/png;base64," + "abcd".repeat(65536)
  assert.deepEqual(
    mobileFlushSelectors(
      [
        '.image { background: url("' + image + '"); padding-left: 36px }',
        '.quote { content: "\\"; padding: 70px; }"; padding: 0 }',
        ".escape { content: a\\;padding: 70px; }",
        ".skip { background: url(x\\);padding: 80px;); padding: 2px }",
        ".after { padding: 0 /* note */ 32px }",
        "/* .broken { padding: 100px }",
      ].join("\n")
    ),
    [".image", ".after"]
  )
  assert.equal(paddingNeedsMobileFlush("padding: 30px; /* padding: 0"), true)
  assert.equal(paddingNeedsMobileFlush("padding: var(--x, calc(1px + 10%)) 40px"), true)
})
