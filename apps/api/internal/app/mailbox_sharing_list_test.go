package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMailboxShareListFiltersAndPages(t *testing.T) {
	a, counts := countedAdminApp(t)
	owner := seedExpiringShares(t, a, 503)
	now := a.now()
	var mb string
	if err := a.db.QueryRow("SELECT mailbox_id FROM mailbox_shares LIMIT 1").Scan(&mb); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"UPDATE users SET display_name='Special_100%!' WHERE id='view2'",
		"UPDATE mailbox_shares SET expires_at=NULL WHERE shared_with_user_id IN ('view1','view2')",
		"UPDATE mailbox_shares SET left_at=expires_at WHERE shared_with_user_id IN ('view3','view4')",
		"UPDATE mailbox_shares SET revoked_at=expires_at WHERE shared_with_user_id='view4'",
		"UPDATE mailbox_shares SET scope='custom',allow_attachments=0 WHERE shared_with_user_id='view2'",
		"INSERT INTO mailbox_share_folders(share_id,folder_id) SELECT 'share-view2',id FROM folders WHERE mailbox_id=(SELECT mailbox_id FROM mailbox_shares LIMIT 1) LIMIT 1",
	} {
		if _, err := a.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec("UPDATE mailbox_shares SET expires_at=? WHERE shared_with_user_id='view5'", now.In(time.FixedZone("east", 8*3600)).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	type result struct {
		Items        []MailboxShare
		Total        int
		HasMore      bool
		StatusCounts map[string]int
	}
	list := func(actor, query string, want int) result {
		t.Helper()
		handler := a.handleListMailboxShares
		if actor != owner {
			handler = a.handleListReceivedMailboxShares
		}
		w := httptest.NewRecorder()
		*counts = adminSQLCounts{}
		handler(w, benchHandlerReq(t, &User{ID: actor}, "/?"+query))
		var out result
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || want == http.StatusOK && (json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Items == nil) {
			t.Fatalf("query %q status=%d: %.200s", query, w.Code, w.Body.String())
		}
		return out
	}
	all := list(owner, "", 200)
	if len(all.Items) != 503 || all.Total != 503 || all.HasMore || counts.reads != 3 {
		t.Fatalf("legacy count=%d total=%d reads=%d", len(all.Items), all.Total, counts.reads)
	}
	page := list(owner, "status=active&limit=1", 200)
	if page.Total != 2 || !page.HasMore || len(page.Items) != 1 || page.Items[0].SharedWithUserID != "view2" || len(page.Items[0].FolderIDs) != 1 || counts.reads != 2 {
		t.Fatalf("page=%+v reads=%d", page, counts.reads)
	}
	for status, n := range map[string]int{"active": 2, "expiring": 498, "left": 1, "revoked": 1, "expired": 1} {
		if page.StatusCounts[status] != n {
			t.Fatalf("counts=%v", page.StatusCounts)
		}
	}
	last := list(owner, "status=active&limit=1&offset=1", 200)
	if last.HasMore || last.Total != 2 || len(last.Items) != 1 || last.Items[0].SharedWithUserID != "view1" {
		t.Fatal(last)
	}
	if after := list(owner, "status=active&limit=1&offset=2", 200); after.Total != 2 || after.HasMore || len(after.Items) != 0 || counts.reads != 1 {
		t.Fatal(after)
	}
	for _, query := range []string{"q=_100%25!", "q=VIEW2%40", "scope=custom&allowAttachments=false&mailboxId=" + mb} {
		got := list(owner, query, 200)
		if got.Total != 1 || got.StatusCounts["active"] != 1 || got.Items[0].ID != "share-view2" {
			t.Fatal(query, got.Total)
		}
	}
	got := list("view2", "mailboxId="+mb+"&q=ADMIN", 200)
	if got.Total != 1 || got.Items[0].ID != "share-view2" || len(got.Items[0].FolderIDs) != 1 {
		t.Fatal(got)
	}
	if list("view1", "q=VIEW2", 200).Total != 0 || list("view2", "mailboxId=foreign", 200).Total != 0 || list(owner, "q=%25", 200).Total != 1 {
		t.Fatal("search scope")
	}
	list(owner, "mailboxId=foreign", 404)
	for _, query := range []string{"status=no", "status=left&status=active", "scope=owner", "allowAttachments=1", "q=%00", "limit=0", "limit=501", "offset=1", "mailboxId=a&mailboxId=b", "q=" + strings.Repeat("a", 255)} {
		list(owner, query, 400)
	}
}
