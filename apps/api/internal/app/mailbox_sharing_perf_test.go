package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func seedShareScopes(tb testing.TB, a *App) (string, mailboxShareRequest) {
	tb.Helper()
	var mailboxID, ownerID string
	if err := a.db.QueryRow("SELECT id,user_id FROM mailboxes LIMIT 1").Scan(&mailboxID, &ownerID); err != nil {
		tb.Fatal(err)
	}
	tx, err := a.db.Begin()
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at)
		VALUES('viewer','viewer@example.test','Viewer','user','unused','','')`); err != nil {
		tb.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,created_at,updated_at)
		VALUES('share',?,?,'viewer','custom','','')`, mailboxID, ownerID); err != nil {
		tb.Fatal(err)
	}
	req := mailboxShareRequest{Scope: "custom"}
	for i := range 100 {
		folder, label := fmt.Sprintf("f%03d", i), fmt.Sprintf("l%03d", i)
		if _, err := tx.Exec("INSERT INTO folders(id,mailbox_id,name,role,created_at) VALUES(?,?,?,'custom','')", folder, mailboxID, folder); err != nil {
			tb.Fatal(err)
		}
		if _, err := tx.Exec("INSERT INTO mail_labels(id,mailbox_id,name,created_at,updated_at) VALUES(?,?,?,'','')", label, mailboxID, label); err != nil {
			tb.Fatal(err)
		}
		req.FolderIDs = append(req.FolderIDs, folder)
		req.LabelIDs = append(req.LabelIDs, label)
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	return mailboxID, req
}

func TestMailboxShareScopeBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	mailboxID, req := seedShareScopes(t, a)
	ctx := t.Context()
	*counts = adminSQLCounts{}
	req.FolderIDs = append(req.FolderIDs, " f001 ", "")
	folders, labels, err := a.validateMailboxShareScope(ctx, mailboxID, &req)
	if err != nil || len(folders) != 100 || len(labels) != 100 {
		t.Fatalf("validate: %d folders, %d labels: %v", len(folders), len(labels), err)
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := saveMailboxShareScopes(ctx, tx, "share", folders, labels); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if counts.reads > 2 || counts.writes > 2 {
		t.Errorf("scope validation and save used %+v", *counts)
	}
	share := &MailboxShare{ID: "share"}
	if err := a.loadMailboxShareScopes(ctx, []*MailboxShare{share}); err != nil || !slices.Equal(share.FolderIDs, folders) || !slices.Equal(share.LabelIDs, labels) {
		t.Fatalf("scope round trip failed: %v", err)
	}
	for _, test := range []mailboxShareRequest{
		{Scope: "custom", FolderIDs: []string{"f001", "missing"}},
		{Scope: "custom", LabelIDs: []string{"l001", "missing"}},
		{Scope: "custom", FolderIDs: []string{"l001"}},
	} {
		if _, _, err := a.validateMailboxShareScope(ctx, mailboxID, &test); err == nil {
			t.Fatal("accepted invalid scope")
		}
	}
	if _, _, err := a.validateMailboxShareScope(ctx, "other-mailbox", &req); err == nil {
		t.Fatal("accepted scope belonging to another mailbox")
	}
}

func BenchmarkMailboxShareScope(b *testing.B) {
	a, counts := countedAdminApp(b)
	mailboxID, req := seedShareScopes(b, a)
	ctx := b.Context()
	*counts = adminSQLCounts{}
	for b.Loop() {
		folders, labels, err := a.validateMailboxShareScope(ctx, mailboxID, &req)
		if err != nil {
			b.Fatal(err)
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := saveMailboxShareScopes(ctx, tx, "share", folders, labels); err != nil {
			b.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "queries/op")
	b.ReportMetric(float64(counts.writes)/float64(b.N), "execs/op")
}

func sharedLabelRequest(tb testing.TB, a *App) *http.Request {
	tb.Helper()
	mailboxID, _ := seedShareScopes(tb, a)
	if _, err := a.db.Exec("INSERT INTO mailbox_share_labels(share_id,label_id) SELECT 'share',id FROM mail_labels WHERE mailbox_id=? AND id IN ('l000','l043','l099')", mailboxID); err != nil {
		tb.Fatal(err)
	}
	return benchHandlerReq(tb, &User{ID: "viewer"}, "/api/mail/labels?mailboxId="+mailboxID)
}

func BenchmarkMailboxSharedLabelList(b *testing.B) {
	a, counts := countedAdminApp(b)
	req := sharedLabelRequest(b, a)
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleMailLabels(w, req)
		if w.Code != 200 {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestMailboxSharedLabelList(t *testing.T) {
	a, counts := countedAdminApp(t)
	req := sharedLabelRequest(t, a)
	check := func(want ...string) {
		t.Helper()
		*counts = adminSQLCounts{}
		w := httptest.NewRecorder()
		a.handleMailLabels(w, req)
		var out struct{ Items []MailLabel }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Items == nil || len(out.Items) != len(want) || counts.reads > 4 {
			t.Fatalf("status=%d reads=%d items=%v", w.Code, counts.reads, out.Items)
		}
		for i, label := range out.Items {
			if label.ID != want[i] {
				t.Fatal(label.ID, want[i])
			}
		}
	}
	check("l000", "l043", "l099")
	stale, err := a.mailboxReadAccessForRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("DELETE FROM mailbox_share_labels WHERE label_id='l043'; UPDATE mailbox_shares SET version=version+1 WHERE id='share'"); err != nil {
		t.Fatal(err)
	}
	if a.mailboxShareCanReadLabel(t.Context(), stale, "l000") {
		t.Fatal("accepted changed share version")
	}
	check("l000", "l099")
	if _, err := a.db.Exec("DROP TABLE mailbox_share_labels"); err != nil {
		t.Fatal(err)
	}
	*counts = adminSQLCounts{}
	w := httptest.NewRecorder()
	a.handleMailLabels(w, req)
	var failure struct {
		Error string
		Items json.RawMessage
	}
	if w.Code != http.StatusInternalServerError || json.Unmarshal(w.Body.Bytes(), &failure) != nil || failure.Error != "failed to load labels" || len(failure.Items) != 0 || counts.reads > 4 {
		t.Fatalf("missing share labels: status=%d reads=%d body=%s", w.Code, counts.reads, w.Body.String())
	}
}
