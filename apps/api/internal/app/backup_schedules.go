package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"time"
	_ "time/tzdata" // Portable IANA zones, including minimal container images.
)

const backupSchedulesKey = "backup.schedules.v1"

type backupSchedule struct {
	DestinationID string     `json:"destinationId"`
	Enabled       bool       `json:"enabled"`
	Time          string     `json:"time"`
	Timezone      string     `json:"timezone"`
	Period        string     `json:"period,omitempty"`
	Minute        int        `json:"minute,omitempty"`
	Weekdays      []int      `json:"weekdays,omitempty"`
	DayOfMonth    int        `json:"dayOfMonth,omitempty"`
	Interval      int        `json:"interval,omitempty"`
	Unit          string     `json:"unit,omitempty"`
	AnchorAt      *time.Time `json:"anchorAt,omitempty"`
	NextRunAt     *time.Time `json:"nextRunAt,omitempty"`
	LastJobID     string     `json:"lastJobId,omitempty"`
	LastErrorCode string     `json:"lastErrorCode,omitempty"`
	Generation    string     `json:"generation"`
	Recipient     string     `json:"recipient"`
	Fingerprint   string     `json:"fingerprint"`
}

type backupSchedules struct {
	Version int              `json:"version"`
	Items   []backupSchedule `json:"items"`
}

type backupScheduleView struct {
	DestinationID string     `json:"destinationId"`
	Enabled       bool       `json:"enabled"`
	Time          string     `json:"time"`
	Timezone      string     `json:"timezone"`
	Period        string     `json:"period,omitempty"`
	Minute        int        `json:"minute,omitempty"`
	Weekdays      []int      `json:"weekdays,omitempty"`
	DayOfMonth    int        `json:"dayOfMonth,omitempty"`
	Interval      int        `json:"interval,omitempty"`
	Unit          string     `json:"unit,omitempty"`
	NextRunAt     *time.Time `json:"nextRunAt,omitempty"`
	LastJobID     string     `json:"lastJobId,omitempty"`
	LastErrorCode string     `json:"lastErrorCode,omitempty"`
}

func parseBackupScheduleFields(clock, zone string) (int, error) {
	if len(clock) != 5 || clock[2] != ':' || clock[0] < '0' || clock[0] > '9' || clock[1] < '0' || clock[1] > '9' || clock[3] < '0' || clock[3] > '9' || clock[4] < '0' || clock[4] > '9' || zone == "" || zone == "Local" || len(zone) > 128 {
		return 0, errBackupInvalid
	}
	hour, e1 := strconv.Atoi(clock[:2])
	minute, e2 := strconv.Atoi(clock[3:])
	if e1 != nil || e2 != nil || hour > 23 || minute > 59 {
		return 0, errBackupInvalid
	}
	return hour*60 + minute, nil
}

func parseBackupSchedule(clock, zone string) (int, *time.Location, error) {
	wall, err := parseBackupScheduleFields(clock, zone)
	if err != nil {
		return 0, nil, err
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return 0, nil, errBackupInvalid
	}
	return wall, loc, nil
}

// Both resolvers search the same 36 real hours around local noon. Direct
// arithmetic is exact only if the whole window has one minute-aligned offset.
func backupScheduleWindow(noon time.Time) (time.Time, bool) {
	start := noon.Add(-18 * time.Hour).Truncate(time.Minute)
	_, end := start.ZoneBounds()
	_, offset := start.Zone()
	return start, offset%60 == 0 && (end.IsZero() || !end.Before(start.Add(36*time.Hour)))
}

