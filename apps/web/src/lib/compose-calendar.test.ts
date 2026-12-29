import assert from "node:assert/strict"
import { test } from "node:test"
import {
  type ScheduleDraft,
  reminderLabel,
  scheduleDates,
  scheduleTimeLabel,
  scheduleToFile,
} from "../components/mail-schedule-utils"

const event: ScheduleDraft = {
  title: "Review",
  start: "2030-01-10T14:30",
  durationMinutes: 60,
  reminderMinutes: 0,
  repeat: "none",
  allDay: false,
  customDuration: false,
  customReminder: false,
  lunar: false,
  location: "",
  description: "",
}

test("calendar attachments include an on-time alarm for zero minutes and preserve lead times", async () => {
  for (const allDay of [false, true]) {
    for (const reminderMinutes of [0, 15, 1440]) {
      const file = scheduleToFile({ ...event, allDay, reminderMinutes })
      const lines = (await file.text()).split("\r\n")
      const alarm = lines.indexOf("BEGIN:VALARM")
      assert.ok(alarm > lines.indexOf("BEGIN:VEVENT"))
      assert.deepEqual(lines.slice(alarm, alarm + 5), [
        "BEGIN:VALARM",
        reminderMinutes ? "TRIGGER:-PT" + reminderMinutes + "M" : "TRIGGER:PT0M",
        "ACTION:DISPLAY",
        "DESCRIPTION:Review",
        "END:VALARM",
      ])
    }
  }
})

test("no reminder exports no alarm, including on recurring all-day events", async () => {
  assert.equal(reminderLabel(null), "不提醒")
  assert.equal(reminderLabel(0), "准时")
  for (const allDay of [true, false]) {
    const file = scheduleToFile({ ...event, allDay, repeat: "weekly", reminderMinutes: null })
    const text = await file.text()
    assert.doesNotMatch(text, /VALARM|TRIGGER|ACTION:DISPLAY/)
    assert.match(text, /RRULE:FREQ=WEEKLY/)
    assert.ok(text.endsWith("END:VEVENT\r\nEND:VCALENDAR\r\n"))
  }
})

test("lunar annotations follow the selected local day without changing recurrence or event time", async (t) => {
  const previous = process.env.TZ
  process.env.TZ = "Asia/Shanghai"
  t.after(() => {
    if (previous === undefined) delete process.env.TZ
    else process.env.TZ = previous
  })
  const schedule: ScheduleDraft = {
    ...event,
    start: "2026-02-17T00:15",
    lunar: true,
    repeat: "yearly",
    description: "Family",
  }
  for (const allDay of [false, true]) {
    const selected = { ...schedule, allDay }
    const file = (await scheduleToFile(selected).text()).replaceAll("\r\n ", "")
    const label = scheduleTimeLabel(selected)
    const note = label.match(/首日农历[^）]+/)?.[0]
    assert.ok(note?.includes("正月"))
    assert.ok(file.includes("DESCRIPTION:Family\\n" + note + "\r\n"))
    const original = await scheduleToFile({ ...selected, lunar: false }).text()
    assert.doesNotMatch(original, /农历/)
    const times = (text: string) =>
      text.split("\r\n").filter((line) => /^(DTSTART|DTEND|RRULE)/.test(line))
    assert.deepEqual(times(file), times(original))
  }
})

test("calendar text normalizes all newline forms before escaping and folding", async () => {
  const description = "a\rb\r\nc\nd,;\\" + "日程".repeat(30)
  const text = await scheduleToFile({ ...event, description }).text()
  for (const line of text.split("\r\n")) {
    assert.doesNotMatch(line, /[\r\n]/)
    assert.ok(Buffer.byteLength(line) <= 75)
  }
  assert.ok(
    text.replaceAll("\r\n ", "").includes("DESCRIPTION:a\\nb\\nc\\nd\\,\\;\\\\" + "日程".repeat(30))
  )
})

test("invalid times or out-of-range durations never become an event at the current time", () => {
  for (const override of [
    { start: "" },
    { start: "2030-02-29T14:30" },
    { start: "2030-01-10T24:00" },
    { durationMinutes: 0 },
    { durationMinutes: 1e12 },
    { reminderMinutes: 1.5 },
    { start: "9999-12-31T12:00", allDay: true },
  ]) {
    const invalid = { ...event, ...override }
    assert.equal(scheduleDates(invalid), undefined)
    assert.throws(() => scheduleToFile(invalid), RangeError)
    assert.throws(() => scheduleTimeLabel(invalid), RangeError)
  }
})

test("calendar cards and files agree across DST gaps, overnight events and short all-day dates", async (t) => {
  const previous = process.env.TZ
  process.env.TZ = "America/New_York"
  t.after(() => {
    if (previous === undefined) delete process.env.TZ
    else process.env.TZ = previous
  })
  const gap = { ...event, start: "2026-03-08T02:30" }
  assert.equal(scheduleDates(gap), undefined)
  const allDay = await scheduleToFile({ ...gap, allDay: true }).text()
  assert.match(allDay, /DTSTART;VALUE=DATE:20260308\r\nDTEND;VALUE=DATE:20260309/)
  const overnight = { ...event, start: "2026-03-07T23:30", durationMinutes: 180 }
  assert.match(scheduleTimeLabel(overnight, "en"), /03\/07\/2026.*03\/08\/2026/)
  assert.match(
    await scheduleToFile(overnight).text(),
    /DTSTART:20260308T043000Z\r\nDTEND:20260308T073000Z/
  )
})

test("calendar filenames preserve complete characters and a visible .ics extension", async () => {
  const prefix = "a".repeat(63)
  const title = prefix + "📅"
  const file = scheduleToFile({ ...event, title })
  assert.equal(file.name, prefix + ".ics")
  assert.ok((await file.text()).replaceAll("\r\n ", "").includes("SUMMARY:" + title))
  const long = scheduleToFile({ ...event, title: "📅".repeat(100) })
  assert.ok(Buffer.byteLength(long.name) <= 200)
  assert.match(long.name, /^📅+\.ics$/u)
  const unsafe = scheduleToFile({ ...event, title: "Q1\u202egnp\u0000" })
  assert.equal(unsafe.name, "Q1gnp.ics")
  assert.equal(scheduleToFile({ ...event, title: "\u2066\u2069" }).name, "schedule.ics")
})
