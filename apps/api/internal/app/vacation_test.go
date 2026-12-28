package app

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const vacationPath = "/api/me/vacation"

func vacationFixture(t *testing.T) (*App, *httptest.Server, *testClient) {
	t.Helper()
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	t.Cleanup(ts.Close)
	return a, ts, loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
}

func TestVacationSettingsAPI(t *testing.T) {
	a, ts, admin := vacationFixture(t)
	guest := &testClient{t: t, server: ts}
	group := createPermissionGroupAsAdmin(t, admin, "read only vacation", []string{PermissionMailRules, PermissionMailRead, PermissionMailAccess})
	createUserWithGroups(t, admin, "limited@blue-mail.local", []string{group})
	limited := loginAs(t, ts, "limited@blue-mail.local", "Password123!")
	for _, method := range []string{"GET", "POST"} {
		if code := guest.do(method, vacationPath, nil, nil); code != 401 {
			t.Fatalf("guest %s=%d", method, code)
		}
		if code := limited.do(method, vacationPath, nil, nil); code != 403 {
			t.Fatalf("missing send permission %s=%d", method, code)
		}
	}
	var got struct {
		vacationSettings
		Active bool `json:"active"`
	}
	if code := admin.do("GET", vacationPath, nil, &got); code != 200 || got.Enabled || got.Active {
		t.Fatalf("defaults %d %+v", code, got)
	}
	start := a.now().UTC().Truncate(time.Second).Add(time.Hour)
	end := start.Add(2 * time.Hour)
	payload := map[string]any{
		"enabled": true, "subject": "休假中 {{subject}}", "body": "您好！\n稍后回复。",
		"startAt": start.In(time.FixedZone("CST", 8*3600)).Format(time.RFC3339),
		"endAt":   end.Format(time.RFC3339),
	}
	if code := admin.do("POST", vacationPath, payload, &got); code != 200 || !got.Enabled || got.Active ||
		got.Subject != payload["subject"] || got.Body != payload["body"] || got.StartAt != start.Format(time.RFC3339) || got.EndAt != payload["endAt"] {
		t.Fatalf("save %d %+v", code, got)
	}
	saved := got.vacationSettings
	for range 2 {
		if err := a.migrateVacation(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		now    time.Time
		active bool
	}{
		{start.Add(-time.Nanosecond), false}, {start, true}, {end.Add(-time.Nanosecond), true}, {end, false},
	} {
		a.setNow(func() time.Time { return tc.now })
		if code := admin.do("GET", vacationPath, nil, &got); code != 200 || got.Active != tc.active || got.vacationSettings != saved {
			t.Fatalf("at %s: %d %+v", tc.now, code, got)
		}
	}
	if code := admin.do("POST", vacationPath, map[string]bool{"enabled": false}, &got); code != 200 || got.Enabled || got.Body != saved.Body || got.EndAt != saved.EndAt {
		t.Fatalf("toggle off %d %+v", code, got)
	}
	if code := admin.do("POST", vacationPath, map[string]any{"enabled": true, "endAt": ""}, &got); code != 200 || !got.Active || got.EndAt != "" || got.Subject != saved.Subject {
		t.Fatalf("clear end %d %+v", code, got)
	}
}

func TestVacationRejectsInvalidSettings(t *testing.T) {
	_, _, admin := vacationFixture(t)
	for _, invalid := range []map[string]any{
		{}, {"enabled": nil}, {"enabled": true}, {"enabled": true, "body": "  ", "subject": "away"},
		{"enabled": true, "body": "away", "subject": " "}, {"enabled": false, "userId": "someone"},
		{"enabled": false, "startAt": "2026-02-30T10:00:00Z"}, {"enabled": false, "endAt": "2027-01-01"},
		{"enabled": false, "startAt": "2027-01-02T00:00:00Z", "endAt": "2027-01-02T01:00:00+01:00"},
		{"enabled": false, "startAt": "2027-01-02T00:00:00Z", "endAt": "2027-01-01T00:00:00Z"},
		{"enabled": false, "subject": "Hi\r\nBcc: secret@example.org"},
		{"enabled": false, "body": "bad\x00body"}, {"enabled": false, "subject": strings.Repeat("假", 201)},
		{"enabled": false, "body": strings.Repeat("好", 10001)},
	} {
		if code := admin.do("POST", vacationPath, invalid, nil); code != 400 {
			t.Errorf("fields %v: %d", len(invalid), code)
		}
	}
	var got vacationSettings
	if code := admin.do("GET", vacationPath, nil, &got); code != 200 || got != (vacationSettings{}) {
		t.Fatalf("invalid request changed settings %d %+v", code, got)
	}
}