// One canonical occurrence per local calendar day. During a repeated hour choose
// the earliest real instant; during a missing time choose the first real minute
// at/after the requested wall time. A completely skipped local date has no run.
func backupScheduleOccurrence(day time.Time, wall int, loc *time.Location) (time.Time, bool) {
	y, m, d := day.In(loc).Date()
	noon := time.Date(y, m, d, 12, 0, 0, 0, loc)
	start, fixed := backupScheduleWindow(noon)
	if fixed {
		return noon.UTC().Add(time.Duration(wall-12*60) * time.Minute), true
	}
	for n := 0; n < 36*60; n++ {
		candidate := start.Add(time.Duration(n) * time.Minute)
		local := candidate.In(loc)
		cy, cm, cd := local.Date()
		if cy == y && cm == m && cd == d && local.Hour()*60+local.Minute() >= wall {
			return candidate.UTC(), true
		}
	}
	return time.Time{}, false
}

func (a *App) loadBackupSchedules(ctx context.Context) (backupSchedules, string, error) {
	state := backupSchedules{Version: 1, Items: []backupSchedule{}}
	raw, err := a.backupRead(ctx, backupSchedulesKey, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return state, "", nil
	}
	if err != nil {
		return state, "", err
	}
	if state.Version != 1 || len(state.Items) > 64 {
		return state, "", errBackupInvalid
	}
	seen := map[string]bool{}
	for _, p := range state.Items {
		if p.DestinationID == "" || seen[p.DestinationID] || p.Generation == "" {
			return state, "", errBackupInvalid
		}
		// A zone alias can disappear after a host migration. Resolve it only
		// when validating a change or computing this plan's occurrences.
		if _, err := parseBackupScheduleFields(p.Time, p.Timezone); err != nil {
			return state, "", err
		}
		if err := validateBackupPeriodFields(p); err != nil {
			return state, "", err
		}
		if p.Enabled && (p.NextRunAt == nil || p.Recipient == "" || p.Fingerprint == "") {
			return state, "", errBackupInvalid
		}
		seen[p.DestinationID] = true
	}
	return state, raw, nil
}

type backupScheduleRequest struct {
	Revision             string `json:"revision"`
	DestinationsRevision string `json:"destinationsRevision"`
	ExpectedRecipient    string `json:"expectedRecipient"`
	Enabled              bool   `json:"enabled"`
	Time                 string `json:"time"`
	Timezone             string `json:"timezone"`
	Period               string `json:"period,omitempty"`
	Minute               int    `json:"minute,omitempty"`
	Weekdays             []int  `json:"weekdays,omitempty"`
	DayOfMonth           int    `json:"dayOfMonth,omitempty"`
	Interval             int    `json:"interval,omitempty"`
	Unit                 string `json:"unit,omitempty"`
}

type backupScheduleChange struct {
	drive         backupDriveGuard
	state         backupSchedules
	raw, vaultRaw string
	plan          backupSchedule
}

// Weekdays are validated as unique and the scheduler ignores their order.
func (p backupSchedule) sameActiveSchedule(other backupSchedule) bool {
	if !p.Enabled || !other.Enabled || p.DestinationID != other.DestinationID ||
		p.Fingerprint != other.Fingerprint || p.Recipient != other.Recipient ||
		backupSchedulePeriod(p) != backupSchedulePeriod(other) || p.Time != other.Time || p.Timezone != other.Timezone ||
		p.Minute != other.Minute || p.DayOfMonth != other.DayOfMonth || len(p.Weekdays) != len(other.Weekdays) ||
		p.Interval != other.Interval || p.Unit != other.Unit {
		return false
	}
	for _, day := range p.Weekdays {
		if !slices.Contains(other.Weekdays, day) {
			return false
		}
	}
	return true
}

