import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient } from "@tanstack/react-query"
import { shouldRetryQuery } from "./query-cache"
import { ApiError, deliveryErrorMessage, errorMessage } from "./ui-errors"

test("uncertain delivery stays distinct from an ordinary interruption and a refused retry", () => {
  for (const reason of [
    "smtp: delivery outcome unknown: EOF",
    "send attempt interrupted after the last allowed attempt",
    "queue: send attempt interrupted after the last allowed attempt",
    "投递失败，delivery outcome unknown",
  ]) {
    assert.match(deliveryErrorMessage(reason), /投递结果未知.*重复投递/)
  }
  assert.equal(deliveryErrorMessage("send attempt interrupted"), "发送过程被中断，稍后会自动重试")
  assert.match(
    errorMessage(new ApiError(409, "delivery outcome unknown; refusing to resend")),
    /重复投递/
  )
})

test("partial delivery does not expose the recipient list or imply that nothing was sent", () => {
  for (const error of ["451 Try later", "450 邮箱繁忙", "451 tls: handshake failure"]) {
    const reason = "recipients deferred: one@example.test: " + error
    assert.equal(deliveryErrorMessage(reason), "部分收件人暂未接收，其他收件人可能已收到邮件")
  }
})

test("SMTP replies keep actionable text but no transport diagnostics or extra lines", () => {
  assert.equal(deliveryErrorMessage("550 邮箱已满"), "550 邮箱已满")
  assert.equal(deliveryErrorMessage("450 Busy\r\ninternal detail"), "450 Busy")
  assert.equal(deliveryErrorMessage("550 server 192.0.2.1:2525 refused"), "邮件服务器返回错误 550")
  assert.equal(deliveryErrorMessage("550 邮箱已满\rinternal detail"), "550 邮箱已满")
  assert.ok(deliveryErrorMessage("550 " + "满".repeat(500)).length <= 201)
})

test("query retries stop immediately for invalid responses and client errors", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
  for (const [error, expected] of [
    [new ApiError(0, "invalid"), 1],
    [new ApiError(400, "invalid"), 1],
    [new ApiError(429, "rate limited"), 1],
    [new ApiError(499, "invalid"), 1],
    [new ApiError(500, "unavailable"), 4],
    [new TypeError("offline"), 4],
  ] as const) {
    let calls = 0
    await assert.rejects(
      client.fetchQuery({
        queryKey: ["test", error.message],
        retry: shouldRetryQuery,
        retryDelay: 0,
        queryFn: async () => {
          calls++
          throw error
        },
      }),
      (caught) => caught === error
    )
    assert.equal(calls, expected)
  }
})

test("known recovery instructions survive rendering an already translated API error", () => {
  const error = new ApiError(409, "backup_restore_workspace_limit")
  assert.match(error.message, /清理 \/backups\/restore/)
  assert.equal(errorMessage(error), error.message)
  assert.equal(errorMessage("读取 /private/mailbox 失败", 409), "数据已变化，请刷新后重试")
})

test("API and delivery errors suppress network details and invisible formatting", () => {
  for (const detail of [
    "[2001:db8::a]:993",
    "[::1]:25",
    "2001:db8:0:0:0:0:a:b",
    "access_token=example",
    "Authorization: Bearer example",
    "line\u2028hidden",
    "mail\u202eexample",
  ]) {
    assert.equal(errorMessage("连接 " + detail + " 失败", 400), "请检查输入内容后重试")
    const reply = deliveryErrorMessage("550 " + detail + " refused")
    assert.equal(reply, detail.includes("\u2028") ? "550 line" : "邮件服务器返回错误 550")
  }
  assert.equal(errorMessage("连接失败: upstream unavailable", 403), "无权执行此操作")
  assert.equal(errorMessage("地址无效: 请检查输入"), "地址无效: 请检查输入")
})
