import assert from "node:assert/strict"
import { test } from "node:test"
import { calendarTimeProblem } from "./compose-calendar"
import {
  type ScheduleDraft,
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

const meeting = { ...event, title: "Meeting", start: "2026-03-08T01:30", customDuration: true }

test("calendar invitations reject missing, normalized or unrepresentable times and lengths", () => {
  for (const start of ["", "bad", "2026-02-29T13:00", "2026-04-31T09:00", "2026-01-02T24:00"]) {
    assert.ok(calendarTimeProblem({ ...meeting, start }))
  }
  for (const durationMinutes of [0, -1, 1.2, Number.MAX_SAFE_INTEGER, NaN]) {
    assert.ok(calendarTimeProblem({ ...meeting, durationMinutes }))
  }
  for (const reminderMinutes of [-1, Infinity, 1.2])
    assert.ok(calendarTimeProblem({ ...meeting, reminderMinutes }))
  assert.ok(calendarTimeProblem({ ...meeting, start: "9999-12-31T12:00", allDay: true }))
})

test("DST gaps are rejected for timed events while all-day invitations keep the chosen day", async (t) => {
  const prior = process.env.TZ
  process.env.TZ = "America/New_York"
  t.after(() => {
    if (prior === undefined) delete process.env.TZ
    else process.env.TZ = prior
  })
  const gap = { ...meeting, start: "2026-03-08T02:30" }
  assert.ok(calendarTimeProblem(gap))
  assert.equal(calendarTimeProblem(meeting), undefined)
  const timed = await scheduleToFile(meeting).text()
  assert.ok(timed.includes("DTSTART:20260308T063000Z"))
  assert.ok(timed.includes("DTEND:20260308T073000Z"))
  const day = { ...gap, allDay: true }
  assert.equal(calendarTimeProblem(day), undefined)
  const file = await scheduleToFile(day).text()
  assert.ok(file.includes("DTSTART;VALUE=DATE:20260308"))
  assert.ok(file.includes("DTEND;VALUE=DATE:20260309"))
})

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
