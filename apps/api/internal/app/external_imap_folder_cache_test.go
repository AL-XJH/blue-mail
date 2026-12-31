package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// 文件夹下拉不该每展开一次就新建一条 IMAP 连接：本地存储模式的账号在同步时
// 已经 LIST 过，接口应优先吃快照。这里把账号指向一个必然连不上的地址，再塞一份
// 快照；只要接口还能返回文件夹，就证明它没有去建连接。
func TestExternalIMAPFoldersServedFromSnapshotWithoutDialing(t *testing.T) {
	dir := newTestDir(t)
	a := newTestAppWithConfig(t, Config{
		Addr:                          ":0",
		DBPath:                        filepath.Join(dir, "blue-mail.db"),
		DataDir:                       filepath.Join(dir, "data"),
		CookieName:                    "blue_mail_test",
		SessionTTLHours:               24,
		AdminEmail:                    "admin@blue-mail.local",
		AdminPassword:                 "ChangeMe123!",
		PublicHostname:                "mail.example.test",
		PublicBaseURL:                 "http://localhost:5173",
		AllowInsecureHTTP:             true,
		ExternalIMAPEnabled:           true,
		ExternalIMAPSecretKey:         "test-secret",
		ExternalIMAPAllowPrivateHosts: true,
	})
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	accountID := "ximap_folder_cache_test"
	if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, user.ID, mailbox.ID, "Cached folders", "127.0.0.1", 1, externalIMAPTLS, "remote@example.test", "ciphertext", externalIMAPStorageLocal, 0, 1, "idle", now, now); err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(t.Context(), mailbox.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, accountID, "INBOX", inboxID, 3, 0, now, now, now); err != nil {
		t.Fatal(err)
	}
	a.saveExternalIMAPFolderSnapshot(t.Context(), accountID, []externalIMAPRemoteFolder{{Name: "INBOX", Role: "inbox"}, {Name: "Sent", Role: "sent"}})

	var listed struct {
		Items []ExternalIMAPFolder `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/external-accounts/"+accountID+"/folders", nil, &listed); code != http.StatusOK {
		t.Fatalf("list code=%d", code)
	}
	if len(listed.Items) != 2 {
		t.Fatalf("items=%+v", listed.Items)
	}
	if listed.Items[0].Name != "INBOX" || listed.Items[0].DisplayName != "收件箱" {
		t.Fatalf("first item=%+v", listed.Items[0])
	}
}

func externalFolderListRequest(account externalIMAPAccountRecord, query string) *http.Request {
	req := httptest.NewRequest("GET", "/api/mail/external-accounts/"+account.ID+"/folders"+query, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", account.ID)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, route)
	return req.WithContext(context.WithValue(ctx, userContextKey, &User{ID: account.UserID}))
}

func BenchmarkExternalIMAPFolderCounts(b *testing.B) {
	a, account := seedExternalIMAPArchive(b)
	calls := countDeliverySQL(b, a)
	id, err := a.ensureFolder(b.Context(), account.MailboxID, "Archive")
	if err != nil {
		b.Fatal(err)
	}
	if err := a.saveExternalIMAPFolderState(b.Context(), account.ID, "Archive", id, 7, 10000, queueTimestamp(a.now())); err != nil {
		b.Fatal(err)
	}
	req := externalFolderListRequest(account, "")
	for _, mode := range []string{"archive", "all", "both"} {
		b.Run(mode, func(b *testing.B) {
			folders := []externalIMAPRemoteFolder{{Name: "Archive"}, {Name: "All Mail"}}
			if mode == "archive" {
				folders = folders[:1]
			} else if mode == "all" {
				folders = folders[1:]
			}
			a.saveExternalIMAPFolderSnapshot(b.Context(), account.ID, folders)
			calls.Store(0)
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				a.handleExternalIMAPFolders(rec, req)
				if rec.Code != 200 {
					b.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
			var reply struct{ Items []ExternalIMAPFolder }
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || len(reply.Items) != len(folders) {
				b.Fatalf("folders=%v err=%v", reply.Items, err)
			}
			for _, item := range reply.Items {
				if item.TotalCount == 0 || item.UnreadCount == 0 {
					b.Fatalf("missing counts: %+v", item)
				}
			}
		})
	}
}

func BenchmarkExternalIMAPFolderCountsWithHiddenMail(b *testing.B) {
	a, account := seedExternalIMAPArchive(b)
	ctx := b.Context()
	for _, name := range []string{"Archive", "Hidden archive"} {
		id, err := a.ensureFolder(ctx, account.MailboxID, name)
		if err != nil {
			b.Fatal(err)
		}
		if err := a.saveExternalIMAPFolderState(ctx, account.ID, name, id, 7, 10000, queueTimestamp(a.now())); err != nil {
			b.Fatal(err)
		}
		if name == "Hidden archive" {
			if _, err := a.db.ExecContext(ctx, "UPDATE external_imap_messages SET remote_folder=? WHERE account_id=? AND uid>10", name, account.ID); err != nil {
				b.Fatal(err)
			}
		}
		if _, err := a.db.ExecContext(ctx, "UPDATE messages SET folder_id=? WHERE id IN (SELECT local_message_id FROM external_imap_messages WHERE account_id=? AND remote_folder=?)", id, account.ID, name); err != nil {
			b.Fatal(err)
		}
	}
	a.saveExternalIMAPFolderSnapshot(ctx, account.ID, []externalIMAPRemoteFolder{{Name: "Archive"}, {Name: "Hidden archive"}})
	if err := a.replaceExternalIMAPHiddenFolders(ctx, account.ID, []string{"Hidden archive"}); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, "ANALYZE"); err != nil {
		b.Fatal(err)
	}
	calls := countDeliverySQL(b, a)
	for _, tc := range []struct {
		name, query string
		want        [][2]int
	}{
		{"visible", "", [][2]int{{10, 6}}},
		{"all", "?all=1", [][2]int{{10, 6}, {9990, 6660}}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := externalFolderListRequest(account, tc.query)
			calls.Store(0)
			var rec *httptest.ResponseRecorder
			for b.Loop() {
				rec = httptest.NewRecorder()
				a.handleExternalIMAPFolders(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
			var reply struct{ Items []ExternalIMAPFolder }
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || len(reply.Items) != len(tc.want) {
				b.Fatalf("folders=%v err=%v", reply.Items, err)
			}
			for i, item := range reply.Items {
				if got := [2]int{item.TotalCount, item.UnreadCount}; got != tc.want[i] || item.Hidden != (i == 1) {
					b.Fatalf("unexpected folder: %+v, want counts %v", item, tc.want[i])
				}
			}
		})
	}
}

func TestExternalIMAPMirrorFolderCountIndex(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 2)
	plan := adminDeliveryQueuePlan(t, a, externalIMAPMirrorFolderCountQuery(1), account.ID, account.MailboxID, "INBOX")
	if !strings.Contains(plan, "SEARCH em USING") || !strings.Contains(plan, "(account_id=? AND remote_folder=?)") {
		t.Fatalf("mirror count plan=%s", plan)
	}
}

func TestExternalIMAPCountsOnlyVisibleViews(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	id, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{1, 2})
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: id, UserID: user.ID}}
	if _, err := a.db.Exec("UPDATE messages SET is_read=1 WHERE id=?", ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 SELECT account_id,'All Mail',7,uid,local_message_id,created_at,updated_at FROM external_imap_messages WHERE account_id=?`, id); err != nil {
		t.Fatal(err)
	}
	a.saveExternalIMAPFolderSnapshot(t.Context(), id, []externalIMAPRemoteFolder{{Name: "INBOX"}, {Name: "All Mail"}})
	for _, tc := range []struct {
		hidden []string
		query  string
		want   int64
		count  int
	}{
		{[]string{"All Mail"}, "", 5, 1}, {[]string{"INBOX"}, "", 6, 1}, {[]string{"INBOX", "All Mail"}, "", 4, 0}, {[]string{"All Mail"}, "?all=1", 7, 2},
	} {
		if err := a.replaceExternalIMAPHiddenFolders(t.Context(), id, tc.hidden); err != nil {
			t.Fatal(err)
		}
		calls.Store(0)
		rec := httptest.NewRecorder()
		a.handleExternalIMAPFolders(rec, externalFolderListRequest(account, tc.query))
		var reply struct{ Items []ExternalIMAPFolder }
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != 200 || calls.Load() != tc.want || len(reply.Items) != tc.count {
			t.Fatalf("%+v sql=%d body=%s err=%v", tc, calls.Load(), rec.Body.String(), err)
		}
		for _, item := range reply.Items {
			if item.TotalCount != 2 || item.UnreadCount != 1 || item.Hidden != (tc.query != "" && item.Name == "All Mail") {
				t.Fatalf("%+v: %+v", tc, item)
			}
		}
	}
}

