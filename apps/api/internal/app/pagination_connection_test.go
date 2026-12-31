package app

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

type pageConnectionRecorder struct {
	*httptest.ResponseRecorder
	db    *sql.DB
	inUse int
}

func (w *pageConnectionRecorder) WriteHeader(status int) {
	// Even writing the headers can block on a slow client.
	w.inUse = w.db.Stats().InUse
	w.ResponseRecorder.WriteHeader(status)
}

func TestPaginatedListsReleaseConnectionBeforeResponse(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	if max := a.db.Stats().MaxOpenConnections; max != 1 {
		t.Fatalf("expected single-connection SQLite pool, got max %d", max)
	}
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_pages", user.ID, mb.ID)
	now := a.now().UTC()
	for _, runID := range []string{"run-a", "run-b"} {
		id := insertPaginationTestMessage(t, a, mb, inbox, now, true)
		if _, err := a.snoozeMessage(t.Context(), user.ID, id, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		a.addNotification(t.Context(), a.db, user.ID, "test", "title", "body", nil, "")
		if _, err := a.db.Exec("INSERT INTO external_imap_sync_runs(id,account_id,folder,status,started_at) VALUES(?,?,'','ok',?)", runID, account.ID, now.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, id string
		handler  http.HandlerFunc
	}{
		{"snoozed", "", a.handleListSnoozed},
		{"notifications", "", a.handleListNotifications},
		{"messages", mb.ID, a.handleOpenAPIMailboxMessages},
		{"syncRuns", account.ID, a.handleExternalIMAPSyncRuns},
		{"shareAudit", "share-view1", a.handleMailboxShareAudit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "shareAudit" {
				seedExpiringShares(t, a, 1)
				for _, event := range []string{"created", "updated"} {
					if err := a.addMailboxShareAudit(t.Context(), a.db, tc.id, mb.ID, user.ID, event, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			cursor := ""
			for page := 1; page <= 2; page++ {
				query := url.Values{"limit": {"1"}}
				if tc.name == "messages" {
					query.Set("folder", "Snoozed")
				}
				if cursor != "" {
					query.Set("cursor", cursor)
				}
				req := benchHandlerReq(t, user, "/?"+query.Encode())
				if tc.id != "" {
					req = withChiParam(req, "id", tc.id)
				}
				w := &pageConnectionRecorder{ResponseRecorder: httptest.NewRecorder(), db: a.db, inUse: -1}
				tc.handler(w, req)
				var result struct {
					Items      []json.RawMessage
					NextCursor string
				}
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || len(result.Items) != 1 || (result.NextCursor != "") != (page == 1) {
					t.Fatalf("page %d: status=%d items=%d hasNext=%t err=%v", page, w.Code, len(result.Items), result.NextCursor != "", err)
				}
				if w.inUse != 0 {
					t.Errorf("page %d: %d connections in use when writing response, want 0", page, w.inUse)
				}
				cursor = result.NextCursor
			}
		})
	}
}
