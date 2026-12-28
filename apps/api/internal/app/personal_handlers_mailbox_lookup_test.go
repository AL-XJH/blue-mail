package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProfileMailboxLookupErrors(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, box := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec("UPDATE domains SET status='disabled' WHERE id=?", box.DomainID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path   string
		body   map[string]string
		handle http.HandlerFunc
	}{
		{"/api/me/signatures/default?mailboxId=" + box.ID, nil, a.handleDefaultSignature},
		{"/api/me/rules", map[string]string{"mailboxId": box.ID, "subjectContains": "report", "action": "star"}, a.handleCreateRule},
		{"/api/me/cleanup", map[string]string{"mailboxId": box.ID, "target": "empty-trash"}, a.handleMailCleanup},
	} {
		for _, want := range []int{http.StatusNotFound, http.StatusInternalServerError} {
			r := adminMutationRequest(user, tc.path, jsonEncode(tc.body))
			cookie, err := a.insertSession(r, a.db, user.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.AddCookie(cookie)
			if tc.body == nil {
				r.Method = http.MethodGet
			}
			if want == 500 {
				ctx, cancel := context.WithCancel(r.Context())
				cancel()
				r = r.WithContext(ctx)
			}
			w := httptest.NewRecorder()
			tc.handle(w, r)
			if w.Code != want {
				t.Errorf("%s: status=%d want=%d", tc.path, w.Code, want)
			}
		}
	}
}

func BenchmarkDefaultSignatureLookup(b *testing.B) {
	a, counts := countedAdminApp(b)
	user := benchUser(b, a)
	box, err := a.mailboxByAddress(b.Context(), user.Email)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES('global',?,'','global','text',1,'','')", user.ID); err != nil {
		b.Fatal(err)
	}
	req := benchHandlerReq(b, user, "/api/me/signatures/default?mailboxId="+box.ID)
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleDefaultSignature(w, req)
		if w.Code != 200 {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestDefaultSignatureMailboxSnapshot(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, box := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec("INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES('local',?,?,'local','text',1,'','')", user.ID, box.ID); err != nil {
		t.Fatal(err)
	}
	reads := countMailQueries(t, a)
	for _, want := range []int{200, 404} {
		req := benchHandlerReq(t, user, "/api/me/signatures/default?mailboxId="+box.ID)
		w := httptest.NewRecorder()
		a.handleDefaultSignature(w, req)
		if w.Code != want || reads.Swap(0) != 1 {
			t.Fatalf("status=%d want=%d with one query", w.Code, want)
		}
		if want != 200 {
			continue
		}
		var response struct{ Signature *MailSignature }
		if json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Signature == nil || response.Signature.ID != "local" {
			t.Fatal("failed to return the active mailbox default")
		}
		tx, err := a.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", box.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec("DELETE FROM mail_signatures WHERE id='local'"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDefaultSignatureMailboxFallback(t *testing.T) {
	a, counts := countedAdminApp(t)
	user, box := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec(`INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES
		('global',?,'','global','global text',1,'','2026-01-02T00:00:00Z'),
		('local-a',?,?,'local','local text',1,'','2026-01-01T00:00:00Z'),
		('local-b',?,?,'local','local text',1,'','2026-01-01T00:00:00Z')`, user.ID, user.ID, box.ID, user.ID, box.ID); err != nil {
		t.Fatal(err)
	}
	check := func(actor *User, mailboxID, wantID string, wantStatus int) {
		t.Helper()
		*counts = adminSQLCounts{}
		w := httptest.NewRecorder()
		a.handleDefaultSignature(w, benchHandlerReq(t, actor, "/api/me/signatures/default?mailboxId="+mailboxID))
		if w.Code != wantStatus || counts.reads != 1 {
			t.Fatalf("status=%d want=%d reads=%d", w.Code, wantStatus, counts.reads)
		}
		if wantStatus != http.StatusOK {
			return
		}
		var response struct{ Signature *MailSignature }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if wantID == "" && response.Signature != nil || wantID != "" && (response.Signature == nil || response.Signature.ID != wantID || response.Signature.UserID != actor.ID) {
			t.Fatalf("signature %+v, want %q", response.Signature, wantID)
		}
	}
	check(user, box.ID, "local-b", 200)
	check(user, "", "global", 200)
	check(&User{ID: "someone-else"}, box.ID, "", 404)
	if _, err := a.db.Exec("UPDATE mail_signatures SET is_default=0 WHERE mailbox_id=?", box.ID); err != nil {
		t.Fatal(err)
	}
	check(user, box.ID, "global", 200)
	if _, err := a.db.Exec("DELETE FROM mail_signatures"); err != nil {
		t.Fatal(err)
	}
	check(user, box.ID, "", 200)
}
