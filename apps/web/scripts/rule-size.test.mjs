import assert from "node:assert/strict"
import { test } from "node:test"
import { parseRuleSizeBytes } from "../src/lib/rule-size.ts"

test("mail rule sizes use integer bytes and binary multipliers", () => {
  for (const [input, expected] of [
    ["0", 0n],
    ["-00 B", 0n],
    ["+00032", 32n],
    [" 512b ", 512n],
    ["8K", 8192n],
    ["\u0085 +2\u0085KB\u0085", 2048n],
    ["1 kb", 1024n],
    ["10 mB", 10485760n],
    ["3m", 3145728n],
    ["1　Gb", 1073741824n],
    ["2g", 2147483648n],
  ])
    assert.equal(parseRuleSizeBytes(input), expected, input)
})

test("malformed sizes never turn into a zero threshold", () => {
  for (const input of [
    "",
    " ",
    "b",
    "-1",
    "-1MB",
    "1.5 MB",
    "1e3",
    "1,024",
    "0x10",
    "1 2",
    "+ 1",
    "9 TB",
    "1KiB",
    "5kb B",
  ]) {
    assert.equal(parseRuleSizeBytes(input), null, input)
  }
})

test("size limits are exact above Number.MAX_SAFE_INTEGER, including scaled values", () => {
  assert.equal(parseRuleSizeBytes("9223372036854775807"), 9223372036854775807n)
  assert.equal(parseRuleSizeBytes("9223372036854775808"), null)
  assert.equal(parseRuleSizeBytes("8589934591GB"), 9223372035781033984n)
  assert.equal(parseRuleSizeBytes("8589934592GB"), null)
  assert.equal(parseRuleSizeBytes("9".repeat(100000)), null)
  assert.equal(parseRuleSizeBytes("0".repeat(100000) + "1 KB"), 1024n)
})
