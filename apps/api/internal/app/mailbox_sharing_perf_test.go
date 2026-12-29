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
	if err := loadMailboxShareScopes(ctx, a.db, []*MailboxShare{share}); err != nil || !slices.Equal(share.FolderIDs, folders) || !slices.Equal(share.LabelIDs, labels) {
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

func BenchmarkMailboxShareAudit(b *testing.B) {
	a, counts := countedAdminApp(b)
	owner := benchUser(b, a)
	mb, scope := seedShareScopes(b, a)
	tx, err := a.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	if err := saveMailboxShareScopes(b.Context(), tx, "share", scope.FolderIDs, scope.LabelIDs); err != nil {
		b.Fatal(err)
	}
	a.addMailboxShareAudit(b.Context(), tx, "share", mb, owner.ID, "created", nil)
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	req := withChiParam(benchHandlerReq(b, owner, "/api/me/mailbox-shares/share/audit"), "id", "share")
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleMailboxShareAudit(w, req)
		if w.Code != 200 || w.Body.Len() < 50 {
			b.Fatal(w.Code)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestMailboxShareAuditOwnerSnapshot(t *testing.T) {
	a, counts := countedAdminApp(t)
	owner := benchUser(t, a)
	viewer := &User{ID: "viewer"}
	mb, _ := seedShareScopes(t, a)
	read := func(user *User, want int) []MailboxShareAuditEvent {
		t.Helper()
		req := withChiParam(benchHandlerReq(t, user, "/api/me/mailbox-shares/share/audit"), "id", "share")
		*counts = adminSQLCounts{}
		w := httptest.NewRecorder()
		a.handleMailboxShareAudit(w, req)
		var out struct{ Items []MailboxShareAuditEvent }
		if w.Code != want || counts.reads != 1 || json.Unmarshal(w.Body.Bytes(), &out) != nil || (out.Items != nil) != (want == 200) {
			t.Fatalf("status=%d reads=%d response=%s", w.Code, counts.reads, w.Body.String())
		}
		return out.Items
	}
	if len(read(owner, 200)) != 0 {
		t.Fatal("expected empty audit history")
	}
	if _, err := a.db.Exec(`INSERT INTO mailbox_share_audit_events(id,share_id,mailbox_id,actor_user_id,actor_email,event,details_json,created_at) VALUES
 ('old','share',?,'viewer','','created','{}','2026-01-01T00:00:00Z'),
 ('new','share',?,NULL,'former@example.test','revoked','{"reason":"test"}','2026-01-02T00:00:00Z')`, mb, mb); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE mailbox_shares SET revoked_at='2026-01-02T00:00:00Z' WHERE id='share'"); err != nil {
		t.Fatal(err)
	}
	events := read(owner, 200)
	if len(events) != 2 || events[0].ID != "new" || events[0].ActorEmail != "former@example.test" || events[0].Details["reason"] != "test" || events[1].ActorEmail != "viewer@example.test" {
		t.Fatal(events)
	}
	read(viewer, 404)
	if _, err := a.db.Exec("UPDATE mailboxes SET user_id='viewer' WHERE id=?", mb); err != nil {
		t.Fatal(err)
	}
	read(owner, 404)
	read(viewer, 404)
}

func BenchmarkMailboxShareList(b *testing.B) {
	a, counts := countedAdminApp(b)
	owner := seedExpiringShares(b, a, 100)
	req := benchHandlerReq(b, &User{ID: owner}, "/api/me/mailbox-shares")
	*counts = adminSQLCounts{}
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleListMailboxShares(w, req)
		if w.Code != 200 || w.Body.Len() < 10000 {
			b.Fatal(w.Code, w.Body.Len())
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

func TestMailboxShareScopeListBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	owner := seedExpiringShares(t, a, 500)
	seedShareScopes(t, a)
	if _, err := a.db.Exec(`UPDATE mailbox_shares SET scope='custom' WHERE id='share-view99';
	UPDATE folders SET sort_order=-1 WHERE id='f001';
	UPDATE mail_labels SET sort_order=-1 WHERE id='l002';
	INSERT INTO mailbox_share_folders VALUES ('share','f000'),('share','f001'),('share-view99','f002');
	INSERT INTO mailbox_share_labels VALUES ('share','l001'),('share','l002'),('share-view99','l000')`); err != nil {
		t.Fatal(err)
	}
	read := func(user string, want, queries int) []MailboxShare {
		t.Helper()
		w := httptest.NewRecorder()
		*counts = adminSQLCounts{}
		a.handleListMailboxShares(w, benchHandlerReq(t, &User{ID: user}, "/api/me/mailbox-shares"))
		var page struct{ Items []MailboxShare }
		if w.Code != 200 || counts.reads != queries || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Items == nil || len(page.Items) != want {
			t.Fatalf("status=%d reads=%d got %d shares", w.Code, counts.reads, len(page.Items))
		}
		return page.Items
	}
	read("viewer", 0, 1)
	for _, item := range read(owner, 501, 3) {
		folders, labels := []string{}, []string{}
		switch item.ID {
		case "share":
			folders, labels = []string{"f001", "f000"}, []string{"l002", "l001"}
		case "share-view99":
			folders, labels = []string{"f002"}, []string{"l000"}
		}
		if item.FolderIDs == nil || item.LabelIDs == nil || item.FolderNames == nil || item.LabelNames == nil || !slices.Equal(item.FolderIDs, folders) || !slices.Equal(item.FolderNames, folders) || !slices.Equal(item.LabelIDs, labels) || !slices.Equal(item.LabelNames, labels) {
			t.Fatalf("wrong scopes for %s", item.ID)
		}
	}
	if _, err := a.db.Exec("DELETE FROM mailbox_shares WHERE scope='all'"); err != nil {
		t.Fatal(err)
	}
	read(owner, 2, 2)
}

func TestMailboxShareAuditTimelineMixedPrecision(t *testing.T) {
	a, counts := countedAdminApp(t)
	owner := benchUser(t, a)
	mb, _ := seedShareScopes(t, a)
	for id, stamp := range map[string]string{
		"a": "2026-05-01T12:00:00Z",
		"b": "2026-05-01T12:00:00.1Z",
		"c": "2026-05-01T12:00:00.100000000Z",
		"d": "2026-05-01T12:00:00.120000000Z",
	} {
		if _, err := a.db.Exec("INSERT INTO mailbox_share_audit_events(id,share_id,mailbox_id,event,created_at) VALUES(?,'share',?,'updated',?)", id, mb, stamp); err != nil {
			t.Fatal(err)
		}
	}
	req := withChiParam(benchHandlerReq(t, owner, "/api/me/mailbox-shares/share/audit"), "id", "share")
	*counts = adminSQLCounts{}
	w := httptest.NewRecorder()
	a.handleMailboxShareAudit(w, req)
	var out struct{ Items []MailboxShareAuditEvent }
	if w.Code != 200 || counts.reads != 1 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatal(w.Code, counts.reads)
	}
	var ids string
	for _, event := range out.Items {
		ids += event.ID
	}
	if ids != "dcba" {
		t.Errorf("audit order = %q want dcba", ids)
	}
}
