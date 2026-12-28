import assert from "node:assert/strict"
import { test } from "node:test"
import { scheduleToFile } from "@/components/mail-schedule-utils"
import { calendarTimeProblem } from "./compose-calendar"

const meeting = {
  title: "Meeting",
  start: "2026-03-08T01:30",
  durationMinutes: 60,
  reminderMinutes: 0,
  repeat: "none" as const,
  allDay: false,
  customDuration: true,
  customReminder: false,
  lunar: false,
  location: "",
  description: "",
}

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
