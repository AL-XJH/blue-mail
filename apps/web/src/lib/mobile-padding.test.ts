import assert from "node:assert/strict"
import { test } from "node:test"
import { constrainMobilePadding } from "./mobile-padding"

const capped = (value: string) =>
  "min(" + value + ", var(--lq-reader-padding-limit, " + value + "))"

test("caps only oversized horizontal components of physical and logical padding", () => {
  for (const [input, expected] of [
    ["padding: 48px", "padding: 48px " + capped("48px")],
    ["padding: 32px 16px", "padding: 32px 16px"],
    ["padding: 32px 24px", "padding: 32px 24px"],
    ["padding: 12px 48px 8px", "padding: 12px " + capped("48px") + " 8px"],
    ["padding: 32px 12px 16px 36pt", "padding: 32px 12px 16px " + capped("36pt")],
    ["padding-inline: 32pc 12px", "padding-inline: " + capped("32pc") + " 12px"],
    ["padding-block: 70px", "padding-block: 70px"],
    [
      "padding: 1rem 10%; padding-left: calc(12px + 1rem)",
      "padding: 1rem 10%; padding-left: calc(12px + 1rem)",
    ],
  ]) {
    assert.equal(constrainMobilePadding(input, true), expected, input)
    assert.equal(constrainMobilePadding(expected, true), expected, "can be applied twice")
  }
})

test("leaves the cascade and original selectors in place", () => {
  const css = [
    '.wide[data-title="; padding: 100px"] { padding: 72px; padding-inline-start: 8px }',
    "@media screen { table .wide { padding-right: 64px /* gap */ !important; padding-inline: 8px 12px } }",
    ".wide { padding-inline-end: 42px; padding-left: 8px }",
  ].join("\n")
  assert.equal(
    constrainMobilePadding(css),
    css
      .replace("padding: 72px", "padding: 72px " + capped("72px"))
      .replace("padding-right: 64px", "padding-right: " + capped("64px"))
      .replace("padding-inline-end: 42px", "padding-inline-end: " + capped("42px"))
  )
})

test("keeps strings, comments, custom property blocks, functions and image data intact", () => {
  const image = "data:image/png;base64," + "abcd".repeat(65536)
  const css = [
    '.image { background: url("' + image + '"); padding-left: 36px }',
    '.quote { content: "\\"; padding: 70px; }"; padding: 0 }',
    ".escape { content: a\\;padding: 70px; }",
    ".skip { background: url(x\\);padding: 80px;); padding: 2px; --block: {padding: 44px;} }",
    ".after { padding: 0 /* note */ 32px ! important }",
    "/* .broken { padding: 100px }",
  ].join("\n")
  assert.equal(
    constrainMobilePadding(css),
    css
      .replace("padding-left: 36px", "padding-left: " + capped("36px"))
      .replace("/* note */ 32px", "/* note */ " + capped("32px"))
  )
  assert.equal(
    constrainMobilePadding("padding: 30px; /* padding: 0", true),
    "padding: 30px " + capped("30px") + "; /* padding: 0"
  )
})
