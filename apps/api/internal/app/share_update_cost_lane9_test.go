package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestLane9ShareUpdateBatchBudget(t *testing.T) {
	a, sqlCalls := countedAdminApp(t)
	box, full := seedShareScopes(t, a)
	owner := benchUser(t, a)
	viewer := &User{ID: "viewer"}
	full.Version = 1
	allow := false
	full.AllowAttachments = &allow
	narrow := mailboxShareRequest{Version: 2, Scope: "custom", FolderIDs: []string{"f042"}, LabelIDs: []string{"l099"}}
	update := func(change mailboxShareRequest, status, maxReads, maxWrites int) {
		t.Helper()
		body, err := json.Marshal(change)
		if err != nil {
			t.Fatal(err)
		}
		req := benchHandlerReq(t, owner, "/api/me/mailbox-shares/share")
		req.Method = http.MethodPost
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		*sqlCalls = adminSQLCounts{}
		start := time.Now()
		a.handleUpdateMailboxShare(rec, withChiParam(req, "id", "share"))
		t.Logf("folders=%d labels=%d status=%d reads=%d writes=%d elapsed=%v", len(change.FolderIDs), len(change.LabelIDs), rec.Code, sqlCalls.reads, sqlCalls.writes, time.Since(start))
		if rec.Code != status || sqlCalls.reads > maxReads || sqlCalls.writes > maxWrites {
			t.Fatalf("status=%d want=%d reads=%d/%d writes=%d/%d", rec.Code, status, sqlCalls.reads, maxReads, sqlCalls.writes, maxWrites)
		}
		if status != http.StatusOK {
			return
		}
		var saved MailboxShare
		if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil || saved.Version != change.Version+1 || saved.AllowAttachments || !slices.Equal(saved.FolderIDs, change.FolderIDs) || !slices.Equal(saved.LabelIDs, change.LabelIDs) {
			t.Fatalf("unexpected receipt: version=%d folders=%d labels=%d decode=%v", saved.Version, len(saved.FolderIDs), len(saved.LabelIDs), err)
		}
	}
	// Exercise both recipient endpoints after each write. Verification reads and
	// the access audit are outside the measured update transaction.
	verify := func(expected mailboxShareRequest, changes int) {
		t.Helper()
		list := func(path string, handler http.HandlerFunc, out any) {
			t.Helper()
			req := benchHandlerReq(t, viewer, "/api/mail/"+path+"?mailboxId="+box)
			rec := httptest.NewRecorder()
			*sqlCalls = adminSQLCounts{}
			handler(rec, req)
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil || rec.Code != http.StatusOK || sqlCalls.reads > 3 || sqlCalls.writes > 2 {
				t.Fatalf("%s status=%d reads=%d writes=%d decode=%v", path, rec.Code, sqlCalls.reads, sqlCalls.writes, err)
			}
		}
		var folders struct{ Items []MailFolder }
		var labels struct{ Items []MailLabel }
		list("folders", a.handleMailFolders, &folders)
		list("labels", a.handleMailLabels, &labels)
		if len(folders.Items) != len(expected.FolderIDs) || len(labels.Items) != len(expected.LabelIDs) {
			t.Fatalf("visible folders=%d want=%d labels=%d want=%d", len(folders.Items), len(expected.FolderIDs), len(labels.Items), len(expected.LabelIDs))
		}
		for i, f := range folders.Items {
			if f.ID != expected.FolderIDs[i] {
				t.Fatalf("folder %d: %s", i, f.ID)
			}
		}
		for i, l := range labels.Items {
			if l.ID != expected.LabelIDs[i] {
				t.Fatalf("label %d: %s", i, l.ID)
			}
		}
		var version, updates, notices, accesses int
		err := a.db.QueryRow(`SELECT version,
   (SELECT COUNT(*) FROM mailbox_share_audit_events WHERE share_id='share' AND event='updated'),
   (SELECT COUNT(*) FROM user_notifications WHERE user_id='viewer' AND type='mailbox_share_updated'),
   (SELECT COUNT(*) FROM mailbox_share_audit_events WHERE share_id='share' AND event='accessed')
   FROM mailbox_shares WHERE id='share'`).Scan(&version, &updates, &notices, &accesses)
		if err != nil || version != changes+1 || updates != changes || notices != changes || accesses != 1 {
			t.Fatalf("version=%d updates=%d notices=%d accesses=%d err=%v", version, updates, notices, accesses, err)
		}
	}
	// The two bulk INSERTs must fit the same budget at the 100+100 limit as
	// for one folder and one label, including the audit and notification.
	update(full, http.StatusOK, 10, 7)
	verify(full, 1)
	if _, err := a.db.Exec(`CREATE TRIGGER interrupt_label_batch BEFORE INSERT ON mailbox_share_labels
 WHEN NEW.share_id='share' BEGIN SELECT RAISE(ABORT,'test interruption'); END`); err != nil {
		t.Fatal(err)
	}
	update(narrow, http.StatusInternalServerError, 7, 5)
	verify(full, 1)
	if _, err := a.db.Exec("DROP TRIGGER interrupt_label_batch"); err != nil {
		t.Fatal(err)
	}
	update(narrow, http.StatusOK, 10, 7)
	verify(narrow, 2)
	update(full, http.StatusConflict, 6, 0)
	verify(narrow, 2)
}
