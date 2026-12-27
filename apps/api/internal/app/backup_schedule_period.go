package app

import (
	"time"
)

func backupSchedulePeriod(p backupSchedule) string {
	if p.Period == "" {
		return "daily"
	}
	return p.Period
}

func backupScheduleInterval(p backupSchedule) (time.Duration, error) {
	var unit time.Duration
	var maximum, minimum int
	switch p.Unit {
	case "minutes":
		unit, maximum, minimum = time.Minute, 366*24*60, 5
	case "hours":
		unit, maximum, minimum = time.Hour, 8760, 1
	case "days":
		unit, maximum, minimum = 24*time.Hour, 366, 1
	default:
		return 0, errBackupInvalid
	}
	if p.Interval < minimum || p.Interval > maximum {
		return 0, errBackupInvalid
	}
	return time.Duration(p.Interval) * unit, nil
}

func validateBackupSchedulePeriod(p backupSchedule) error {
	_, _, err := parseBackupSchedulePeriod(p)
	return err
}

func parseBackupSchedulePeriod(p backupSchedule) (int, *time.Location, error) {
	wall, loc, err := parseBackupSchedule(p.Time, p.Timezone)
	if err != nil {
		return 0, nil, err
	}
	return wall, loc, validateBackupPeriodFields(p)
}

func validateBackupPeriodFields(p backupSchedule) error {
	period := backupSchedulePeriod(p)
	if period != "weekly" && len(p.Weekdays) != 0 || period != "monthly" && p.DayOfMonth != 0 || period != "hourly" && p.Minute != 0 || period != "interval" && (p.Interval != 0 || p.Unit != "" || p.AnchorAt != nil) {
		return errBackupInvalid
	}
	switch period {
	case "daily":
	case "hourly":
		if p.Minute < 0 || p.Minute > 59 || p.Time != "00:00" {
			return errBackupInvalid
		}
	case "weekly":
		if len(p.Weekdays) < 1 || len(p.Weekdays) > 7 {
			return errBackupInvalid
		}
		seen := map[int]bool{}
		for _, day := range p.Weekdays {
			if day < 0 || day > 6 || seen[day] {
				return errBackupInvalid
			}
			seen[day] = true
		}
	case "monthly":
		if p.DayOfMonth < 1 || p.DayOfMonth > 31 {
			return errBackupInvalid
		}
	case "interval":
		if p.Time != "00:00" || p.AnchorAt == nil || p.AnchorAt.IsZero() || p.AnchorAt.Year() < 1 || p.AnchorAt.Year() > 9998 {
			return errBackupInvalid
		}
		if _, err := backupScheduleInterval(p); err != nil {
			return err
		}
	default:
		return errBackupInvalid
	}
	return nil
}

func backupScheduleDayOccurrences(day time.Time, p backupSchedule, wall int, loc *time.Location) []time.Time {
	y, m, d := day.In(loc).Date()
	switch backupSchedulePeriod(p) {
	case "weekly":
		matched := false
		for _, weekday := range p.Weekdays {
			matched = matched || int(day.In(loc).Weekday()) == weekday
		}
		if !matched {
			return nil
		}
	case "monthly":
		last := time.Date(y, m+1, 0, 12, 0, 0, 0, loc).Day()
		target := p.DayOfMonth
		if target > last {
			target = last
		}
		if d != target {
			return nil
		}
	}
	if backupSchedulePeriod(p) != "hourly" {
		if occurrence, ok := backupScheduleOccurrence(day, wall, loc); ok {
			return []time.Time{occurrence}
		}
		return nil
	}
	// Use the same UTC minute range as backupScheduleOccurrence. On a
	// constant-offset day all 24 labels can be placed directly.
	noon := time.Date(y, m, d, 12, 0, 0, 0, loc)
	start, fixed := backupScheduleWindow(noon)
	values := make([]time.Time, 0, 24)
	if fixed {
		first := noon.UTC().Add(-12*time.Hour + time.Duration(p.Minute)*time.Minute)
		for h := range 24 {
			values = append(values, first.Add(time.Duration(h)*time.Hour))
		}
		return values
	}
	// Visit real minutes in order, keeping the next unfulfilled wall label.
	// A fold cannot repeat a consumed label. A gap may satisfy multiple
	// labels at the same instant, which must be emitted only once.
	target := p.Minute
	for n := 0; n < 36*60 && target < 24*60; n++ {
		candidate := start.Add(time.Duration(n) * time.Minute)
		local := candidate.In(loc)
		cy, cm, cd := local.Date()
		if cy != y || cm != m || cd != d {
			continue
		}
		minute := local.Hour()*60 + local.Minute()
		if minute < target {
			continue
		}
		values = append(values, candidate.UTC())
		for target <= minute {
			target += 60
		}
	}
	return values
}

// Advance calendar labels independently of local timezone normalization. A
// completely skipped date (e.g. Samoa 2011-12-30) must not loop on the same
// normalized day or masquerade as a different month's scheduled occurrence.
func backupScheduleCalendarDay(reference time.Time, delta int, loc *time.Location) (time.Time, bool) {
	y, m, d := reference.In(loc).Date()
	label := time.Date(y, m, d, 12, 0, 0, 0, time.UTC).AddDate(0, 0, delta)
	y, m, d = label.Date()
	day := time.Date(y, m, d, 12, 0, 0, 0, loc)
	actualY, actualM, actualD := day.Date()
	return day, actualY == y && actualM == m && actualD == d
}

func nextBackupSchedulePeriod(after time.Time, p backupSchedule) (time.Time, error) {
	wall, loc, err := parseBackupSchedulePeriod(p)
	if err != nil {
		return time.Time{}, err
	}
	if backupSchedulePeriod(p) == "interval" {
		duration, _ := backupScheduleInterval(p)
		anchor := p.AnchorAt.UTC()
		if after.Before(anchor) {
			return anchor.Add(duration), nil
		}
		elapsed := after.Sub(anchor)
		return after.Add(duration - elapsed%duration).UTC(), nil
	}
	for n := 0; n < 370; n++ {
		day, exists := backupScheduleCalendarDay(after, n, loc)
		if !exists {
			continue
		}
		for _, candidate := range backupScheduleDayOccurrences(day, p, wall, loc) {
			if candidate.After(after) {
				return candidate, nil
			}
		}
	}
	return time.Time{}, errBackupInvalid
}

func latestBackupSchedulePeriod(now time.Time, p backupSchedule) (time.Time, error) {
	wall, loc, err := parseBackupSchedulePeriod(p)
	if err != nil {
		return time.Time{}, err
	}
	if backupSchedulePeriod(p) == "interval" {
		duration, _ := backupScheduleInterval(p)
		anchor := p.AnchorAt.UTC()
		if now.Before(anchor.Add(duration)) {
			return time.Time{}, errBackupInvalid
		}
		return now.Add(-now.Sub(anchor) % duration).UTC(), nil
	}
	lookback := 40
	if backupSchedulePeriod(p) == "monthly" {
		lookback = 370
	}
	for n := 0; n < lookback; n++ {
		day, exists := backupScheduleCalendarDay(now, -n, loc)
		if !exists {
			continue
		}
		values := backupScheduleDayOccurrences(day, p, wall, loc)
		for i := len(values) - 1; i >= 0; i-- {
			if !values[i].After(now) {
				return values[i], nil
			}
		}
	}
	return time.Time{}, errBackupInvalid
}
