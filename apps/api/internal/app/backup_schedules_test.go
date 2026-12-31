package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func scheduleFixture(t *testing.T) (*App, string, func(time.Time)) {
	t.Helper()
	a := newTestApp(t)
	_, ids, _ := backupSnapshotJobFixture(t, a)
	var clock atomic.Pointer[time.Time]
	now := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	clock.Store(&now)
	a.setNow(func() time.Time { return *clock.Load() })
	return a, ids[0], func(value time.Time) { clock.Store(&value) }
}

func setDailySchedule(t *testing.T, a *App, id string, enabled bool) {
	t.Helper()
	_, raw, err := a.loadBackupSchedules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, vaultRaw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.saveBackupSchedule(t.Context(), id, backupScheduleRequest{Revision: backupRevision(raw), DestinationsRevision: backupRevision(vaultRaw), ExpectedRecipient: backupTestRecipient(t, a), Enabled: enabled, Time: "09:00", Timezone: "Asia/Shanghai"}); err != nil {
		t.Fatal(err)
	}
}

func TestBackupDailyScheduleAtomicAdmissionAndMultiInstanceDedup(t *testing.T) {
	a, id, setTime := scheduleFixture(t)
	setDailySchedule(t, a, id, true)
	state, _, err := a.loadBackupSchedules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	due := *state.Items[0].NextRunAt
	if !due.Equal(time.Date(2026, 10, 30, 1, 0, 0, 0, time.UTC)) {
		t.Fatal("wrong zoned time", due)
	}
	if err := a.runDueBackupSchedules(t.Context()); err != nil {
		t.Fatal(err)
	}
	registry, _, _ := a.backupRegistry(t.Context())
	if len(registry.Pending) != 0 {
		t.Fatal("schedule triggered early")
	}
	setTime(due.Add(time.Minute))
	other := cloneTestApp(a)
	var wg sync.WaitGroup
	for _, instance := range []*App{a, other, a, other} {
		wg.Add(1)
		go func(v *App) {
			defer wg.Done()
			if err := v.runDueBackupSchedules(t.Context()); err != nil {
				t.Error(err)
			}
		}(instance)
	}
	wg.Wait()
	registry, _, err = a.backupRegistry(t.Context())
	if err != nil || len(registry.Pending) != 1 {
		t.Fatal("duplicate/missing scheduled work", err, len(registry.Pending))
	}
	state, raw, err := a.loadBackupSchedules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p := state.Items[0]
	if p.LastJobID != registry.Pending[0] || p.NextRunAt == nil || !p.NextRunAt.After(a.now()) {
		t.Fatal("cursor and job not committed together")
	}
	if strings.Contains(raw, backupTestRecipient(t, a)) || strings.Contains(raw, "Asia/Shanghai") {
		t.Fatal("schedule state not encrypted")
	}
	job, _, err := a.backupReadJob(t.Context(), p.LastJobID)
	if err != nil || job.Kind != "snapshot" || len(job.Targets) != 1 || job.Targets[0].ID != id {
		t.Fatal("wrong scheduled target", err)
	}
	// Simulate restart after several missed days: at most one current catchup.
	setTime(due.Add(5*24*time.Hour + time.Minute))
	if err := other.runDueBackupSchedules(t.Context()); err != nil {
		t.Fatal(err)
	}
	registry, _, _ = a.backupRegistry(t.Context())
	if len(registry.Pending) != 2 {
		t.Fatal("missed runs replayed as a storm", len(registry.Pending))
	}
}

