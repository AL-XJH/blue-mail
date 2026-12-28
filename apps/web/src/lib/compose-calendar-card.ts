import { Node } from "@tiptap/core"
import { uiText } from "@/lib/language"

function scheduleRows(attributes: Record<string, string>) {
  const { time, duration, reminder, repeat, location, description } = attributes
  return [
    [uiText("时间"), time],
    [uiText("持续"), duration],
    [uiText("提醒"), reminder],
    [uiText("重复"), repeat],
    location ? [uiText("位置"), location] : undefined,
    description ? [uiText("描述"), description] : undefined,
  ].filter(Boolean) as string[][]
}

export const ScheduleCardNode = Node.create({
  name: "scheduleCard",
  group: "block",
  atom: true,
  selectable: true,
  draggable: false,
  addAttributes() {
    return {
      title: { default: "" },
      time: { default: "" },
      duration: { default: "" },
      reminder: { default: "" },
      repeat: { default: "" },
      location: { default: "" },
      description: { default: "" },
    }
  },
  parseHTML() {
    return [{ tag: "div[data-schedule-card]" }]
  },
  renderText({ node }) {
    return [
      node.attrs.title || uiText("日程"),
      ...scheduleRows(node.attrs).map(([label, value]) => label + "：" + value),
    ].join("\n")
  },
  renderHTML({ HTMLAttributes }) {
    const { title } = HTMLAttributes
    const rows = scheduleRows(HTMLAttributes)
    return [
      "div",
      {
        "data-schedule-card": "true",
        style:
          "border:1px solid #d4d4d8;border-radius:8px;padding:14px 16px;margin:16px 0;background:#fafafa;",
      },
      [
        "div",
        { style: "font-weight:600;font-size:16px;margin-bottom:10px;" },
        title || uiText("日程"),
      ],
      ...rows.map(([label, value]) => [
        "div",
        { style: "margin:6px 0;" },
        ["span", { style: "color:#71717a;" }, `${label}：`],
        value,
      ]),
    ]
  },
})
