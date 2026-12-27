package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestThreadDetailCountsOnlyReturnedMessages(t *testing.T) {
	a, accountID, mb, now := newExternalCountTestApp(t)
	inbox, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, subject := range []string{"first", "imported", "last"} {
		stamp := a.now().UTC()
		id, err := a.insertMessage(t.Context(), storedMessage{
			MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"),
			MessageID: "<" + subject + "@example.test>", Subject: subject,
			From: "sender@example.test", To: []string{mb.Address},
			SentAt: stamp, ReceivedAt: stamp, BodyText: "body",
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(`UPDATE messages SET thread_id='thread-detail', received_at=? WHERE id=?`, now, id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
        VALUES(?, 'Inbox', 1, 1, '<import@example.test>', ?, 0, ?, ?)`, accountID, ids[1], now, now); err != nil {
		t.Fatal(err)
	}
	req := withChiParam(benchHandlerReq(t, benchUser(t, a), "/api/mail/messages/"+ids[0]+"/thread"), "id", ids[0])
	rec := httptest.NewRecorder()
	a.handleMailMessageThread(rec, req)
	var page struct {
		Items []MailMessage `json:"items"`
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].ID != min(ids[0], ids[2]) || page.Items[1].ID != max(ids[0], ids[2]) {
		t.Fatalf("unexpected thread members or order: %+v", page.Items)
	}
	for _, item := range page.Items {
		if item.ThreadCount != len(page.Items) {
			t.Fatalf("thread count=%d, want %d", item.ThreadCount, len(page.Items))
		}
	}
}

func BenchmarkMailThreadDetail(b *testing.B) {
	a, _, _ := benchSeed(b, 500)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`UPDATE messages SET thread_id='long-thread' WHERE id LIKE 'bench-msg-%'`); err != nil {
		b.Fatal(err)
	}
	req := withChiParam(benchHandlerReq(b, benchUser(b, a), "/api/mail/messages/bench-msg-0/thread"), "id", "bench-msg-0")
	for b.Loop() {
		rec := httptest.NewRecorder()
		a.handleMailMessageThread(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatal(rec.Code)
		}
	}
}

func BenchmarkMessagePageThreadCounts(b *testing.B) {
	a, _, mb := benchSeed(b, 3000)
	user := benchUser(b, a)
	queries := countMailQueries(b, a)
	for _, tc := range []struct {
		name, thread string
		size         int
	}{{"distinct", "id", 1}, {"long", "'long-thread'", 3000}} {
		if _, err := a.db.Exec(`UPDATE messages SET thread_id=` + tc.thread + ` WHERE id LIKE 'bench-msg-%'`); err != nil {
			b.Fatal(err)
		}
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/mail/messages?before=2026-02-01&mailboxId="+mb)
			queries.Store(0)
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.handleMailMessages(rec, req)
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 30 || page.Items[0].ThreadCount != tc.size || page.Items[29].ThreadCount != tc.size {
					b.Fatalf("status=%d items=%d err=%v", rec.Code, len(page.Items), err)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestMessagePageThreadCountsSeparateMailboxesAndEmptyThreads(t *testing.T) {
	a, ctx, mb := benchSeed(t, 6)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'other',user_id,domain_id,'other','other@example.test',display_name,password_hash,created_at,updated_at FROM mailboxes WHERE id=?`, mb); err != nil {
		t.Fatal(err)
	}
	for i, box := range []string{mb, "other"} {
		inbox, err := a.ensureFolder(ctx, box, "Inbox")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec(`UPDATE messages SET mailbox_id=?,folder_id=?,thread_id=CASE WHEN id='bench-msg-5' THEN '' ELSE 'same' END WHERE id LIKE 'bench-msg-%' AND CAST(substr(id,11) AS INTEGER)%2=?`, box, inbox, i); err != nil {
			t.Fatal(err)
		}
	}
	req := benchHandlerReq(t, benchUser(t, a), "/api/mail/messages-all?before=2026-02-01")
	rec := httptest.NewRecorder()
	a.handleAllMailMessages(rec, req)
	var page mailMessagePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 6 {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body.String())
	}
	for i, msg := range page.Items {
		want := []int{0, 3, 2, 3, 2, 3}[i]
		if msg.ID != fmt.Sprintf("bench-msg-%d", 5-i) || msg.ThreadCount != want {
			t.Fatalf("row %d id=%s count=%d want %d", i, msg.ID, msg.ThreadCount, want)
		}
	}
}

func seedMixedThread(t *testing.T) (*App, string, string, *Mailbox) {
	t.Helper()
	a, first, mb, _ := newExternalCountTestApp(t)
	const second = "account_two"
	insertExternalIMAPPendingTestAccount(t, a, second, mb.UserID, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	for _, id := range []string{"local", "joint", "one", "two", "three"} {
		reconcileTestMessage(t, a, mb.ID, inbox, id)
	}
	for _, account := range []string{first, second} {
		reconcileTestState(t, a, account, "INBOX", inbox, 1)
		reconcileTestMapping(t, a, account, "INBOX", 1, 1, "joint")
	}
	reconcileTestMapping(t, a, first, "INBOX", 1, 2, "one")
	reconcileTestMapping(t, a, first, "Archive", 1, 12, "one")
	reconcileTestMapping(t, a, second, "INBOX", 1, 2, "two")
	reconcileTestMapping(t, a, second, "INBOX", 1, 3, "three")
	if _, err := a.db.Exec("UPDATE messages SET thread_id='same-account-test',is_starred=(id<>'mail_three'),subject=CASE WHEN id='mail_joint' THEN 'needle' ELSE 'other' END WHERE id IN ('mail_joint','mail_one','mail_two','mail_three','mail_local')"); err != nil {
		t.Fatal(err)
	}
	return a, first, second, mb
}

func TestExternalMessagePageThreadCountsUseRequestedAccount(t *testing.T) {
	a, first, second, _ := seedMixedThread(t)
	client := audit118Client(t, a)
	for account, want := range map[string]int{first: 2, second: 3} {
		page := getMailMessagePage(t, client, "/api/mail/external-accounts/"+account+"/messages?folder=INBOX&q=needle")
		if page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != "mail_joint" || page.Items[0].ThreadCount != want {
			t.Errorf("account=%s page=%+v want thread count %d", account, page, want)
		}
	}
}

func TestStarredPageGroupsByAccountSet(t *testing.T) {
	a, _, _, mb := seedMixedThread(t)
	client := audit118Client(t, a)
	for _, q := range []string{"", "&body=body"} {
		page := getMailMessagePage(t, client, "/api/mail/starred?mailboxId="+mb.ID+q)
		want := map[string]int{"mail_joint": 4, "mail_one": 2, "mail_two": 3, "mail_local": 1}
		if page.TotalCount != len(want) || len(page.Items) != len(want) {
			t.Fatalf("page=%+v", page)
		}
		for _, msg := range page.Items {
			if msg.ThreadCount != want[msg.ID] {
				t.Errorf("%s got %d want %d", msg.ID, msg.ThreadCount, want[msg.ID])
			}
			delete(want, msg.ID)
		}
	}
}

func TestLongThreadLabelsStayWithTheirMessages(t *testing.T) {
	a, ctx, mb := benchSeed(t, 1001)
	stopTestWorkers(a)
	if _, err := a.db.Exec("UPDATE messages SET thread_id='long-label-test' WHERE id LIKE 'bench-msg-%'"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"bench-msg-0": "start", "bench-msg-499": "before", "bench-msg-500": "after", "bench-msg-1000": "last"}
	for id, name := range want {
		label, err := a.ensureLabel(ctx, mb, name, "#2563eb")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES (?,?,?)", id, label.ID, queueTimestamp(a.now())); err != nil {
			t.Fatal(err)
		}
	}
	client := audit118Client(t, a)
	summary := getMailMessagePage(t, client, "/api/mail/threads?mailboxId="+mb+"&q=label:start")
	if len(summary.Items) != 1 || summary.Items[0].ID != "bench-msg-1000" || len(summary.Items[0].Labels) != 1 || summary.Items[0].Labels[0].Name != "last" {
		t.Errorf("latest representative lost its label or inherited a different label")
	}
	page := getMailMessagePage(t, client, "/api/mail/messages/bench-msg-500/thread")
	if len(page.Items) != 1001 {
		t.Fatalf("got %d messages", len(page.Items))
	}
	for _, msg := range page.Items {
		name, ok := want[msg.ID]
		if !ok && len(msg.Labels) != 0 || ok && (len(msg.Labels) != 1 || msg.Labels[0].Name != name) {
			t.Errorf("%s labels=%v want %q", msg.ID, msg.Labels, name)
		}
	}
}

func BenchmarkImportedThreadPage(b *testing.B) {
	a, _, mb := benchSeed(b, 3000)
	stopTestWorkers(a)
	user := benchUser(b, a)
	for _, q := range []string{
		`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
  SELECT 'import',user_id,id,'bench','imap.example.test',993,'tls','remote','ciphertext','local',0,1,'idle','','' FROM mailboxes ORDER BY created_at LIMIT 1`,
		`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
  SELECT 'import','INBOX',1,rowid,message_id,id,0,'','' FROM messages WHERE id LIKE 'bench-msg-%'`,
		`ANALYZE`,
	} {
		if _, err := a.db.Exec(q); err != nil {
			b.Fatal(err)
		}
	}
	access := &mailboxReadAccess{Mailbox: &Mailbox{ID: mb}, Owner: true}
	queries := countMailQueries(b, a)
	for _, tc := range []struct {
		name, thread string
		size         int
	}{{"distinct", "id", 1}, {"long", "'long-thread'", 3000}} {
		if _, err := a.db.Exec(`UPDATE messages SET thread_id=` + tc.thread + ` WHERE id LIKE 'bench-msg-%'`); err != nil {
			b.Fatal(err)
		}
		for _, view := range []string{"account", "starred"} {
			b.Run(tc.name+"/"+view, func(b *testing.B) {
				req := benchHandlerReq(b, user, "/api/mail/messages?mailboxId="+mb+"&body=body")
				queries.Store(0)
				for b.Loop() {
					rec := httptest.NewRecorder()
					if view == "starred" {
						a.handleStarredMessages(rec, req)
					} else {
						a.respondMailMessageListInternal(rec, req, access, `m.mailbox_id=? AND EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id AND em.account_id=?)`, []any{mb, "import"}, true, "import")
					}
					var page mailMessagePage
					if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 30 || page.Items[0].ThreadCount != tc.size {
						b.Fatalf("status=%d items=%d err=%v", rec.Code, len(page.Items), err)
					}
				}
				b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
			})
		}
	}
}

func TestSharedStarredSearchPageCountsOnlyVisibleSources(t *testing.T) {
	a, _, second, mb := seedMixedThread(t)
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('guest','guest@example.test','Guest','user','','','')`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO mailbox_shares(id,mailbox_id,owner_user_id,shared_with_user_id,scope,include_starred,created_at,updated_at) VALUES('shared',?,?,'guest','custom',1,'','')`, mb.ID, mb.UserID); err != nil {
		t.Fatal(err)
	}
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	// mail_three belongs to the second account but is neither starred nor shared.
	want := map[string]int{"mail_joint": 23, "mail_one": 2, "mail_two": 22, "mail_local": 1}
	for i := range 20 {
		id := fmt.Sprintf("shared-%d", i)
		reconcileTestMessage(t, a, mb.ID, inbox, id)
		reconcileTestMapping(t, a, second, "INBOX", 1, uint32(10+i), id)
		want["mail_"+id] = 22
	}
	if _, err := a.db.Exec(`UPDATE messages SET thread_id='same-account-test',is_starred=1 WHERE mailbox_id=? AND id LIKE 'mail_shared-%'`, mb.ID); err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	cursor := ""
	for _, size := range []int{20, 4} {
		req := benchHandlerReq(t, &User{ID: "guest"}, "/api/mail/starred?mailboxId="+mb.ID+"&limit=20&body=body&cursor="+cursor)
		access, err := a.mailboxReadAccessForRequest(req)
		if err != nil || access.Owner || !access.IncludeStarred {
			t.Fatalf("share=%+v err=%v", access, err)
		}
		queries.Store(0)
		rec := httptest.NewRecorder()
		a.respondMailMessageListInternal(rec, req, access, `m.mailbox_id=? AND m.is_starred=1`, []any{mb.ID}, true, "")
		var page mailMessagePage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.TotalCount != 24 || len(page.Items) != size || queries.Load() != 2 {
			t.Fatalf("status=%d total=%d items=%d queries=%d err=%v", rec.Code, page.TotalCount, len(page.Items), queries.Load(), err)
		}
		for _, msg := range page.Items {
			if count, ok := want[msg.ID]; !ok || msg.ThreadCount != count {
				t.Errorf("%s got %d want %d", msg.ID, msg.ThreadCount, count)
			}
			delete(want, msg.ID)
		}
		cursor = page.NextCursor
	}
	if cursor != "" || len(want) != 0 {
		t.Errorf("cursor=%q missing=%v", cursor, want)
	}
}

func TestThreadSearchKeepsMessagesWithoutUsableHeaderIDsSeparate(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	client := audit118Client(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	want := map[string]bool{}
	for _, header := range []string{"", "<no-domain>", "<no-domain>", "<@>", "<@>", "<a@b@c>", "<a b@example.test>", "<ab@example.test", "<<ab@example.test>>"} {
		id := insertSearchProbeMessage(t, a, mb.ID, inbox, header, "orphan-probe", nil, nil)
		want[id] = true
	}
	page := getMailMessagePage(t, client, "/api/mail/threads?mailboxId="+mb.ID+"&q=orphan-probe")
	for _, msg := range page.Items {
		if !want[msg.ID] || msg.ThreadID != msg.ID || msg.ThreadCount != 1 {
			t.Fatalf("unexpected thread: id=%q thread=%q count=%d", msg.ID, msg.ThreadID, msg.ThreadCount)
		}
		delete(want, msg.ID)
	}
	if len(want) != 0 {
		t.Fatalf("missing threads: %v", want)
	}
}

func TestDraftReplyEditsMoveBetweenThreads(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	inbox := reconcileTestFolder(t, a, draft.MailboxID, "Inbox", "inbox")
	parent := insertSearchProbeMessage(t, a, draft.MailboxID, inbox, "<parent@example.test>", "parent", nil, nil)
	if _, err := a.db.Exec("UPDATE messages SET thread_id='root@example.test' WHERE id=?", parent); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		reply, refs, thread string
		count               int
	}{
		{"<parent@example.test>", "<other@example.test>", "root@example.test", 2},
		{"", "<unseen@example.test>", "unseen@example.test", 1},
		{"", "", normalizeMessageID(draft.MessageID), 1},
	} {
		var saved MailMessage
		code := client.do("POST", "/api/mail/drafts/"+draft.ID, map[string]any{"mailboxId": draft.MailboxID, "subject": "reply edit", "text": "text", "inReplyTo": tc.reply, "references": tc.refs}, &saved)
		if code != http.StatusOK || saved.ThreadID != tc.thread {
			t.Fatalf("status=%d thread=%q, want %q", code, saved.ThreadID, tc.thread)
		}
		page := getMailMessagePage(t, client, "/api/mail/messages/"+draft.ID+"/thread")
		if len(page.Items) != tc.count || !mailPageContains(page.Items, draft.ID) || mailPageContains(page.Items, parent) != (tc.count == 2) {
			t.Fatalf("thread %q: unexpected members %+v", tc.thread, page.Items)
		}
	}
}

func TestThreadDetailMatchesPreserveVisibleContext(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	stamp := a.now().UTC()
	var ids []string
	for i, subject := range []string{"First quote", "Other", "Re: quote", "Latest reply", "Imported quote"} {
		id, err := a.insertMessage(t.Context(), storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<" + newID("detail") + "@example.test>", ThreadID: "detail-search", Subject: subject, From: "supplier@example.test", To: []string{mb.Address}, SentAt: stamp, ReceivedAt: stamp.Add(time.Duration(i) * time.Minute), IsRead: i == 0, BodyText: "notes"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	insertExternalIMAPPendingTestAccount(t, a, "details_import", mb.UserID, mb.ID)
	if _, err := a.db.Exec(`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at) VALUES('details_import','INBOX',1,1,'',?,0,'','')`, ids[4]); err != nil {
		t.Fatal(err)
	}
	path := "/api/mail/messages/" + ids[3] + "/thread"
	check := func(query string, wantItems, wantMatches []string) {
		t.Helper()
		var res struct {
			Items             []MailMessage
			MatchedMessageIDs []string `json:"matchedMessageIds"`
		}
		if code := client.do("GET", path+query, nil, &res); code != http.StatusOK {
			t.Fatalf("%s status=%d", query, code)
		}
		assertMailMessageIDs(t, res.Items, wantItems)
		if (res.MatchedMessageIDs == nil) != (wantMatches == nil) || !slices.Equal(res.MatchedMessageIDs, wantMatches) {
			t.Fatalf("%s got matches=%#v want=%#v", query, res.MatchedMessageIDs, wantMatches)
		}
		for _, item := range res.Items {
			if item.ThreadID != "" && item.ThreadCount != len(wantItems) {
				t.Errorf("%s count=%d", item.ID, item.ThreadCount)
			}
		}
	}
	check("", ids[:4], nil)
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		check("?q=quote&participant=supplier", ids[:4], []string{ids[0], ids[2]})
		check("?filter=unread&subject=quote", ids[:4], []string{ids[2]})
		check("?q=imported", ids[:4], []string{})
	}
	if code := client.do("GET", path+"?before=bad-date", nil, nil); code != http.StatusBadRequest {
		t.Errorf("invalid date status=%d", code)
	}
	if state, err := a.maildirMessageState(t.Context(), ids[3]); err != nil || state.IsRead {
		t.Fatalf("view marked message read: %+v err=%v", state, err)
	}
	// Empty legacy thread IDs must not group unrelated messages.
	if _, err := a.db.Exec("UPDATE messages SET thread_id='' WHERE thread_id='detail-search'"); err != nil {
		t.Fatal(err)
	}
	check("?q=quote", ids[3:4], []string{})
	check("?subject=latest", ids[3:4], ids[3:4])
}

func TestThreadDetailUnreadNavigation(t *testing.T) {
	a, _, _, mb := seedMixedThread(t)
	client := audit118Client(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	for _, id := range []string{"b", "a", "latest"} {
		reconcileTestMessage(t, a, mb.ID, inbox, id)
	}
	// Imported copies come first. The two local unread messages tie on time.
	if _, err := a.db.Exec(`UPDATE messages SET thread_id='same-account-test',
		received_at=CASE id WHEN 'mail_latest' THEN '2026-01-03T00:00:00Z'
		WHEN 'mail_a' THEN '2026-01-02T00:00:00Z' WHEN 'mail_b' THEN '2026-01-02T00:00:00Z'
		ELSE '2026-01-01T00:00:00Z' END, is_read=(id IN ('mail_local','mail_latest'))
		WHERE mailbox_id=? AND (thread_id='same-account-test' OR id IN ('mail_a','mail_b','mail_latest'))`, mb.ID); err != nil {
		t.Fatal(err)
	}
	check := func(query string, wantCount int, wantFirst string) {
		t.Helper()
		var res struct {
			UnreadCount *int    `json:"unreadCount"`
			First       *string `json:"firstUnreadMessageId"`
		}
		code := client.do("GET", "/api/mail/messages/mail_latest/thread"+query, nil, &res)
		if code != http.StatusOK || res.UnreadCount == nil || res.First == nil {
			t.Fatalf("status=%d missing unread metadata %+v", code, res)
		}
		if *res.UnreadCount != wantCount || *res.First != wantFirst {
			t.Fatalf("%s got (%d,%q), want (%d,%q)", query, *res.UnreadCount, *res.First, wantCount, wantFirst)
		}
	}
	check("", 2, "mail_a")
	check("?q=is:read", 2, "mail_a")
	if _, err := a.db.Exec(`UPDATE messages SET is_read=1 WHERE id IN ('mail_a','mail_b')`); err != nil {
		t.Fatal(err)
	}
	check("", 0, "")
	if _, err := a.db.Exec(`UPDATE messages SET thread_id='',is_read=0 WHERE thread_id='same-account-test'`); err != nil {
		t.Fatal(err)
	}
	check("", 1, "mail_latest")
	check("?q=is:read", 1, "mail_latest")
}