func fillBackupScheduleQueue(t *testing.T, a *App, id string) {
	t.Helper()
	_, raw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for n := range backupQueueLimit {
		if _, err := a.enqueueBackupSnapshot(t.Context(), "synthetic-filler", fmt.Sprintf("filler-request-%04d", n), []string{id}, backupRevision(raw), backupTestRecipient(t, a)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBackupDailyScheduleQueueFullDoesNotConsumeOccurrence(t *testing.T) {
	a, id, setTime := scheduleFixture(t)
	setDailySchedule(t, a, id, true)
	state, _, _ := a.loadBackupSchedules(t.Context())
	due := *state.Items[0].NextRunAt
	setTime(due)
	fillBackupScheduleQueue(t, a, id)
	if err := a.runDueBackupSchedules(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, _, _ = a.loadBackupSchedules(t.Context())
	if state.Items[0].LastJobID != "" || !state.Items[0].NextRunAt.Equal(due) {
		t.Fatal("full queue consumed due time")
	}
	registry, _, _ := a.backupRegistry(t.Context())
	if err := a.cancelBackupUpload(t.Context(), registry.Pending[0]); err != nil {
		t.Fatal(err)
	}
	if err := a.runDueBackupSchedules(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, _, _ = a.loadBackupSchedules(t.Context())
	if state.Items[0].LastJobID == "" {
		t.Fatal("due work lost after capacity released")
	}
}

func TestBackupScheduleResaveWhileQueueFull(t *testing.T) {
	a, id, setTime := scheduleFixture(t)
	ctx := t.Context()
	req := backupScheduleRequest{Period: "monthly", DayOfMonth: 31, Time: "09:00", Timezone: "UTC"}
	savePeriodSchedule(t, a, id, req)
	fillBackupScheduleQueue(t, a, id)
	before, raw, err := a.loadBackupSchedules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := before.Items[0]
	setTime(old.NextRunAt.Add(time.Minute))
	if err := a.runDueBackupSchedules(ctx); err != nil {
		t.Fatal(err)
	}

	client := backupLoggedInAdmin(t, a)
	path := "/api/admin/backups/destinations/" + id + "/schedule"
	_, vault, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req.Enabled, req.Revision, req.DestinationsRevision, req.ExpectedRecipient = true, backupRevision(raw), backupRevision(vault), backupTestRecipient(t, a)
	next := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	var preview struct{ Items []struct{ RunAt time.Time } }
	if status := client.do("POST", path+"/preview", req, &preview); status != http.StatusOK || len(preview.Items) != 5 || !preview.Items[0].RunAt.Equal(next) {
		t.Fatal("preview should start with the next future date", status, preview)
	}
	if status := client.do("POST", path, req, nil); status != http.StatusOK {
		t.Fatal("resave", status)
	}
	state, _, err := a.loadBackupSchedules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p := state.Items[0]; p.NextRunAt == nil || !p.NextRunAt.Equal(*old.NextRunAt) || p.Generation != old.Generation {
		t.Errorf("resave moved due time from %v to %v, generation changed=%t", old.NextRunAt, p.NextRunAt, p.Generation != old.Generation)
	}
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || len(registry.Pending) != backupQueueLimit {
		t.Fatal("expected full queue", err)
	}
	for _, job := range registry.Pending[:2] {
		if err := a.cancelBackupUpload(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := a.runDueBackupSchedules(ctx); err != nil {
			t.Fatal(err)
		}
	}
	registry, _, err = a.backupRegistry(ctx)
	if err != nil || len(registry.Pending) != backupQueueLimit-1 {
		t.Fatalf("admitted %d jobs after releasing two slots, want 1, err=%v", len(registry.Pending)-(backupQueueLimit-2), err)
	}
	state, _, err = a.loadBackupSchedules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p := state.Items[0]; p.LastJobID != registry.Pending[len(registry.Pending)-1] || p.NextRunAt == nil || !p.NextRunAt.Equal(next) {
		t.Fatal("admission did not advance the monthly schedule with the queued job")
	}
}

func TestBackupScheduleResaveAtDueTime(t *testing.T) {
	for _, period := range []string{"daily", "hourly", "weekly", "monthly", "interval", "destination", "recipient", "reenable"} {
		t.Run(period, func(t *testing.T) {
			a, id, setTime := scheduleFixture(t)
			req := backupScheduleRequest{Time: "09:00", Timezone: "UTC"}
			switch period {
			case "hourly":
				req.Period, req.Time, req.Minute = period, "", 15
			case "weekly":
				req.Period, req.Weekdays = period, []int{1, 5}
			case "monthly":
				req.Period, req.DayOfMonth = period, 31
			case "interval":
				req.Period, req.Time, req.Interval, req.Unit = period, "", 5, "minutes"
			}
			save := func() backupSchedule {
				t.Helper()
				savePeriodSchedule(t, a, id, req)
				state, _, err := a.loadBackupSchedules(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return state.Items[0]
			}
			old := save()
			setTime(*old.NextRunAt)
			// The list endpoint expands the default period and clock. Weekday order is immaterial.
			req.Period, req.Time = backupSchedulePeriod(old), old.Time
			if period == "weekly" {
				req.Weekdays = []int{5, 1}
			}
			if p := save(); p.Generation != old.Generation || !p.NextRunAt.Equal(*old.NextRunAt) {
				t.Fatal("equivalent save consumed pending occurrence")
			}
			switch period {
			case "daily":
				req.Time = "08:00"
			case "hourly":
				req.Minute++
			case "weekly":
				req.Weekdays = []int{1, 2}
			case "monthly":
				req.DayOfMonth--
			case "interval":
				req.Interval++
			case "destination":
				vault, raw, err := a.loadBackupDestinationState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				vault.Items[0].Credentials.SecretAccessKey = "rotated-synthetic"
				if err := a.saveBackupDestinationState(t.Context(), raw, vault); err != nil {
					t.Fatal(err)
				}
			case "recipient":
				setBackupTestPassword(t, a, "synthetic rotated configuration")
			case "reenable":
				setDailySchedule(t, a, id, false)
			}
			if p := save(); p.Generation == old.Generation || !p.NextRunAt.After(a.now()) {
				t.Fatal("changed plan inherited pending occurrence")
			}
		})
	}
}

func TestBackupDailyScheduleDisableChangedConfigurationAndCAS(t *testing.T) {
	for _, scenario := range []string{"disabled", "deleted", "credentials", "recipient"} {
		t.Run(scenario, func(t *testing.T) {
			a, id, setTime := scheduleFixture(t)
			setDailySchedule(t, a, id, true)
			state, old, err := a.loadBackupSchedules(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			setTime(*state.Items[0].NextRunAt)
			if scenario == "recipient" {
				setBackupTestPassword(t, a, "synthetic rotated password")
			} else {
				vault, raw, err := a.loadBackupDestinationState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "disabled" {
					vault.Items[0].Config.Disabled = true
				}
				if scenario == "deleted" {
					vault.Items = vault.Items[1:]
				}
				if scenario == "credentials" {
					vault.Items[0].Credentials.SecretAccessKey = "rotated-synthetic"
				}
				if err := a.saveBackupDestinationState(t.Context(), raw, vault); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.runDueBackupSchedules(t.Context()); err != nil {
				t.Fatal(err)
			}
			state, _, _ = a.loadBackupSchedules(t.Context())
			if state.Items[0].Enabled || state.Items[0].LastErrorCode == "" {
				t.Fatal("changed config silently executed")
			}
			registry, _, _ := a.backupRegistry(t.Context())
			if len(registry.Pending) != 0 {
				t.Fatal("invalid scheduled work enqueued")
			}
			_, vaultRaw, _ := a.loadBackupDestinationState(t.Context())
			err = a.saveBackupSchedule(t.Context(), id, backupScheduleRequest{Revision: backupRevision(old), DestinationsRevision: backupRevision(vaultRaw), Time: "10:00", Timezone: "UTC"})
			if !errors.Is(err, errBackupConflict) {
				t.Fatal("stale schedule write accepted", err)
			}
		})
	}
}

func TestBackupDailyScheduleTimezoneDSTAndValidation(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	fall, ok := backupScheduleOccurrence(time.Date(2026, 11, 1, 12, 0, 0, 0, loc), 90, loc)
	if !ok || !fall.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) {
		t.Fatal("did not choose earliest repeated time", fall)
	}
	next, err := nextBackupSchedulePeriod(fall.Add(time.Minute), backupSchedule{Time: "01:30", Timezone: "America/New_York"})
	if err != nil || next.In(loc).Day() != 2 {
		t.Fatal("repeated hour triggered twice", next, err)
	}
	spring, ok := backupScheduleOccurrence(time.Date(2026, 3, 8, 12, 0, 0, 0, loc), 150, loc)
	if !ok || spring.In(loc).Hour() != 3 || spring.In(loc).Minute() != 0 {
		t.Fatal("missing wall time policy wrong", spring)
	}
	for _, clock := range []string{"9:00", "24:00", "01:60", "01:xx", "00:00\n"} {
		if _, _, err := parseBackupSchedule(clock, "UTC"); err == nil {
			t.Fatal("invalid time accepted")
		}
	}
	for _, zone := range []string{"", "Local", "CST", "not/a-zone", "../../zone"} {
		if _, _, err := parseBackupSchedule("09:00", zone); err == nil {
			t.Fatal("invalid zone accepted")
		}
	}
}

func TestBackupScheduleUnavailableTimezone(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			a, id, setTime := scheduleFixture(t)
			stopTestWorkers(a)
			ctx := t.Context()
			vault, vaultRaw, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			setDailySchedule(t, a, id, enabled)
			savePeriodSchedule(t, a, vault.Items[1].Config.ID, backupScheduleRequest{Time: "09:00", Timezone: "UTC"})
			state, raw, err := a.loadBackupSchedules(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// Simulate a zone alias that disappeared after a host migration.
			const missing = "Test/RetiredZone"
			state.Items[0].Timezone = missing
			if err := a.backupCAS(ctx, a.db, backupSchedulesKey, raw, state); err != nil {
				t.Fatal(err)
			}
			setTime(*state.Items[1].NextRunAt)
			for range 2 {
				err := a.runDueBackupSchedules(ctx)
				if (!enabled && err != nil) || (enabled && !errors.Is(err, errBackupInvalid)) {
					t.Errorf("scan error = %v", err)
				}
			}
			registry, _, err := a.backupRegistry(ctx)
			if err != nil || len(registry.Pending) != 1 {
				t.Errorf("pending jobs = %d, want 1, err = %v", len(registry.Pending), err)
			}
			var stored backupSchedules
			raw, err = a.backupRead(ctx, backupSchedulesKey, &stored)
			if err != nil || len(stored.Items) != 2 {
				t.Fatalf("stored schedules = %d, want 2, err = %v", len(stored.Items), err)
			}
			if jsonEncode(stored.Items[0]) != jsonEncode(state.Items[0]) || stored.Items[1].LastJobID == "" {
				t.Error("expected only the UTC schedule to advance")
			}

			client := backupLoggedInAdmin(t, a)
			var list struct {
				Revision string
				Items    []backupScheduleView
			}
			if status := client.do("GET", "/api/admin/backups/schedules", nil, &list); status != 200 || list.Revision != backupRevision(raw) || len(list.Items) != 2 || list.Items[0].Timezone != missing {
				t.Errorf("list status = %d, expected both schedules and current revision", status)
			}
			path := "/api/admin/backups/destinations/" + id + "/schedule"
			req := backupScheduleRequest{
				Revision: backupRevision(raw), DestinationsRevision: backupRevision(vaultRaw),
				ExpectedRecipient: backupTestRecipient(t, a), Enabled: enabled, Time: "09:00", Timezone: missing,
			}
			for _, endpoint := range []string{path + "/preview", path} {
				if status := client.do("POST", endpoint, req, nil); status != 400 {
					t.Fatalf("unavailable zone status = %d, want 400", status)
				}
			}
			req.Timezone = "UTC"
			if status := client.do("POST", path+"/preview", req, nil); status != 200 {
				t.Errorf("preview status = %d", status)
			}
			if status := client.do("POST", path, req, nil); status != 200 {
				t.Fatalf("save status = %d", status)
			}
			fixed, _, err := a.loadBackupSchedules(ctx)
			if err != nil || len(fixed.Items) != 2 || fixed.Items[0].Timezone != "UTC" || fixed.Items[0].Enabled != enabled ||
				jsonEncode(fixed.Items[1]) != jsonEncode(stored.Items[1]) {
				t.Fatal("failed to repair one schedule independently", err)
			}
		})
	}
}

func TestBackupDailyScheduleGuardRollsBackWholeAdmission(t *testing.T) {
	a, id, _ := scheduleFixture(t)
	_, vaultRaw, _ := a.loadBackupDestinationState(t.Context())
	_, err := a.enqueueBackupJobGuarded(t.Context(), "backup-scheduler", "synthetic-guard-reject-001", "", []string{id}, "snapshot", backupTestRecipient(t, a), []string{backupRevision(vaultRaw)}, func(dbExecutor) error { return errBackupConflict })
	if !errors.Is(err, errBackupConflict) {
		t.Fatal(err)
	}
	registry, _, _ := a.backupRegistry(t.Context())
	if len(registry.Pending) != 0 {
		t.Fatal("failed schedule CAS left queued job")
	}
	var count int
	if err := a.db.QueryRowContext(context.Background(), `SELECT count(*) FROM system_settings WHERE key LIKE 'backup.job.v1.%'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed schedule CAS left job row", err)
	}
}

func TestBackupDailyScheduleHTTPPublicViewAndStrictBody(t *testing.T) {
	a, id, _ := scheduleFixture(t)
	client := backupLoggedInAdmin(t, a)
	_, vaultRaw, _ := a.loadBackupDestinationState(t.Context())
	var response map[string]any
	payload := map[string]any{"revision": "0", "destinationsRevision": backupRevision(vaultRaw), "expectedRecipient": backupTestRecipient(t, a), "enabled": true, "time": "09:00", "timezone": "Asia/Shanghai"}
	if code := client.do("POST", "/api/admin/backups/destinations/"+id+"/schedule", payload, &response); code != http.StatusOK {
		t.Fatalf("save schedule status=%d", code)
	}
	if code := client.do("GET", "/api/admin/backups/schedules", nil, &response); code != http.StatusOK {
		t.Fatal(code)
	}
	view := jsonEncode(response)
	for _, secret := range []string{"generation", "recipient", "fingerprint", a.config().BackupSecretKey, a.config().BackupWorkspace} {
		if strings.Contains(view, secret) {
			t.Fatal("private schedule state leaked")
		}
	}
	payload["path"] = "/arbitrary/source"
	if code := client.do("POST", "/api/admin/backups/destinations/"+id+"/schedule", payload, &response); code != http.StatusBadRequest {
		t.Fatal("unknown path accepted", code)
	}
}

func TestBackupScheduleAndSnapshotCheckConfigurationAtCommit(t *testing.T) {
	for _, scenario := range []string{"schedule-destination", "schedule-password", "snapshot-password", "snapshot-same-password"} {
		t.Run(scenario, func(t *testing.T) {
			a, id, _ := scheduleFixture(t)
			stopTestWorkers(a)
			ctx := t.Context()
			vault, raw, err := a.loadBackupDestinationState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			encryption := backupTestEncryption(t, a)
			instance := cloneTestApp(a)
			// Change a dependency between preflight and the transaction, at
			// the clock read for the next occurrence or job creation time.
			instance.setNow(func() time.Time {
				instance.setNow(a.now)
				switch scenario {
				case "schedule-destination":
					vault.Items[0].Config.Disabled = true
					if err := a.saveBackupDestinationState(ctx, raw, vault); err != nil {
						t.Fatal(err)
					}
				case "snapshot-same-password":
					setBackupTestPassword(t, a, encryption.Password)
				default:
					setBackupTestPassword(t, a, "rotated test password")
				}
				return a.now()
			})
			if strings.HasPrefix(scenario, "schedule-") {
				err = instance.saveBackupSchedule(ctx, id, backupScheduleRequest{Revision: "0", DestinationsRevision: backupRevision(raw), ExpectedRecipient: encryption.Recipient, Enabled: true, Time: "09:00", Timezone: "UTC"})
			} else {
				_, err = instance.enqueueBackupSnapshot(ctx, "actor", "snapshot-config-check", []string{id}, backupRevision(raw), encryption.Recipient)
			}
			if scenario == "snapshot-same-password" {
				if err != nil {
					t.Fatal("same generation became invalid", err)
				}
				return
			}
			if !errors.Is(err, errBackupConflict) {
				t.Fatalf("stale configuration accepted, err=%v", err)
			}
			var n int
			if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM system_settings WHERE key IN (?,?) OR key LIKE ?", backupRegistryKey, backupSchedulesKey, backupJobPrefix+"%").Scan(&n); err != nil || n != 0 {
				t.Fatal("configuration conflict left a schedule or queued job", n, err)
			}
		})
	}
}

func TestBackupScheduleSummaryHTTP(t *testing.T) {
	a, id, setTime := scheduleFixture(t)
	stopTestWorkers(a)
	client := backupLoggedInAdmin(t, a)
	const path = "/api/admin/backups/schedules"
	type result struct {
		Revision string
		Items    []backupScheduleView
		Summary  *backupScheduleSummary
	}
	get := func(query string) result {
		t.Helper()
		var out result
		if code := client.do("GET", path+query, nil, &out); code != 200 || out.Items == nil {
			t.Fatalf("%s status=%d", query, code)
		}
		return out
	}
	const include = "?includeSummary=true"
	empty := get(include)
	if empty.Summary == nil || *empty.Summary != (backupScheduleSummary{AsOf: a.now().UTC()}) {
		t.Fatalf("empty summary %+v", empty.Summary)
	}
	setDailySchedule(t, a, id, true)
	state, raw, err := a.loadBackupSchedules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	plan := state.Items[0]
	due := *plan.NextRunAt
	earlier, later := due.Add(-time.Minute), due.Add(time.Minute)
	for _, item := range []struct {
		id   string
		run  *time.Time
		code string
	}{
		{"earlier", &earlier, ""},
		{"later", &later, "configuration_unavailable"},
		{"disabled", nil, "destination_changed"},
	} {
		p := plan
		p.DestinationID, p.NextRunAt, p.LastErrorCode, p.Enabled = item.id, item.run, item.code, item.run != nil
		state.Items = append(state.Items, p)
	}
	if err := a.backupCAS(t.Context(), a.db, backupSchedulesKey, raw, state); err != nil {
		t.Fatal(err)
	}
	legacy := get("")
	if legacy.Summary != nil || get("?includeSummary=false").Summary != nil {
		t.Fatal("unexpected summary")
	}
	before := get(include)
	if s := before.Summary; s == nil || s.DueCount != 0 || s.OldestDueAt != nil || s.NextRunAt == nil || !s.NextRunAt.Equal(earlier) {
		t.Fatalf("before %+v", s)
	}
	setTime(due)
	page := get(include)
	if page.Revision != legacy.Revision || jsonEncode(page.Items) != jsonEncode(legacy.Items) {
		t.Fatal("summary changed the schedule list")
	}
	if s := page.Summary; s == nil || !s.AsOf.Equal(due) || s.EnabledCount != 3 || s.DisabledCount != 1 || s.ErrorCount != 2 || s.DueCount != 2 || s.OldestDueAt == nil || !s.OldestDueAt.Equal(earlier) || s.NextRunAt == nil || !s.NextRunAt.Equal(later) {
		t.Fatalf("at due time %+v", s)
	}
	setTime(later)
	if s := get(include).Summary; s == nil || s.DueCount != 3 || s.NextRunAt != nil {
		t.Fatalf("all due %+v", s)
	}
	for _, query := range []string{"?includeSummary=", "?includeSummary=1", include + "&includeSummary=true", "?includeSummary=%zz"} {
		if code := client.do("GET", path+query, nil, nil); code != 400 {
			t.Fatal(query, code)
		}
	}
}
