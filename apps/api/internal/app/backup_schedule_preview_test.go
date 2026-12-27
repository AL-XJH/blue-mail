package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBackupSchedulePreviewCalendarAndRevision(t *testing.T) {
	a, id, setTime := scheduleFixture(t)
	setTime(time.Date(2026, 3, 7, 12, 0, 0, 0, time.UTC))
	client := backupLoggedInAdmin(t, a)
	_, vault, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/admin/backups/destinations/" + id + "/schedule"
	req := backupScheduleRequest{Revision: "0", DestinationsRevision: backupRevision(vault), ExpectedRecipient: backupTestRecipient(t, a), Enabled: true, Timezone: "America/New_York", Time: "02:30"}
	var raw json.RawMessage
	if status := client.do("POST", path+"/preview", req, &raw); status != 200 {
		t.Fatal(status, string(raw))
	}
	for _, secret := range []string{"anchorAt", "generation", "fingerprint", req.ExpectedRecipient} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("private schedule data in preview")
		}
	}
	var out struct {
		Period, Timezone string
		Enabled          bool
		Items            []struct {
			RunAt     time.Time
			LocalTime string
		}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Period != "daily" || !out.Enabled || out.Timezone != req.Timezone || len(out.Items) != 5 || out.Items[0].LocalTime != "2026-03-08T03:00:00-04:00" || out.Items[1].LocalTime != "2026-03-09T02:30:00-04:00" {
		t.Fatalf("unexpected DST preview %+v", out)
	}
	state, stored, err := a.loadBackupSchedules(t.Context())
	if err != nil || stored != "" || len(state.Items) != 0 {
		t.Fatal("preview wrote a schedule", err)
	}
	if status := client.do("POST", path, req, nil); status != 200 {
		t.Fatal(status)
	}
	state, _, err = a.loadBackupSchedules(t.Context())
	if err != nil || len(state.Items) != 1 || state.Items[0].NextRunAt == nil || !state.Items[0].NextRunAt.Equal(out.Items[0].RunAt) {
		t.Fatal("preview differed from save", err)
	}
	if status := client.do("POST", path+"/preview", req, nil); status != 409 {
		t.Fatal("stale preview", status)
	}
	if status := client.do("POST", path+"/preview", map[string]string{"anchorAt": "2026-01-01T00:00:00Z"}, nil); status != 400 {
		t.Fatal("accepted private anchor", status)
	}
}

func TestBackupSchedulePreviewKeepsIntervalPhase(t *testing.T) {
	a, id, setTime := scheduleFixture(t)
	client := backupLoggedInAdmin(t, a)
	start := a.now()
	req := backupScheduleRequest{Period: "interval", Interval: 5, Unit: "minutes", Timezone: "UTC"}
	savePeriodSchedule(t, a, id, req)
	_, before, err := a.loadBackupSchedules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, vault, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	req.Revision, req.DestinationsRevision, req.ExpectedRecipient, req.Enabled = backupRevision(before), backupRevision(vault), backupTestRecipient(t, a), true
	req.Timezone = "Asia/Shanghai"
	setTime(start.Add(2 * time.Minute))
	var out struct{ Items []struct{ RunAt time.Time } }
	path := "/api/admin/backups/destinations/" + id + "/schedule/preview"
	if status := client.do("POST", path, req, &out); status != 200 || len(out.Items) != 5 {
		t.Fatal(status, out)
	}
	for i, item := range out.Items {
		if !item.RunAt.Equal(start.Add(time.Duration(i+1) * 5 * time.Minute)) {
			t.Fatal("interval phase changed", item)
		}
	}
	req.Interval = 4
	if status := client.do("POST", path, req, nil); status != 400 {
		t.Fatal("invalid interval", status)
	}
	_, after, err := a.loadBackupSchedules(t.Context())
	if err != nil || before != after {
		t.Fatal("preview modified schedule", err)
	}
	registry, _, err := a.backupRegistry(t.Context())
	if err != nil || len(registry.Pending) != 0 {
		t.Fatal("preview enqueued work", err)
	}
}