func BenchmarkExternalIMAPAllMailCounts(b *testing.B) {
	a, account := seedExternalIMAPArchive(b)
	calls := countDeliverySQL(b, a)
	for _, tc := range []struct {
		name  string
		count int
	}{{"dense", 10000}, {"sparse", 10}} {
		b.Run(tc.name, func(b *testing.B) {
			if _, err := a.db.Exec("DELETE FROM external_imap_messages WHERE account_id=? AND uid>?", account.ID, tc.count); err != nil {
				b.Fatal(err)
			}
			// benchSeed 每七封中有两封位于 Spam 或 Trash，每三封中有一封已读。
			wantTotal, wantUnread := 0, 0
			for i := range tc.count {
				if i%7 == 3 || i%7 == 4 {
					continue
				}
				wantTotal++
				if i%3 != 0 {
					wantUnread++
				}
			}
			calls.Store(0)
			for b.Loop() {
				total, unread, err := a.externalIMAPAllMailCounts(b.Context(), account, nil)
				if err != nil || total != wantTotal || unread != wantUnread {
					b.Fatalf("total=%d unread=%d err=%v", total, unread, err)
				}
			}
			b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
		})
	}
}

func TestExternalIMAPAllMailCountIndex(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 2)
	where, args, err := a.externalIMAPAllMailScope(t.Context(), account, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.Query("EXPLAIN QUERY PLAN "+externalIMAPAllMailCountSQL+where, append([]any{account.ID}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + " | "
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "idx_external_imap_account_local") || !strings.Contains(plan, "(id=?)") || strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("count plan=%s", plan)
	}
}
