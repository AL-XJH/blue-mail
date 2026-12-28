package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestOpenAPILookupDistinguishesMissingFromQueryFailure(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	router := chi.NewRouter()
	router.Get("/send/{id}", a.handleOpenAPISendStatus)
	router.Get("/messages/{id}", a.handleOpenAPIMessage)
	router.Get("/aliases/{id}", a.handleOpenAPIGetAlias)
	router.Post("/send", a.handleOpenAPISendMail)
	for _, path := range []string{"/send/missing", "/messages/missing", "/aliases/missing", "/send"} {
		for _, cancelled := range []bool{false, true} {
			r := adminMutationRequest(user, path, `{"mailboxId":"missing"}`)
			if path != "/send" {
				r.Method = "GET"
			}
			want := 404
			if cancelled {
				ctx, cancel := context.WithCancel(r.Context())
				cancel()
				r = r.WithContext(ctx)
				want = 500
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("%s cancelled=%v status=%d want=%d", path, cancelled, w.Code, want)
			}
		}
	}
}

func TestOpenAPISendStatusDoesNotMaskBrokenQueue(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	api := &testClient{t: t, server: admin.server, bearer: createTestAPITokenWithScopes(t, admin, "lookup", []string{"messages:read"})}
	sent, err := a.ensureFolder(t.Context(), box.ID, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	insertBulkTestMessage(t, a, box.ID, sent, "local-copy", 11, false, true)
	const path = "/api/open/v1/send/local-copy"
	var status openAPISendStatus
	if code := api.do("GET", path, nil, &status); code != 200 || status.ID != "local-copy" || status.MailboxAddress != box.Address {
		t.Fatalf("local send status=%d id=%s mailbox=%s", code, status.ID, status.MailboxAddress)
	}
	if _, err := a.db.Exec("ALTER TABLE send_queue RENAME TO unavailable_queue"); err != nil {
		t.Fatal(err)
	}
	if code := api.do("GET", path, nil, nil); code != 500 {
		t.Fatalf("unavailable queue returned %d", code)
	}
}

func BenchmarkOpenAPISentLookup(b *testing.B) {
	a, ctx, _ := benchSeed(b, 10000)
	user := benchUser(b, a)
	reads := countMailQueries(b, a)
	for _, tc := range []struct{ name, id string }{{"primary", "bench-msg-1"}, {"rfc", "<bench-1@example.test>"}, {"missing", "missing"}} {
		b.Run(tc.name, func(b *testing.B) {
			start := reads.Load()
			for b.Loop() {
				msg, err := a.loadOpenAPISentMessageForUser(ctx, tc.id, user.ID)
				if tc.name == "missing" {
					if !errors.Is(err, sql.ErrNoRows) {
						b.Fatalf("missing: %v", err)
					}
				} else if err != nil || msg.ID != "bench-msg-1" {
					b.Fatalf("lookup failed: %v", err)
				}
			}
			b.ReportMetric(float64(reads.Load()-start)/float64(b.N), "reads/op")
		})
	}
}

func TestOpenAPISentLookupPriorityAndScope(t *testing.T) {
	a, counts := countedAdminApp(t)
	user, box := defaultAdminUserAndMailbox(t, a)
	sent, err := a.ensureFolder(t.Context(), box.ID, "Sent")
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := a.ensureFolder(t.Context(), box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"direct", "older", "recent-a", "recent-b"} {
		insertBulkTestMessage(t, a, box.ID, sent, id, i+1, false, true)
	}
	insertBulkTestMessage(t, a, box.ID, inbox, "incoming", 201, false, true)
	if _, err := a.db.Exec(`UPDATE messages SET message_id='direct',received_at=CASE WHEN id='older' THEN '2026-01-01T00:00:00Z' ELSE '2026-12-01T00:00:00Z' END WHERE id IN ('older','recent-a','recent-b')`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET subject='=?UTF-8?B?SGVsbG8=?=',cc_addrs='["cc@example.test"]',bcc_addrs='["bcc@example.test"]' WHERE id='direct'`); err != nil {
		t.Fatal(err)
	}
	check := func(uid, id, want string) *MailMessage {
		t.Helper()
		before := counts.reads
		m, err := a.loadOpenAPISentMessageForUser(t.Context(), id, uid)
		if counts.reads != before+1 {
			t.Fatalf("reads=%d", counts.reads-before)
		}
		if want == "" {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("%q should be missing, err=%v", id, err)
			}
			return nil
		}
		if err != nil || m.ID != want {
			t.Fatalf("lookup %q want %q err=%v", id, want, err)
		}
		return m
	}
	msg := check(user.ID, "direct", "direct")
	status := openAPISendStatusFromMessage(msg, msg.MailboxAddress)
	if status.Subject != "Hello" || status.MailboxID != box.ID || status.MailboxAddress != box.Address || status.RFCMessageID != "direct@example.test" || status.CreatedAt.IsZero() || !slices.Equal(status.Recipients, []string{"bulk@example.test", "cc@example.test", "bcc@example.test"}) {
		t.Errorf("incomplete send status: %+v", status)
	}
	check("other", "direct", "")
	check(user.ID, "incoming", "")
	check(user.ID, "incoming@example.test", "")
	if _, err := a.db.Exec("UPDATE messages SET folder_id=?,imap_uid=77 WHERE id='direct'", inbox); err != nil {
		t.Fatal(err)
	}
	check(user.ID, "direct", "recent-b")
}

func TestOpenAPISentLookupIndexes(t *testing.T) {
	a, _, _ := benchSeed(t, 500)
	stopTestWorkers(a)
	uid := benchUser(t, a).ID
	plan := adminDeliveryQueuePlan(t, a, openAPISentLookup, uid, "missing", uid, "missing")
	if !strings.Contains(plan, "idx_messages_mailbox_message_id") || strings.Contains(plan, "SCAN m ") {
		t.Fatal(plan)
	}
}

func BenchmarkOpenAPISendDetail(b *testing.B) {
	a, user, _ := seedSendReceiptHistory(b, 300)
	if _, err := a.db.Exec("UPDATE delivery_events SET status='rejected' WHERE status='deferred'"); err != nil {
		b.Fatal(err)
	}
	router := chi.NewRouter()
	router.Get("/send/{id}", a.handleOpenAPISendStatus)
	reads := countMailQueries(b, a)
	for _, id := range []string{"entry-000002", "sent-2"} {
		b.Run(id, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/send/"+id)
			before := reads.Load()
			for b.Loop() {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				if w.Code != 200 {
					b.Fatal(w.Code)
				}
			}
			b.ReportMetric(float64(reads.Load()-before)/float64(b.N), "reads/op")
		})
	}
}

func TestOpenAPISendDetailReads(t *testing.T) {
	a, user, _ := seedSendReceiptHistory(t, 4)
	// Duplicate Sent IDs have the same timestamp. A queue ID can also be a
	// different row's Sent ID. The exact match wins only when it is owned.
	if _, err := a.db.Exec(`UPDATE send_queue SET sent_message_id=CASE id WHEN 'entry-000004' THEN 'sent-2' ELSE 'entry-000002' END WHERE id IN ('entry-000004','entry-000006')`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE delivery_events SET status='rejected' WHERE status='deferred' AND sent_message_id='sent-2'`); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Get("/send/{id}", a.handleOpenAPISendStatus)
	router.Get("/send/{id}/events", a.handleOpenAPISendEvents)
	reads := countMailQueries(t, a)
	get := func(actor *User, path string, code int, n int64) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		before := reads.Load()
		router.ServeHTTP(w, benchHandlerReq(t, actor, "/send/"+path))
		if got := reads.Load() - before; w.Code != code || got != n {
			t.Fatalf("%s: status=%d reads=%d want %d/%d", path, w.Code, got, code, n)
		}
		return w
	}
	for id, queue := range map[string]string{"entry-000002": "entry-000002", "sent-2": "entry-000004", "entry-000030": "entry-000030"} {
		w := get(user, id, 200, 2)
		var out openAPISendStatus
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.QueueID != queue || len(out.RecipientStatuses) != 1 || out.RecipientStatuses[0].Status != "delivered" {
			t.Fatalf("%s: queue=%s receipts=%d err=%v", id, out.QueueID, len(out.RecipientStatuses), err)
		}
		w = get(user, id+"/events", 200, 3)
		var history struct{ DeliveryEvents []DeliveryEvent }
		if err := json.Unmarshal(w.Body.Bytes(), &history); err != nil || len(history.DeliveryEvents) != 4 || history.DeliveryEvents[3].Status != "delivered" {
			t.Fatalf("%s: history length=%d err=%v", id, len(history.DeliveryEvents), err)
		}
		if id != "entry-000030" && history.DeliveryEvents[0].Status != "rejected" {
			t.Fatal("missing rejection history")
		}
		get(&User{ID: "other"}, id, 404, 2)
		get(&User{ID: "other"}, id+"/events", 404, 1)
	}
	if _, err := a.db.Exec("ALTER TABLE delivery_events RENAME TO unavailable_events"); err != nil {
		t.Fatal(err)
	}
	get(user, "entry-000002", 500, 2)
	get(user, "sent-2/events", 500, 3)
}
