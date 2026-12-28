package app

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestAdminSendAuditSummaryAcrossPages(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const path = "/api/admin/send-audit?includeSummary=true&limit=2"
	// No live queue or mailbox join is required to recover historical counts.
	for _, r := range []struct{ id, queue, event, detail, stamp, recipient string }{
		{"a", "gone", "accepted", "", "00Z", "a@dest.test"},
		{"b", "gone", "queued", "", "00.01Z", "a@dest.test"},
		{"c", "gone", "retry", "451 wait", "00.1Z", "a@dest.test"},
		{"d", "gone", "retry", "451 wait", "00.100000001Z", "a@dest.test"},
		{"e", "gone", "delivered", "", "01Z", "a@dest.test"},
		{"f", "other", "failed", "denied", "02Z", "b@other.test"},
		{"g", "", "canceled", "", "03Z", "a@dest.test"},
	} {
		if _, err := a.db.Exec("INSERT INTO send_audit_events(id,queue_id,mailbox_id,source,event,status,recipients_json,error,created_at) VALUES(?,?,?,'webmail',?,'queued',?,?,?)", r.id, r.queue, box.ID, r.event, jsonEncode([]string{r.recipient}), r.detail, "2026-01-01T00:00:"+r.stamp); err != nil {
			t.Fatal(err)
		}
	}
	type page struct {
		Items      []SendAuditEvent
		NextCursor string
		Summary    *adminSendAuditSummary
	}
	read := func(query, ids string) page {
		t.Helper()
		var out page
		if status := client.do("GET", path+query, nil, &out); status != 200 || out.Summary == nil || out.Items == nil {
			t.Fatalf("query %q status=%d", query, status)
		}
		got := ""
		for _, item := range out.Items {
			got += item.ID
		}
		if got != ids {
			t.Fatalf("query %q got %q want %q", query, got, ids)
		}
		return out
	}
	first := read("", "gf")
	s := first.Summary
	c := s.EventCounts
	if first.NextCursor == "" || s.TotalEvents != 7 || s.DistinctQueues != 2 || s.WithError != 3 || c.Accepted != 1 || c.Queued != 1 || c.Retry != 2 || c.Delivered != 1 || c.Failed != 1 || c.Canceled != 1 {
		t.Fatalf("summary=%+v", s)
	}
	for _, query := range []string{"&cursor=" + url.QueryEscape(first.NextCursor), "&cursor=2"} {
		if next := read(query, "ed"); *next.Summary != *s {
			t.Fatal("pagination changed summary")
		}
	}
	if end := read("&cursor=7", ""); *end.Summary != *s || end.NextCursor != "" {
		t.Fatal("empty page lost summary")
	}
	if got := read("&recipientDomain=dest.test&mailboxId="+box.ID+"&from=2026-01-01T00:00:00.1Z&to=2026-01-01T00:00:01Z", "ed").Summary; got.TotalEvents != 3 || got.DistinctQueues != 1 || got.WithError != 2 || got.EventCounts.Delivered != 1 || got.EventCounts.Retry != 2 {
		t.Fatal(got)
	}
	if got := read("&queueId=gone&errorContains=451&hasError=true&event=retry", "dc").Summary; got.TotalEvents != 2 || got.DistinctQueues != 1 || got.WithError != 2 || got.EventCounts.Retry != 2 {
		t.Fatal(got)
	}
	if got := read("&source=submission", "").Summary; *got != (adminSendAuditSummary{}) {
		t.Fatal(got)
	}
	for _, query := range []string{"includeSummary=", "includeSummary=1", "includeSummary=true&includeSummary=false"} {
		if status := client.do("GET", "/api/admin/send-audit?"+query, nil, nil); status != 400 {
			t.Fatalf("query %q status=%d", query, status)
		}
	}
}

func TestAdminSendAuditSummaryQueryBudget(t *testing.T) {
	a, user, _ := seedQueuePage(t, 3, 32)
	if _, err := a.db.Exec(`INSERT INTO send_audit_events(id,queue_id,source,event,status,created_at)
 SELECT 'audit-'||id,id,source,'queued',status,created_at FROM send_queue`); err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	for _, opt := range []string{"", "&includeSummary=false", "&includeSummary=true"} {
		r := benchHandlerReq(t, user, "/api/admin/send-audit?messageId="+url.QueryEscape("<m1@example.test>")+opt)
		reads.Store(0)
		w := httptest.NewRecorder()
		a.handleAdminSendAudit(w, r)
		var result struct {
			Items   []SendAuditEvent
			Summary *adminSendAuditSummary
		}
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Items) != 1 {
			t.Fatal(w.Code)
		}
		if opt == "&includeSummary=true" {
			if reads.Load() != 2 || result.Summary == nil || result.Summary.TotalEvents != 1 || result.Summary.DistinctQueues != 1 {
				t.Fatal(reads.Load(), result.Summary)
			}
		} else if reads.Load() != 1 || result.Summary != nil {
			t.Fatal(reads.Load(), result.Summary)
		}
	}
}
