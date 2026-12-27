package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAllMessagesByLabelRequiresMatchingMailbox(t *testing.T) {
	a, ctx, mb := benchSeed(t, 2)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'other',user_id,domain_id,'other','other@example.test',display_name,password_hash,created_at,updated_at FROM mailboxes WHERE id=?`, mb); err != nil {
		t.Fatal(err)
	}
	for i, box := range []string{mb, "other"} {
		l, err := a.ensureLabel(ctx, box, "VIP", "#123456")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec("INSERT INTO message_labels VALUES(?,?,'')", []string{"bench-msg-0", "bench-msg-1"}[i], l.ID); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	a.handleAllMailMessages(rec, benchHandlerReq(t, benchUser(t, a), "/api/mail/messages-all?label=vip"))
	var page mailMessagePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != "bench-msg-0" {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body.String())
	}
}

func BenchmarkAllMessagesByLabel(b *testing.B) {
	a, ctx, mb := benchSeed(b, 2000)
	stopTestWorkers(a)
	l, err := a.ensureLabel(ctx, mb, "VIP", "#123456")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO message_labels SELECT id,?,'' FROM messages WHERE id LIKE 'bench-msg-%0'", l.ID); err != nil {
		b.Fatal(err)
	}
	req := benchHandlerReq(b, benchUser(b, a), "/api/mail/messages-all?label=vip")
	for b.Loop() {
		rec := httptest.NewRecorder()
		a.handleAllMailMessages(rec, req)
		if rec.Code != 200 {
			b.Fatal(rec.Code)
		}
	}
}

func seedAggregateMailboxes(tb testing.TB) (*App, *User) {
	tb.Helper()
	a, ctx, mb := benchSeed(tb, 2)
	stopTestWorkers(a)
	user := benchUser(tb, a)
	for i := 0; i < 20; i++ {
		status := "active"
		if i == 19 {
			status = "disabled"
		}
		id := fmt.Sprintf("extra%02d", i)
		if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,status,created_at,updated_at)
 SELECT ?,user_id,domain_id,?,?,display_name,password_hash,?,created_at,updated_at FROM mailboxes WHERE id=?`, id, id, id+"@example.test", status, mb); err != nil {
			tb.Fatal(err)
		}
		name := "vip"
		if i == 19 {
			name = "hidden"
		}
		if _, err := a.ensureLabel(ctx, id, name, "#987654"); err != nil {
			tb.Fatal(err)
		}
		if _, err := a.ensureFolder(ctx, id, name); err != nil {
			tb.Fatal(err)
		}
	}
	l, err := a.ensureLabel(ctx, mb, "VIP", "#123456")
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO message_labels SELECT id,?,'' FROM messages WHERE id LIKE 'bench-msg-%'", l.ID); err != nil {
		tb.Fatal(err)
	}
	return a, user
}

func TestAllLabelsPreserveFirstMailboxAndCounts(t *testing.T) {
	a, user := seedAggregateMailboxes(t)
	queries := countMailQueries(t, a)
	rec := httptest.NewRecorder()
	a.handleAllMailLabels(rec, benchHandlerReq(t, user, "/api/mail/labels-all"))
	var page struct{ Items []MailLabel }
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 1 {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body.String())
	}
	l := page.Items[0]
	if l.ID != "all:vip" || l.Name != "VIP" || l.MessageCount != 2 || l.Color != "#123456" {
		t.Fatalf("label %+v", l)
	}
	if n := queries.Load(); n != 1 {
		t.Fatalf("queries = %d, want 1", n)
	}
}

func BenchmarkAggregateSidebar(b *testing.B) {
	a, user := seedAggregateMailboxes(b)
	queries := countMailQueries(b, a)
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{{"labels", a.handleAllMailLabels}, {"folders", a.handleAllMailFolders}} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/mail/"+tc.name+"-all")
			queries.Store(0)
			for b.Loop() {
				rec := httptest.NewRecorder()
				tc.handler(rec, req)
				if rec.Code != 200 {
					b.Fatal(rec.Code)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}
func TestOwnedFoldersExcludeDisabledMailboxesAndMergeEmptyFolders(t *testing.T) {
	a, user := seedAggregateMailboxes(t)
	queries := countMailQueries(t, a)
	rec := httptest.NewRecorder()
	a.handleAllMailFolders(rec, benchHandlerReq(t, user, "/api/mail/folders-all"))
	var page struct{ Items []MailFolder }
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body.String())
	}
	matches := 0
	for _, f := range page.Items {
		switch f.ID {
		case "all:hidden":
			t.Fatal("disabled mailbox included")
		case "all:vip":
			matches++
			if f.TotalCount != 0 || f.UnreadCount != 0 {
				t.Fatalf("empty folder %+v", f)
			}
		}
	}
	if matches != 1 || queries.Load() != 1 {
		t.Fatalf("merged folders %d, queries %d", matches, queries.Load())
	}
}
