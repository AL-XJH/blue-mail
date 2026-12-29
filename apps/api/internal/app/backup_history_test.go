package app

import (
	"encoding/base64"
	"fmt"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/storage"
)

func TestBackupHistoryDestinationReceipts(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	first, second := records[0].Config.ID, records[1].Config.ID
	stamp := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	for i := range 16 {
		job := backupJob{Version: 1, ID: fmt.Sprintf("bkj_%032x", i), Artifact: entry, CreatedAt: stamp, Status: "partial", Targets: []backupTarget{{ID: first}, {ID: second}}, Results: []storage.Result{
			{DestinationID: first, State: "succeeded", CompletedAt: &stamp, ObjectKey: "archive.age", RecoveryIndexState: "failed"},
			{DestinationID: second, State: "failed"},
		}}
		switch i {
		case 11, 12, 13:
			job.Pruned = map[string]backupPruned{first: {State: []string{"pending", "deleted", "missing"}[i-11]}}
		case 14:
			job.Results[0].CompletedAt = nil
		case 15:
			job.Kind = "restore"
			job.Phase = "completed"
			job.Status = "succeeded"
			job.Targets = job.Targets[:1]
			job.Results = job.Results[:1]
			job.Restore = &backupRestoreState{SourceJobID: "bkj_" + strings.Repeat("a", 32), DestinationID: first}
		}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/admin/backups/jobs?"
	get := func(q string, count, total int) string {
		t.Helper()
		var out struct {
			Items      []backupJobView
			Total      int
			NextCursor string
		}
		if status := client.do("GET", path+q, nil, &out); status != 200 || len(out.Items) != count || out.Total != total {
			t.Fatalf("%s status=%d count=%d total=%d", q, status, len(out.Items), out.Total)
		}
		return out.NextCursor
	}
	q := "copyState=retained&indexState=failed&destinationId=" + first
	cursor := get(q, 10, 11)
	if cursor == "" || get("indexState=failed&copyState=retained&destinationId="+first+"&cursor="+cursor, 1, 11) != "" {
		t.Fatal("bad cursor")
	}
	get("copyState=failed&indexState=failed", 0, 0)
	get("copyState=failed&destinationId="+first, 0, 0)
	get("copyState=retained&destinationId="+second, 0, 0)
	get("copyState=failed&destinationId="+second, 10, 15)
	for _, state := range []string{"pending", "deleted", "missing"} {
		get("copyState="+state, 1, 1)
	}
	for _, bad := range []string{"cursor=" + cursor, "copyState=failed&cursor=" + cursor, q + "&cursor=" + cursor + "&cursor=" + cursor, "kind=upload&kind=restore", "indexState=pending", "copyState=wrong", "copyState=failed&copyState=failed"} {
		if status := client.do("GET", path+bad, nil, nil); status != 400 {
			t.Fatal(bad, status)
		}
	}
	legacy := base64.RawURLEncoding.EncodeToString([]byte(jsonEncode(map[string]string{"time": stamp.Format(backupSQLTime), "key": backupJobPrefix + fmt.Sprintf("bkj_%032x", 1)})))
	get("cursor="+legacy, 1, 16)
}

func seedBackupSettings(tb testing.TB, a *App, n int) {
	tb.Helper()
	a.updateConfig(func(c *Config) { c.BackupSecretKey = base64.StdEncoding.EncodeToString(make([]byte, 32)) })
	tx, err := a.db.Begin()
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	for i := range n {
		stamp := a.now().UTC()
		job := backupJob{
			Version: 1, ID: fmt.Sprintf("bkj_%032x", i),
			Artifact:  catalog.Entry{ID: fmt.Sprintf("bac_%032x", i)},
			CreatedAt: stamp, Status: "succeeded", Targets: []backupTarget{{ID: "dest"}},
			Results: []storage.Result{{DestinationID: "dest", State: "succeeded", CompletedAt: &stamp, ObjectKey: fmt.Sprintf("backup-%d.age", i)}},
		}
		if err := a.backupCAS(tb.Context(), tx, backupJobPrefix+job.ID, "", job); err != nil {
			tb.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkBackupHistorySettings(b *testing.B) {
	a, counts := countedAdminApp(b)
	seedBackupSettings(b, a, 25)
	if _, err := a.db.Exec("WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<30000) INSERT INTO system_settings(key,value,updated_at) SELECT 'userPreference:'||i||':setting','1','' FROM seq"); err != nil {
		b.Fatal(err)
	}
	req := benchHandlerReq(b, benchUser(b, a), "/api/admin/backups/jobs")
	b.Run("list", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			w := httptest.NewRecorder()
			a.handleListBackupUploads(w, req)
			if w.Code != 200 {
				b.Fatal(w.Body.String())
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
	b.Run("retention", func(b *testing.B) {
		*counts = adminSQLCounts{}
		for b.Loop() {
			items, err := a.backupRetentionCandidates(b.Context(), backupJob{}, backupTarget{ID: "dest"})
			if err != nil || len(items) != 25 {
				b.Fatal(len(items), err)
			}
		}
		b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
	})
}

func TestBackupRetentionIndexedHistoryPages(t *testing.T) {
	a, counts := countedAdminApp(t)
	seedBackupSettings(t, a, 201)
	if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES('backup.job.v10.other','bad',''),('backup.transfer.v1.other','bad','')"); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	items, err := a.backupRetentionCandidates(t.Context(), backupJob{}, backupTarget{ID: "dest"})
	if err != nil || len(items) != 201 || counts.reads != 3 {
		t.Fatalf("items=%d reads=%d err=%v", len(items), counts.reads, err)
	}
	// An unreadable case variant previously matched LIKE and must still block pruning.
	if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES('Backup.job.v1.bad','bad','')"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.backupRetentionCandidates(t.Context(), backupJob{}, backupTarget{ID: "dest"}); err == nil {
		t.Fatal("accepted incomplete history")
	}
}

func TestBackupHistoryReadinessAndDiscoveryEntry(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	dest := records[0].Config.ID
	source := "bkj_" + strings.Repeat("f", 32)
	receipt := "bdi_" + strings.Repeat("b", 64)
	other := "bdi_" + strings.Repeat("c", 64)
	for i := range 16 {
		job := backupJob{ID: fmt.Sprintf("bkj_%032x", i), Version: 1, Kind: "restore", Status: "succeeded", Phase: "completed", CreatedAt: a.now(), Artifact: entry, Targets: []backupTarget{{ID: dest}}, Restore: &backupRestoreState{SourceJobID: source, DestinationID: dest, Ready: true, DiscoveryEntryID: receipt, Root: "private-workspace", ObjectKey: "private-object"}}
		switch i {
		case 11:
			job.Restore.DiscoveryEntryID = other
		case 12:
			job.Status = "running"
			job.Phase = "decrypting"
		case 13:
			job.CancelRequested = true
		case 14:
			job.Kind = "upload"
			job.Restore = nil
		case 15:
			job.Kind = "discover"
			job.Restore = nil
			job.Artifact = catalog.Entry{}
			job.Discovery = &backupDiscoveryState{Ready: true}
			job.CancelRequested = true
		}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/admin/backups/jobs?"
	get := func(query string, total, count int) string {
		t.Helper()
		var page struct {
			Items      []backupJobView
			NextCursor string
			Total      int
		}
		if status := client.do("GET", path+query, nil, &page); status != 200 || page.Total != total || len(page.Items) != count {
			t.Fatal(query, status, page.Total, len(page.Items))
		}
		for _, item := range page.Items {
			if item.Restore != nil && item.Restore.Ready != strings.Contains(query, "ready=true") || item.Discovery != nil && item.Discovery.Ready {
				t.Fatal("readiness mismatch")
			}
		}
		return page.NextCursor
	}
	q := "ready=true&discoveryEntryId=" + receipt
	cursor := get(q, 11, 10)
	if cursor == "" || get(q+"&cursor="+cursor, 11, 1) != "" {
		t.Fatal("cursor")
	}
	get("ready=false", 3, 3)
	get("ready=false&kind=restore", 2, 2)
	get("ready=true&discoveryEntryId="+other, 1, 1)
	for _, bad := range []string{"ready=yes", "ready=true&ready=false", "discoveryEntryId=invalid", q + "&discoveryEntryId=" + receipt, "ready=false&discoveryEntryId=" + receipt + "&cursor=" + cursor, "ready=true&discoveryEntryId=" + other + "&cursor=" + cursor} {
		if status := client.do("GET", path+bad, nil, nil); status != 400 {
			t.Fatal(bad, status)
		}
	}
	req := httptest.NewRequest("GET", path+q, nil)
	req.AddCookie(client.cookie)
	w := httptest.NewRecorder()
	a.Router().ServeHTTP(w, req)
	if w.Code != 200 || strings.Contains(w.Body.String(), "private-") || !strings.Contains(w.Body.String(), receipt) {
		t.Fatal("unsafe or incomplete history")
	}
}

func TestBackupHistoryStatusCounts(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	first, second := records[0].Config.ID, records[1].Config.ID
	for i := range 14 {
		job := backupJob{Version: 1, ID: fmt.Sprintf("bkj_%032x", i), Artifact: entry, CreatedAt: a.now(), Status: "succeeded", Targets: []backupTarget{{ID: first}}}
		switch i {
		case 11:
			job.Status = "failed"
		case 12:
			job.Targets[0].ID = second
		case 13:
			job.Version = 0
		}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec("INSERT INTO system_settings("+keyColumnSQL(a.config().DBDriver)+",value,updated_at) VALUES(?,?,?)", backupJobPrefix+"bkj_"+strings.Repeat("f", 32), "bad", a.now().UTC().Format(backupSQLTime)); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"queued": 0, "running": 0, "succeeded": 11, "partial": 0, "failed": 1, "interrupted": 0, "cancelled": 0}
	get := func(q string, size, total int) string {
		t.Helper()
		var page struct {
			Items               []backupJobView
			NextCursor          string
			Total, SkippedCount int
			StatusCounts        map[string]int
		}
		if code := client.do("GET", "/api/admin/backups/jobs?destinationId="+first+"&"+q, nil, &page); code != 200 || page.Total != total || len(page.Items) != size || page.SkippedCount != 2 || !maps.Equal(page.StatusCounts, want) {
			t.Fatalf("%s code=%d total=%d size=%d skipped=%d counts=%v", q, code, page.Total, len(page.Items), page.SkippedCount, page.StatusCounts)
		}
		return page.NextCursor
	}
	cursor := get("status=succeeded", 10, 11)
	if cursor == "" || get("status=succeeded&cursor="+cursor, 1, 11) != "" {
		t.Fatal("unexpected cursor")
	}
	get("status=running", 0, 0)
	get("kind=upload", 10, 12)
	want["succeeded"], want["failed"] = 0, 0
	get("kind=restore", 0, 0)
}

func TestBackupHistoryRetentionFilter(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, records, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	first, second := records[0].Config.ID, records[1].Config.ID
	stamp := a.now()
	for i := range 12 {
		job := backupJob{
			Version: 1, ID: fmt.Sprintf("bkj_%032x", i), Artifact: entry, CreatedAt: stamp, Status: "succeeded",
			Targets: []backupTarget{{ID: first}, {ID: second}},
			Results: []storage.Result{
				{DestinationID: first, State: "succeeded", CompletedAt: &stamp, ObjectKey: "a.age"},
				{DestinationID: second, State: "succeeded", CompletedAt: &stamp, ObjectKey: "b.age", RecoveryIndexState: "succeeded"},
			},
			Pruned: map[string]backupPruned{first: {State: "deleted"}},
		}
		if i < 11 {
			job.Retention = []backupRetentionResult{{DestinationID: first, Deleted: 1, ErrorCode: "retention_timeout"}, {DestinationID: second}}
		}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/admin/backups/jobs?"
	get := func(q string, count, total int) string {
		t.Helper()
		var page struct {
			Items        []backupJobView
			Total        int
			StatusCounts map[string]int
			NextCursor   string
		}
		if code := client.do("GET", path+q, nil, &page); code != 200 || len(page.Items) != count || page.Total != total || page.StatusCounts["succeeded"] != total {
			t.Fatalf("%s code=%d count=%d total=%d counts=%v", q, code, len(page.Items), page.Total, page.StatusCounts)
		}
		return page.NextCursor
	}
	const warning = "retentionState=warning"
	cursor := get(warning, 10, 11)
	if cursor == "" || get(warning+"&cursor="+cursor, 1, 11) != "" {
		t.Fatal("unexpected cursor")
	}
	get(warning+"&destinationId="+first+"&copyState=deleted&status=succeeded", 10, 11)
	get(warning+"&destinationId="+second, 0, 0)
	get(warning+"&copyState=retained", 0, 0)
	get(warning+"&indexState=succeeded", 0, 0)
	get("retentionState=succeeded&copyState=retained&indexState=succeeded", 10, 11)
	plain := get("", 10, 12)
	for _, q := range []string{"retentionState=invalid", warning + "&" + warning, "cursor=" + cursor, "retentionState=succeeded&cursor=" + cursor, warning + "&cursor=" + plain} {
		if code := client.do("GET", path+q, nil, nil); code != 400 {
			t.Fatal(q, code)
		}
	}
}

func TestBackupHistoryByteRange(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	entry, _, _ := backupJobFixture(t, a)
	client := backupLoggedInAdmin(t, a)
	for i := range 14 {
		entry.Bytes = int64(i)
		job := backupJob{Version: 1, ID: fmt.Sprintf("bkj_%032x", i), Artifact: entry, CreatedAt: a.now(), Status: "succeeded"}
		if i == 1 || i == 12 {
			job.Status = "failed"
		}
		if err := a.backupCAS(t.Context(), a.db, backupJobPrefix+job.ID, "", job); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/admin/backups/jobs?"
	get := func(q string, total, failed, count int) string {
		t.Helper()
		var page struct {
			Items        []backupJobView
			Total        int
			StatusCounts map[string]int
			NextCursor   string
		}
		if code := client.do("GET", path+q, nil, &page); code != 200 || page.Total != total || page.StatusCounts["failed"] != failed || len(page.Items) != count {
			t.Fatalf("%s code=%d total=%d counts=%v len=%d", q, code, page.Total, page.StatusCounts, len(page.Items))
		}
		return page.NextCursor
	}
	get("", 14, 2, 10)
	get("minBytes=0", 13, 2, 10)
	get("maxBytes=0", 0, 0, 0)
	get("minBytes=12&maxBytes=12", 1, 1, 1)
	get("minBytes=2&maxBytes=12&status=succeeded", 10, 1, 10)
	cursor := get("minBytes=2&maxBytes=12", 11, 1, 10)
	if cursor == "" || get("maxBytes=012&minBytes=2&cursor="+cursor, 11, 1, 1) != "" {
		t.Fatal("size pagination")
	}
	for _, bad := range []string{"minBytes=3&maxBytes=12&cursor=" + cursor, "minBytes=2&cursor=" + cursor, "minBytes=1&minBytes=1", "maxBytes=0&maxBytes=1", "minBytes=", "minBytes=-1", "maxBytes=1.1", "maxBytes=9223372036854775808", "minBytes=3&maxBytes=2"} {
		if code := client.do("GET", path+bad, nil, nil); code != 400 {
			t.Fatal(bad, code)
		}
	}
}

func TestBackupRowDecoderAcrossRows(t *testing.T) {
	a, _ := countedAdminApp(t)
	a.updateConfig(func(c *Config) { c.BackupSecretKey = backupTestKey })
	var decoder backupRowDecoder
	const key = "synthetic.row"
	var saved string
	for i, size := range []int{12000, 1, 24000, 0} {
		want := strings.Repeat("x", size)
		raw, err := a.backupSeal(key, want)
		if err != nil {
			t.Fatal(err)
		}
		check := func(name, ciphertext string, expected error) {
			t.Helper()
			var got string
			if err := decoder.open(a, name, ciphertext, &got); err != expected || expected == nil && got != want {
				t.Fatalf("row %d err=%v length=%d", i, err, len(got))
			}
			for _, v := range decoder.buffer {
				if v != 0 {
					t.Fatal("row retained in scratch space")
				}
			}
			if i == 0 && expected == nil {
				saved = got
			}
		}
		check(key, raw, nil)
		check("different.row", raw, errBackupKey)
		check(key, raw[:len(raw)-4]+"****", errBackupKey)
		check(key, raw[:len(raw)-4], errBackupKey)
		check(key, raw, nil)
	}
	if saved != strings.Repeat("x", 12000) {
		t.Fatal("earlier result changed when buffer was reused")
	}
}
