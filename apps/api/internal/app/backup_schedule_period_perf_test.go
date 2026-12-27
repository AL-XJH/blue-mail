package app

import (
	"slices"
	"testing"
	"time"
)

// Use the original minute-by-minute scan independently for each hour as the
// reference. Gaps can map multiple labels to the same real minute.
func TestBackupScheduleResolversMatchMinuteScan(t *testing.T) {
	for _, tc := range []struct{ zone, date string }{
		{"UTC", "2026-01-01"}, {"Asia/Kathmandu", "2026-01-02"},
		{"America/New_York", "2026-03-08"}, {"America/New_York", "2026-11-01"},
		{"Australia/Lord_Howe", "2026-10-04"}, {"Australia/Lord_Howe", "2026-04-05"},
		{"America/Santiago", "2026-09-06"}, {"Pacific/Apia", "2011-12-31"},
		{"Asia/Kathmandu", "1900-01-01"},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		day, err := time.ParseInLocation("2006-01-02 15:04", tc.date+" 12:00", loc)
		if err != nil {
			t.Fatal(err)
		}
		for _, minute := range []int{0, 15, 30, 59} {
			plan := backupSchedule{Period: "hourly", Minute: minute, Time: "00:00", Timezone: tc.zone}
			var want []time.Time
			for h := range 24 {
				wall := h*60 + minute
				next, ok := scanBackupScheduleMinutes(day, wall, loc)
				if got, found := backupScheduleOccurrence(day, wall, loc); found != ok || got != next {
					t.Fatalf("%s %s wall %d got %v %v want %v %v", tc.zone, tc.date, wall, got, found, next, ok)
				}
				if ok && !slices.Contains(want, next) {
					want = append(want, next)
				}
			}
			got := backupScheduleDayOccurrences(day, plan, 0, loc)
			if !slices.Equal(got, want) {
				t.Fatalf("%s %s minute %d got %v want %v", tc.zone, tc.date, minute, got, want)
			}
		}
	}
}

func BenchmarkBackupScheduleHourly(b *testing.B) {
	p := backupSchedule{Period: "hourly", Minute: 30, Time: "00:00", Timezone: "America/New_York"}
	for _, date := range []string{"2026-02-08", "2026-03-08", "2026-11-01"} {
		b.Run(date, func(b *testing.B) {
			now, err := time.Parse(time.RFC3339, date+"T14:00:00Z")
			if err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				previous, err := latestBackupSchedulePeriod(now, p)
				if err != nil || previous.After(now) {
					b.Fatal(previous, err)
				}
				next, err := nextBackupSchedulePeriod(now, p)
				if err != nil || !next.After(now) {
					b.Fatal(next, err)
				}
			}
		})
	}
}

func BenchmarkBackupScheduleDaily(b *testing.B) {
	for _, zone := range []string{"UTC", "America/New_York"} {
		b.Run(zone, func(b *testing.B) {
			p := backupSchedule{Time: "22:45", Timezone: zone}
			now := time.Date(2026, 2, 10, 14, 0, 0, 0, time.UTC)
			for b.Loop() {
				previous, err := latestBackupSchedulePeriod(now, p)
				if err != nil || previous.After(now) {
					b.Fatal(previous, err)
				}
				next, err := nextBackupSchedulePeriod(now, p)
				if err != nil || !next.After(now) {
					b.Fatal(next, err)
				}
			}
		})
	}
}

func scanBackupScheduleMinutes(day time.Time, wall int, loc *time.Location) (time.Time, bool) {
	y, m, d := day.In(loc).Date()
	noon := time.Date(y, m, d, 12, 0, 0, 0, loc)
	start := noon.Add(-18 * time.Hour)
	for n := 0; n < 36*60; n++ {
		candidate := start.Add(time.Duration(n) * time.Minute).Truncate(time.Minute)
		local := candidate.In(loc)
		cy, cm, cd := local.Date()
		if cy == y && cm == m && cd == d && local.Hour()*60+local.Minute() >= wall {
			return candidate.UTC(), true
		}
	}
	return time.Time{}, false
}