// Preview and save must resolve the same destination, configuration revision
// and existing interval anchor. Only save commits the resulting change.
func (a *App) prepareBackupSchedule(ctx context.Context, id string, req backupScheduleRequest) (*backupScheduleChange, error) {
	plan := backupSchedule{DestinationID: id, Enabled: req.Enabled, Time: req.Time, Timezone: req.Timezone,
		Period: req.Period, Minute: req.Minute, Weekdays: append([]int(nil), req.Weekdays...),
		DayOfMonth: req.DayOfMonth, Interval: req.Interval, Unit: req.Unit}
	if plan.Period == "hourly" || plan.Period == "interval" {
		if plan.Time == "" {
			plan.Time = "00:00"
		}
	}
	if plan.Period == "interval" {
		anchor := a.now().UTC()
		plan.AnchorAt = &anchor
	}
	if err := validateBackupSchedulePeriod(plan); err != nil {
		return nil, err
	}
	state, raw, err := a.loadBackupSchedules(ctx)
	if err != nil {
		return nil, err
	}
	if req.Revision != backupRevision(raw) {
		return nil, errBackupConflict
	}
	vault, vaultRaw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return nil, err
	}
	if req.DestinationsRevision != backupRevision(vaultRaw) {
		return nil, errBackupConflict
	}
	// Deleting a destination must not permanently consume one of the 64 plan
	// slots. Prune only entries whose destination no longer exists, as part of
	// this administrator-authorized CAS write; history jobs remain untouched.
	exists := map[string]bool{}
	for _, record := range vault.Items {
		exists[record.Config.ID] = true
	}
	kept := make([]backupSchedule, 0, len(state.Items))
	for _, plan := range state.Items {
		if exists[plan.DestinationID] {
			kept = append(kept, plan)
		}
	}
	state.Items = kept
	var target *backupDestinationRecord
	for i := range vault.Items {
		if vault.Items[i].Config.ID == id {
			target = &vault.Items[i]
			break
		}
	}
	if target == nil {
		return nil, errBackupMissing
	}
	index := -1
	for i, p := range state.Items {
		if p.DestinationID == id {
			index = i
			break
		}
	}
	if index >= 0 {
		plan.LastJobID = state.Items[index].LastJobID
		// interval 计划只改别的字段时保留原锚点：否则每次保存都把相位平移到
		// 「现在」，管理员改个时区/收件人就会让下次执行时间整体漂移。
		// 新建、周期或单位变化、从停用改为启用时仍然重新锚定。
		if old := state.Items[index]; plan.Period == "interval" && old.Period == "interval" &&
			old.Enabled && old.AnchorAt != nil && old.Interval == plan.Interval && old.Unit == plan.Unit {
			anchor := *old.AnchorAt
			plan.AnchorAt = &anchor
		}
	}
	var drive backupDriveGuard
	if req.Enabled {
		if target.Config.Disabled {
			return nil, errBackupInvalid
		}
		if !drive.accepts(ctx, a, *target) {
			return nil, errBackupAuth
		}
		recipient, err := a.backupCaptureConfigurationFor(ctx)
		if err != nil {
			return nil, err
		}
		if req.ExpectedRecipient != recipient {
			return nil, errBackupConflict
		}
		plan.Recipient, plan.Fingerprint = recipient, backupTargetFingerprint(*target)
		if index >= 0 && plan.sameActiveSchedule(state.Items[index]) {
			// A due run may still be waiting for queue capacity. Only admission
			// should advance it, using the same generation for deduplication.
			old := state.Items[index]
			plan.NextRunAt, plan.Generation = old.NextRunAt, old.Generation
		} else {
			next, err := nextBackupSchedulePeriod(a.now(), plan)
			if err != nil {
				return nil, err
			}
			plan.NextRunAt = &next
		}
	}
	if plan.Generation == "" {
		plan.Generation = newID("bsg")
	}
	if index < 0 {
		state.Items = append(state.Items, plan)
	} else {
		state.Items[index] = plan
	}
	if len(state.Items) > 64 {
		return nil, errBackupLimit
	}
	return &backupScheduleChange{drive: drive, state: state, raw: raw, vaultRaw: vaultRaw, plan: plan}, nil
}

