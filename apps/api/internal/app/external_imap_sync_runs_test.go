package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTrimExternalIMAPError(t *testing.T) {
	const prefix = "远程目录读取失败："
	for _, tc := range []struct{ name, input, want string }{
		{"whitespace", " \n\t\u3000", ""},
		{"short", " \t" + prefix + "\n", prefix},
		{"exact length", strings.Repeat("a", 497) + "错", strings.Repeat("a", 497) + "错"},
		{"complete at boundary", strings.Repeat("a", 497) + "错误", strings.Repeat("a", 497) + "错"},
		{"partial at boundary", strings.Repeat("a", 498) + "错误", strings.Repeat("a", 498)},
		{"partial four byte rune", strings.Repeat("a", 497) + "📬", strings.Repeat("a", 497)},
		{"invalid input", "远程\xff返回\x00错误", "远程返回错误"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := trimExternalIMAPError(tc.input); got != tc.want || len(got) > 500 || !utf8.ValidString(got) {
				t.Errorf("trimExternalIMAPError length=%d valid UTF-8=%t, want length=%d and valid text", len(got), utf8.ValidString(got), len(tc.want))
			}
		})
	}
}

func TestExternalIMAPSyncPersistsLongErrorPostgres(t *testing.T) {
	a := labelFixture(t, databaseDriverPostgres)
	a.log = slog.Default()
	input := errors.New(strings.Repeat("无法读取目录", 30))
	want := input.Error()[:498]
	for i, scope := range []string{"account", "folder"} {
		t.Run(scope, func(t *testing.T) {
			started := time.Date(2026, 12, 30, 0, i, 0, 0, time.UTC)
			finished := started.Add(time.Second)
			a.setNow(func() time.Time { return started })
			account := insertExternalIMAPPendingTestAccount(t, a, "ximap_"+scope, "u", "a")
			a.externalIMAP = &externalIMAPWorkerTestFactory{client: &externalIMAPWorkerTestClient{
				listFolders: func(context.Context) ([]externalIMAPRemoteFolder, error) {
					a.setNow(func() time.Time { return finished })
					return nil, input
				},
			}}
			ctx := t.Context()
			var run ExternalIMAPSyncRun
			var err error
			if scope == "folder" {
				run, err = a.syncExternalIMAPAccountFolder(ctx, account.ID, "INBOX")
			} else {
				run, err = a.syncExternalIMAPAccount(ctx, account.ID)
			}
			if !errors.Is(err, input) || run.ID == "" {
				t.Fatalf("sync returned run ID %q and error %v, want original IMAP failure", run.ID, err)
			}
			if run.Error != want {
				t.Errorf("returned error summary length=%d valid UTF-8=%t, want %d and valid text", len(run.Error), utf8.ValidString(run.Error), len(want))
			}
			stored, _, err := scanExternalIMAPSyncRun(a.db.QueryRowContext(ctx,
				"SELECT id,account_id,folder,status,imported,skipped,failed,error,started_at,finished_at FROM external_imap_sync_runs WHERE id=?", run.ID))
			if err != nil {
				t.Fatal(err)
			}
			if stored.Status != "failed" || stored.FinishedAt == nil || !stored.FinishedAt.Equal(finished) || stored.Error != want {
				t.Errorf("stored sync status=%q finishedAt=%v error length=%d, want failed at %s with length %d", stored.Status, stored.FinishedAt, len(stored.Error), finished, len(want))
			}
			got, err := a.externalIMAPAccountByID(ctx, account.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.LastStatus != "error" || got.LastSyncAt == nil || !got.LastSyncAt.Equal(finished) || got.LastError != want {
				t.Errorf("stored account status=%q lastSyncAt=%v error length=%d, want error at %s with length %d", got.LastStatus, got.LastSyncAt, len(got.LastError), finished, len(want))
			}
		})
	}
}

func TestExternalIMAPSyncRunsHistory(t *testing.T) {
	a := newTelegramTestApp(t)
	a.updateConfig(func(c *Config) { c.ExternalIMAPEnabled = true })
	server, admin := loginTelegramTestAdmin(t, a)
	defer server.Close()
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_history", mb.UserID, mb.ID)
	other := insertExternalIMAPPendingTestAccount(t, a, "ximap_other", mb.UserID, mb.ID)
	base := "/api/me/external-imap-accounts/" + account.ID + "/runs"
	now := a.now().UTC().Truncate(24 * time.Hour)
	insert := func(accountID, id, folder, status string, delta time.Duration) {
		t.Helper()
		if _, err := a.db.Exec("INSERT INTO external_imap_sync_runs(id,account_id,folder,status,started_at) VALUES(?,?,?,?,?)", id, accountID, folder, status, now.Add(delta).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ {
		insert(account.ID, fmt.Sprintf("run-%02d", i), "", "ok", -time.Minute)
	}
	insert(other.ID, "other", "Work", "failed", time.Minute)
	insert(account.ID, "whole", "Work", "failed", 0)
	insert(account.ID, "short", "Work", "failed", 100*time.Millisecond)
	insert(account.ID, "long-a", "Work", "failed", 120*time.Millisecond)
	insert(account.ID, "long-b", "Work", "failed", 120*time.Millisecond)
	insert(account.ID, "case", "work", "failed", time.Second)
	insert(account.ID, "partial", "Work", "partial", 2*time.Second)
	if err := a.migrateExternalIMAP(t.Context()); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	type page struct {
		Items      []ExternalIMAPSyncRun
		Limit      int
		HasMore    bool
		NextCursor string
	}
	get := func(query string) page {
		t.Helper()
		var result page
		if code := admin.do("GET", base+query, nil, &result); code != http.StatusOK || result.HasMore != (result.NextCursor != "") {
			t.Fatalf("query=%s code=%d page=%+v", query, code, result)
		}
		for _, item := range result.Items {
			if item.AccountID != account.ID {
				t.Fatalf("unexpected account: %+v", item)
			}
		}
		return result
	}
	first := get("")
	if first.Limit != 20 || len(first.Items) != 20 || !first.HasMore || first.Items[0].ID != "partial" {
		t.Fatalf("default page=%+v", first)
	}
	if rest := get("?cursor=" + first.NextCursor); len(rest.Items) != 6 || rest.HasMore || rest.Items[0].ID != "run-05" || rest.Items[5].ID != "run-00" {
		t.Fatalf("tied timestamp page=%+v", rest)
	}
	if _, err := a.db.Exec("UPDATE external_imap_sync_runs SET imported=2 WHERE id IN ('run-00','partial','case','short','other')"); err != nil {
		t.Fatal(err)
	}
	if page := get("?scope=account&hasImports=true"); len(page.Items) != 1 || page.Items[0].ID != "run-00" || page.HasMore {
		t.Fatalf("account imports=%+v", page)
	}
	if page := get("?scope=folder&hasImports=false"); len(page.Items) != 3 || page.Items[0].ID != "long-b" || page.Items[2].ID != "whole" || page.HasMore {
		t.Fatalf("empty folder runs=%+v", page)
	}
	const imports = "?scope=folder&hasImports=true&folder=Work&limit=1"
	importPage := get(imports)
	if len(importPage.Items) != 1 || importPage.Items[0].ID != "partial" || !importPage.HasMore {
		t.Fatalf("partial imports=%+v", importPage)
	}
	if page := get(imports + "&cursor=" + importPage.NextCursor); len(page.Items) != 1 || page.Items[0].ID != "short" || page.HasMore {
		t.Fatalf("remaining imports=%+v", page)
	}
	if page := get("?scope=all&status=failed&hasImports=true"); len(page.Items) != 2 || page.Items[0].ID != "case" || page.Items[1].ID != "short" {
		t.Fatalf("failed runs with imports=%+v", page)
	}
	date := now.Format(time.DateOnly)
	window := "?startedFrom=" + date + "&startedBefore=" + date + "T08:00:00.120000000%2B08:00&status=failed&folder=Work&limit=1"
	within := get(window)
	if len(within.Items) != 1 || within.Items[0].ID != "short" || !within.HasMore {
		t.Fatalf("first page within start window=%+v", within)
	}
	if tail := get(window + "&cursor=" + within.NextCursor); len(tail.Items) != 1 || tail.Items[0].ID != "whole" || tail.HasMore {
		t.Fatalf("whole second at inclusive start=%+v", tail)
	}
	if adjacent := get("?startedFrom=" + date + "T00:00:00.120Z&startedBefore=" + date + "T00:00:00.120000001Z"); len(adjacent.Items) != 2 || adjacent.Items[0].ID != "long-b" || adjacent.Items[1].ID != "long-a" || adjacent.HasMore {
		t.Fatalf("adjacent nanosecond window=%+v", adjacent)
	}
	if earlier := get("?startedBefore=" + date); len(earlier.Items) != 20 || earlier.HasMore {
		t.Fatalf("before midnight=%+v", earlier)
	}
	if later := get("?startedFrom=" + date); len(later.Items) != 6 || later.HasMore {
		t.Fatalf("from midnight=%+v", later)
	}
	const filter = "?folder=Work&status=failed&limit=1"
	hit := get(filter)
	if len(hit.Items) != 1 || hit.Items[0].ID != "long-b" || !hit.HasMore {
		t.Fatalf("first match=%+v", hit)
	}
	insert(account.ID, "new", "Work", "failed", time.Minute)
	if _, err := a.db.Exec("DELETE FROM external_imap_sync_runs WHERE id='long-b'"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"long-a", "short", "whole"} {
		hit = get(filter + "&cursor=" + hit.NextCursor)
		if len(hit.Items) != 1 || hit.Items[0].ID != id || hit.HasMore != (id != "whole") {
			t.Fatalf("expected %s got %+v", id, hit)
		}
	}
	if empty := get("?status=running"); empty.Items == nil || len(empty.Items) != 0 || empty.HasMore {
		t.Fatalf("empty page=%+v", empty)
	}
	for _, bad := range []string{
		"startedFrom=bad", "startedBefore=2026-02-30", "startedFrom=2026-01-02&startedBefore=2026-01-01",
		"startedFrom=2026-01-02&startedBefore=2026-01-02T08:00:00%2B08:00",
		"startedBefore=9999-12-31T23:00:00-02:00",
		"scope=unknown", "scope=account&folder=Work", "hasImports=yes", "limit=0", "limit=101", "limit=x", "status=unknown", "cursor=bad", "cursor=" + encodeOpenAPIListCursor("invalidZ", "run")} {
		if code := admin.do("GET", base+"?"+bad, nil, nil); code != http.StatusBadRequest {
			t.Fatalf("%s code=%d", bad, code)
		}
	}
}

func TestExternalIMAPSyncRunsDuration(t *testing.T) {
	a := newTelegramTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.ExternalIMAPEnabled = true })
	server, admin := loginTelegramTestAdmin(t, a)
	defer server.Close()
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_duration", mb.UserID, mb.ID)
	start := a.now().UTC().Truncate(time.Second)
	stamp := func(delta time.Duration) string { return start.Add(delta).Format(time.RFC3339Nano) }
	for _, row := range []struct{ id, status, started, finished string }{
		{"active", "running", stamp(0), ""},
		{"done", "partial", stamp(0), stamp(1234*time.Millisecond + 999*time.Microsecond)},
		{"fast", "ok", stamp(0), stamp(time.Microsecond)},
		{"skew", "failed", stamp(0), stamp(-time.Second)},
		{"missing", "failed", stamp(0), ""},
		{"bad-start", "ok", "invalid", stamp(time.Second)},
		{"bad-end", "ok", stamp(0), "invalid"},
	} {
		if _, err := a.db.Exec("INSERT INTO external_imap_sync_runs(id,account_id,status,started_at,finished_at) VALUES(?,?,?,?,?)", row.id, account.ID, row.status, row.started, row.finished); err != nil {
			t.Fatal(err)
		}
	}
	for _, elapsed := range []time.Duration{2 * time.Second, 3500 * time.Millisecond} {
		a.setNow(func() time.Time { return start.Add(elapsed) })
		var page struct {
			Items []struct {
				ID         string
				DurationMs *int64 `json:"durationMs"`
			}
		}
		if code := admin.do("GET", "/api/me/external-imap-accounts/"+account.ID+"/runs", nil, &page); code != http.StatusOK || len(page.Items) != 7 {
			t.Fatalf("code=%d page=%+v", code, page)
		}
		expected := map[string]int64{"active": elapsed.Milliseconds(), "done": 1234, "fast": 0, "skew": 0}
		for _, item := range page.Items {
			ms, known := expected[item.ID]
			if known != (item.DurationMs != nil) || (known && *item.DurationMs != ms) {
				t.Fatalf("duration for %s at %v: got %v want %d (known=%t)", item.ID, elapsed, item.DurationMs, ms, known)
			}
		}
	}
}
