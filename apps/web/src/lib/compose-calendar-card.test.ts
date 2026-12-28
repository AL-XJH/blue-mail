import assert from "node:assert/strict"
import { test } from "node:test"
import { generateText } from "@tiptap/core"
import StarterKit from "@tiptap/starter-kit"
import { ScheduleCardNode } from "./compose-calendar-card"

const attrs = {
  title: "讨论",
  time: "2026-12-29 09:00",
  duration: "1小时",
  reminder: "准时",
  repeat: "永不",
  location: "会议室",
  description: "带上资料",
}
function invitationText(fields: typeof attrs) {
  return generateText(
    {
      type: "doc",
      content: [
        { type: "paragraph", content: [{ type: "text", text: "邀请" }] },
        { type: "scheduleCard", attrs: fields },
        { type: "paragraph", content: [{ type: "text", text: "谢谢" }] },
      ],
    },
    [StarterKit, ScheduleCardNode],
    { blockSeparator: "\n" }
  )
}
test("plain text messages keep calendar details between surrounding paragraphs", () => {
  assert.equal(
    invitationText(attrs),
    "邀请\n讨论\n时间：2026-12-29 09:00\n持续：1小时\n提醒：准时\n重复：永不\n位置：会议室\n描述：带上资料\n谢谢"
  )
})
test("plain text calendar cards omit absent optional fields", () => {
  assert.equal(
    invitationText({ ...attrs, title: "", location: "", description: "" }),
    "邀请\n日程\n时间：2026-12-29 09:00\n持续：1小时\n提醒：准时\n重复：永不\n谢谢"
  )
})