func (a *App) saveBackupSchedule(ctx context.Context, id string, req backupScheduleRequest) error {
	change, err := a.prepareBackupSchedule(ctx, id, req)
	if err != nil {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := a.checkBackupConfigurationTx(ctx, tx, change.vaultRaw, change.plan.Recipient); err != nil {
		return err
	}
	if err := change.drive.checkTx(ctx, a, tx); err != nil {
		return err
	}
	if err := a.backupCAS(ctx, tx, backupSchedulesKey, change.raw, change.state); err != nil {
		return err
	}
	return tx.Commit()
}

// runDueBackupSchedules only creates bounded queue work. It performs no snapshot
// collection or network transfer and is safe for concurrent process ticks.
func (a *App) runDueBackupSchedules(ctx context.Context) error {
	state, _, err := a.loadBackupSchedules(ctx)
	if err != nil {
		return err
	}
	var firstErr error
	for _, p := range state.Items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !p.Enabled || p.NextRunAt == nil || p.NextRunAt.After(a.now()) {
			continue
		}
		if err := a.enqueueDueBackupSchedule(ctx, p.DestinationID); err != nil {
			if errors.Is(err, errBackupConflict) || errors.Is(err, errBackupQueue) {
				continue
			}
			// 一个计划失败不能拖住后面所有计划：记下来继续跑完这一轮。
			if firstErr == nil {
				firstErr = err
			}
			a.log.Warn("failed to enqueue due backup schedule", "destination", p.DestinationID, "error", err)
		}
	}
	return firstErr
}

func (a *App) enqueueDueBackupSchedule(ctx context.Context, id string) error {
	state, raw, err := a.loadBackupSchedules(ctx)
	if err != nil {
		return err
	}
	index := -1
	for i, p := range state.Items {
		if p.DestinationID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return nil
	}
	plan := state.Items[index]
	now := a.now().UTC()
	if !plan.Enabled || plan.NextRunAt == nil || plan.NextRunAt.After(now) {
		return nil
	}
	vault, vaultRaw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return err
	}
	var target *backupDestinationRecord
	for i := range vault.Items {
		if vault.Items[i].Config.ID == id {
			target = &vault.Items[i]
			break
		}
	}
	code := ""
	if target == nil || target.Config.Disabled || backupTargetFingerprint(*target) != plan.Fingerprint {
		code = "destination_changed"
	}
	recipient, capErr := a.backupCaptureConfigurationFor(ctx)
	var drive backupDriveGuard
	if code == "" && (capErr != nil || !drive.accepts(ctx, a, *target)) {
		// 采集能力不可用（主密钥缺失、网络策略没配、执行器没启动）不算「用户改了
		// 配置」：跳过这一次，但保留计划、推进到下一个周期。以前直接停用，配置
		// 修好之后这个计划也再不会跑了。
		next, nextErr := nextBackupSchedulePeriod(now, plan)
		if nextErr != nil {
			return nextErr
		}
		state.Items[index].NextRunAt = &next
		state.Items[index].LastErrorCode = "configuration_unavailable"
		return a.backupCAS(ctx, a.db, backupSchedulesKey, raw, state)
	}
	if recipient != plan.Recipient {
		code = "capture_configuration_changed"
	}
	if code != "" {
		state.Items[index].Enabled = false
		state.Items[index].NextRunAt = nil
		state.Items[index].LastErrorCode = code
		return a.backupCAS(ctx, a.db, backupSchedulesKey, raw, state)
	}
	occurrence, err := latestBackupSchedulePeriod(now, plan)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(id + "\x00" + plan.Generation + "\x00" + occurrence.UTC().Format(time.RFC3339Nano)))
	requestID := "schedule_" + hex.EncodeToString(digest[:])
	identity := sha256.Sum256([]byte("backup-scheduler\x00" + requestID))
	jobID := "bkj_" + hex.EncodeToString(identity[:16])
	next, err := nextBackupSchedulePeriod(now, plan)
	if err != nil {
		return err
	}
	state.Items[index].NextRunAt = &next
	state.Items[index].LastJobID = jobID
	state.Items[index].LastErrorCode = ""
	_, err = a.enqueueBackupJobGuarded(ctx, "backup-scheduler", requestID, "", []string{id}, "snapshot", plan.Recipient, []string{backupRevision(vaultRaw)}, func(db dbExecutor) error { return a.backupCAS(ctx, db, backupSchedulesKey, raw, state) })
	return err
}
