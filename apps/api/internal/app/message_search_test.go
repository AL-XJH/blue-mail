package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestMessageSearchFTSBackfillAndTriggers(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	if !a.messageSearchFTS {
		t.Fatal("message FTS was not enabled by the bundled SQLite driver")
	}

	for _, stmt := range []string{
		`DROP TRIGGER messages_fts_ai`,
		`DROP TRIGGER messages_fts_ad`,
		`DROP TRIGGER messages_fts_au`,
		`DROP TABLE messages_fts`,
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	a.messageSearchFTS = false
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "Search")
	if err != nil {
		t.Fatal(err)
	}
	messageID := insertSearchTestMessage(t, a, mailbox, folderID, "historical-backfill-needle")

	if err := a.ensureMessageSearchFTS(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, messageID, "backfill-needle", true)

	if _, err := a.db.Exec(`UPDATE messages SET snippet=?,body_text=? WHERE id=?`, "updated-trigger-needle", "updated-trigger-needle", messageID); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, messageID, "backfill-needle", false)
	assertFTSMessageMatch(t, a, messageID, "trigger-needle", true)

	if _, err := a.db.Exec(`DELETE FROM messages WHERE id=?`, messageID); err != nil {
		t.Fatal(err)
	}
	assertFTSMessageMatch(t, a, messageID, "trigger-needle", false)

	var legacyIndexCount int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_messages_search'`).Scan(&legacyIndexCount); err != nil {
		t.Fatal(err)
	}
	if legacyIndexCount != 0 {
		t.Fatal("legacy message search index was not removed")
	}
}

func TestMessageSearchFTSAcrossAPIs(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	server := httptest.NewServer(a.Router())
	defer server.Close()
	client := &testClient{t: t, server: server}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "Search")
	if err != nil {
		t.Fatal(err)
	}
	ftsID := insertSearchTestMessage(t, a, mailbox, folderID, `prefix Alpha-42 "quoted" suffix`)
	shortID := insertSearchTestMessage(t, a, mailbox, folderID, "这是蓝琴邮箱正文")

	assertSearchResult(t, client, "/api/mail/messages?folder=Search&q="+url.QueryEscape("alpha-42"), ftsID)
	assertSearchResult(t, client, "/api/mail/messages?folder=Search&q="+url.QueryEscape(`Alpha-42 "quoted"`), ftsID)
	assertSearchResult(t, client, "/api/mail/messages?folder=Search&q="+url.QueryEscape("蓝琴"), shortID)
	assertSearchResult(t, client, "/api/mail/messages?folder=Search&q="+url.QueryEscape("琴邮箱"), shortID)

	token := createTestAPIToken(t, client, "message-search")
	openClient := &testClient{t: t, server: server, bearer: token}
	assertSearchResult(t, openClient, "/api/open/mailboxes/"+url.PathEscape(mailbox.ID)+"/messages?folder=Search&q="+url.QueryEscape("Alpha-42"), ftsID)
	assertSearchResult(t, client, "/api/admin/messages?mailboxId="+url.QueryEscape(mailbox.ID)+"&q="+url.QueryEscape("Alpha-42"), ftsID)

	var byMailbox mailMessagePage
	if code := client.do("GET", "/api/admin/messages?mailboxId="+url.QueryEscape(mailbox.ID)+"&q="+url.QueryEscape(mailbox.Address), nil, &byMailbox); code != http.StatusOK {
		t.Fatalf("admin mailbox search code=%d", code)
	}
	if !mailPageContains(byMailbox.Items, ftsID) || !mailPageContains(byMailbox.Items, shortID) {
		t.Fatalf("admin mailbox address search omitted messages: %+v", byMailbox.Items)
	}
}

func TestMessageSearchQueryPlanUsesFTS(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	rows, err := a.db.Query(`EXPLAIN QUERY PLAN SELECT m.id FROM messages m
		WHERE m.mailbox_id=? AND m.rowid IN (
			SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?
		)`, "mb_test", messageFTSLiteralQuery("performance", webmailSearchColumns))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plans []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plans = append(plans, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plans, "\n"), "messages_fts VIRTUAL TABLE") {
		t.Fatalf("query plan does not use messages_fts: %v", plans)
	}
}

func TestMessageSearchFTSLiteralQueryEscapesSyntax(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	for _, query := range []string{`"""`, `alpha OR beta`, `{subject} : alpha`, `NEAR(alpha beta)`, `"unterminated`} {
		var count int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH ?`, messageFTSLiteralQuery(query, webmailSearchColumns)).Scan(&count); err != nil {
			t.Fatalf("literal FTS query %q failed: %v", query, err)
		}
	}
}

// R3-275：夹一个短词不能把整条查询降级为连续短语。Q3 与 report 分处
// 不同位置时，长词仍应通过 FTS 的 AND 语义匹配。
func TestMessageFTSMixedShortAndLongTermsKeepSeparateTerms(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	if !a.messageSearchFTS {
		t.Skip("SQLite build has no FTS5")
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folderID, err := a.ensureFolder(context.Background(), mailbox.ID, "Search")
	if err != nil {
		t.Fatal(err)
	}
	messageID := insertSearchTestMessage(t, a, mailbox, folderID, "Q3 planning notes and a separate report")

	if !a.canUseMessageFTS("Q3 report") {
		t.Fatal("mixed short/long query should use FTS for the long term")
	}
	if a.canUseMessageFTS("Q3") {
		t.Fatal("short-only query should use the LIKE fallback")
	}
	if got := messageFTSLiteralQuery("Q3 report", "subject"); got != `{subject} : "report"` {
		t.Fatalf("mixed query=%q", got)
	}
	assertFTSMessageMatch(t, a, messageID, "Q3 report", true)
}

func insertSearchTestMessage(t *testing.T, a *App, mailbox *Mailbox, folderID, body string) string {
	t.Helper()
	now := time.Date(2026, time.February, 3, 4, 5, 6, 0, time.UTC)
	id, err := a.insertMessage(context.Background(), storedMessage{
		MailboxID:  mailbox.ID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  "<" + newID("search") + "@example.test>",
		Subject:    "search test",
		From:       "sender@example.test",
		To:         []string{mailbox.Address},
		SentAt:     now,
		ReceivedAt: now,
		Snippet:    body,
		BodyText:   body,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func assertFTSMessageMatch(t *testing.T, a *App, messageID, query string, want bool) {
	t.Helper()
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages_fts WHERE rowid=(SELECT rowid FROM messages WHERE id=?) AND messages_fts MATCH ?`, messageID, messageFTSLiteralQuery(query, webmailSearchColumns)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if got := count > 0; got != want {
		t.Fatalf("FTS match for message=%s query=%q is %v, want %v", messageID, query, got, want)
	}
}

func assertSearchResult(t *testing.T, client *testClient, path, messageID string) {
	t.Helper()
	var page mailMessagePage
	if code := client.do("GET", path, nil, &page); code != http.StatusOK {
		t.Fatalf("GET %s code=%d", path, code)
	}
	if !mailPageContains(page.Items, messageID) {
		t.Fatalf("GET %s did not return message %s: %+v", path, messageID, page.Items)
	}
}

func mailPageContains(items []MailMessage, messageID string) bool {
	for _, item := range items {
		if item.ID == messageID {
			return true
		}
	}
	return false
}

func TestMessageSearchHidesRestrictedAttachmentNames(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	domainID := mustDefaultDomainID(t, a)
	mb := createTestMailbox(t, admin, domainID, "search-owner", "Search owner", "Password123!", nil)
	guest := createTestMailbox(t, admin, domainID, "search-guest", "Search guest", "Password123!", nil)
	inbox, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id := insertSearchProbeMessage(t, a, mb.ID, inbox, "<hidden-file@example.test>", "visible subject", []string{"a&b@example.test"}, []AttachmentInput{
		{Filename: "logo.png", ContentType: "image/png", ContentID: "logo@example.test", ContentBase64: "YQ=="},
		{Filename: "zz-private.pdf", ContentType: "application/pdf", ContentBase64: "cGRm"},
		{Filename: "date.ics", ContentType: "text/calendar", ContentBase64: "YQ=="},
		{Filename: "card.vcf", ContentType: "application/octet-stream", ContentBase64: "YQ=="},
		{Filename: "note.eml", ContentType: "message/rfc822", ContentBase64: "YQ=="},
		{Filename: "diagnostic.txt", ContentType: "message/delivery-status", ContentBase64: "YQ=="},
	})
	owner := loginAs(t, ts, mb.Address, "Password123!")
	if code := owner.do("POST", "/api/me/mailbox-shares", map[string]any{"mailboxId": mb.ID, "sharedWithUserId": guest.UserID, "scope": "all", "allowAttachments": false}, nil); code != http.StatusCreated {
		t.Fatalf("share code=%d", code)
	}
	reader := loginAs(t, ts, guest.Address, "Password123!")
	base := "/api/mail/messages?mailboxId=" + mb.ID + "&"
	assertSearchResult(t, reader, base+"q=visible", id)
	assertSearchResult(t, reader, base+"q=subject+visible", id)
	assertSearchResult(t, reader, base+"q=visible+a%26b", id)
	assertSearchResult(t, reader, base+"q=visible+-filename%3Aprivate", id)
	assertSearchResult(t, reader, base+"q="+url.QueryEscape("{subject:visible filename:private}"), id)
	assertSearchResult(t, reader, base+"q="+url.QueryEscape("-{subject:absent filename:private}"), id)
	assertSearchResult(t, reader, base+"q=visible+-filetype%3Apdf", id)
	assertSearchResult(t, reader, base+"q=visible+-mime:application/*", id)
	assertSearchResult(t, reader, base+"q=visible+-has:report+-has:delivery-report+-has:calendar+-has:contact+-has:eml+-has:file+-has:inline-image", id)
	assertSearchResult(t, reader, base+"q=visible+-attachment-larger:1+-attachment-smaller:2", id)
	assertSearchResult(t, reader, base+"q=visible+-attachmentLarger:1+-attachmentSmaller:2", id)
	for _, query := range []string{"q=" + url.QueryEscape("{subject:absent filename:private}"), "q=has:report", "q=has:delivery-report", "q=has:file", "q=has:inline-image", "q=attachment-larger:2", "q=attachmentLarger:2", "attachmentSmaller=2", "q=has:calendar", "q=has:contact", "q=has:eml", "q=private", "q=zz", "filetype=pdf", "q=filetype%3Apdf", "mime=application/pdf", "q=mime:application/*", "attachment=private", "q=filename%3Aprivate", "q=visible+private", "q=subject+zz"} {
		assertSearchResult(t, owner, base+query, id)
		var page mailMessagePage
		if code := reader.do("GET", base+query, nil, &page); code != http.StatusOK || page.TotalCount != 0 || len(page.Items) != 0 {
			t.Errorf("%s code=%d total=%d items=%d", query, code, page.TotalCount, len(page.Items))
		}
	}
}

func TestMessageSearchCountsOnlyWhenPageIsIncomplete(t *testing.T) {
	a, _, mb := benchSeed(t, 31)
	user := benchUser(t, a)
	queries := countMailQueries(t, a)
	cursor := encodeMessageListCursor(time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC), "bench-msg-1")
	for _, tc := range []struct {
		name, params string
		size, total  int
		wantQueries  int64
	}{
		{"empty", "q=absent", 0, 0, 1},
		{"single", "subject=subject+29", 1, 1, 2},
		{"overflow", "limit=30&subject=subject&before=2026-01-02", 30, 31, 3},
		{"continuation", "cursor=" + cursor, 1, 31, 3},
		{"legacy past end", "cursor=40", 0, 31, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := tc.params
			rec := httptest.NewRecorder()
			req := benchHandlerReq(t, user, "/api/mail/messages?"+params)
			queries.Store(0)
			a.respondMailMessageList(rec, req, nil, "m.mailbox_id=? AND m.id LIKE 'bench-msg-%'", []any{mb})
			var page mailMessagePage
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.TotalCount != tc.total || len(page.Items) != tc.size {
				t.Fatalf("%d %v total=%d size=%d", rec.Code, err, page.TotalCount, len(page.Items))
			}
			if n := queries.Load(); n != tc.wantQueries {
				t.Fatalf("queries %d, want %d", n, tc.wantQueries)
			}
		})
	}
}

func BenchmarkSearchNoMatches(b *testing.B) {
	a, _, mb := benchSeed(b, 2000)
	user := benchUser(b, a)
	queries := countMailQueries(b, a)
	req := benchHandlerReq(b, user, "/api/mail/messages?q=zz")
	for b.Loop() {
		rec := httptest.NewRecorder()
		a.respondMailMessageList(rec, req, nil, "m.mailbox_id=?", []any{mb})
		if rec.Code != 200 {
			b.Fatal(rec.Code)
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestWebmailSearchRequiresEveryTermAcrossBodyAndFiles(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox, err := a.ensureFolder(t.Context(), mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	want := insertSearchProbeMessage(t, a, mb.ID, inbox, "<q3@example.test>", "Q3 预算 report", nil, []AttachmentInput{{Filename: "annual metrics.pdf", ContentBase64: "YQ=="}})
	insertSearchProbeMessage(t, a, mb.ID, inbox, "<q4@example.test>", "Q4 预算 report", nil, nil)
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		for _, q := range []string{"Q3 report", "预算 Q3", `"Q3"`, `"annual metrics"`, "report metrics", "Q3 预算 annual"} {
			var page mailMessagePage
			code := client.do("GET", "/api/mail/messages?mailboxId="+mb.ID+"&q="+url.QueryEscape(q), nil, &page)
			if code != 200 || len(page.Items) != 1 || page.Items[0].ID != want || page.TotalCount != 1 {
				t.Errorf("fts=%v query=%q code=%d result count=%d", fts, q, code, page.TotalCount)
			}
		}
	}
}

func BenchmarkWebmailSearchTerms(b *testing.B) {
	a, _, mb := benchSeed(b, 5000)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) SELECT 'att-'||id,id,'annual-report.pdf','application/pdf',42,'','' FROM messages WHERE id LIKE 'bench-msg-%0'`); err != nil {
		b.Fatal(err)
	}
	user := benchUser(b, a)
	queries := countMailQueries(b, a)
	for _, tc := range []struct {
		name, q string
		hidden  bool
		want    int
	}{
		{"body", "subject sender", false, 5000},
		{"attachment", "subject annual", false, 500},
		{"mixed", "zz subject", false, 0},
		{"selective", "zz uncommon", false, 0},
		{"restricted", "sender subject", true, 5000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/mail/messages?q="+url.QueryEscape(tc.q))
			var access *mailboxReadAccess
			if tc.hidden {
				access = &mailboxReadAccess{Mailbox: &Mailbox{ID: mb}, Scope: "all"}
			}
			queries.Store(0)
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.respondMailMessageList(rec, req, access, "m.mailbox_id=?", []any{mb})
				var result struct{ TotalCount int }
				if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.TotalCount != tc.want {
					b.Fatalf("code=%d count=%d err=%v", rec.Code, result.TotalCount, err)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func messageSearchPlan(t *testing.T, a *App, mb, clause string, args []any) string {
	t.Helper()
	rows, err := a.db.Query(`EXPLAIN QUERY PLAN SELECT m.id FROM messages m WHERE m.mailbox_id=?`+clause+` ORDER BY m.received_at DESC,m.id DESC LIMIT 31`, append([]any{mb}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, " | ")
}

func TestWebmailSearchPlan(t *testing.T) {
	a, _, mb := benchSeed(t, 120)
	stopTestWorkers(a)
	for _, searchAttachments := range []bool{true, false} {
		clause, args, _, err := a.webmailSearchFilter("zz uncommon", &mailboxReadAccess{Scope: "all", AllowAttachments: searchAttachments}, a.now())
		if err != nil {
			t.Fatal(err)
		}
		joined := messageSearchPlan(t, a, mb, clause, args)
		if !strings.Contains(joined, "messages_fts VIRTUAL TABLE") || strings.Contains(joined, "SCAN am ") || strings.Contains(joined, "UNION USING TEMP B-TREE") {
			t.Fatalf("attachments=%v, unexpected query plan: %s", searchAttachments, joined)
		}
	}
}

func TestWebmailSearchSharesMatchesAcrossPagesAndCount(t *testing.T) {
	a, _, mb := benchSeed(t, 41)
	user := benchUser(t, a)
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
 SELECT 'att-'||id,id,'archive.pdf','application/pdf',42,'','' FROM messages WHERE id LIKE 'bench-msg-%'`); err != nil {
		t.Fatal(err)
	}
	queries := countMailQueries(t, a)
	read := func(cursor string, access *mailboxReadAccess, wantQueries int64) mailMessagePage {
		t.Helper()
		req := benchHandlerReq(t, user, "/api/mail/messages?q=subject+archive&limit=20&cursor="+cursor)
		rec := httptest.NewRecorder()
		queries.Store(0)
		a.respondMailMessageList(rec, req, access, "m.mailbox_id=? AND m.id<>'bench-msg-0'", []any{mb})
		var page mailMessagePage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || queries.Load() != wantQueries {
			t.Fatalf("code=%d queries=%d err=%v", rec.Code, queries.Load(), err)
		}
		return page
	}
	first := read("", nil, 2)
	if first.TotalCount != 40 || len(first.Items) != 20 || first.NextCursor == "" || first.Items[0].ID != "bench-msg-40" || first.Items[19].ID != "bench-msg-21" {
		t.Fatalf("first size=%d total=%d", len(first.Items), first.TotalCount)
	}
	for _, cursor := range []string{first.NextCursor, "20"} {
		last := read(cursor, nil, 2)
		if last.TotalCount != 40 || len(last.Items) != 20 || last.NextCursor != "" || last.Items[0].ID != "bench-msg-20" || last.Items[19].ID != "bench-msg-1" {
			t.Fatalf("last size=%d total=%d", len(last.Items), last.TotalCount)
		}
	}
	pastEnd := encodeMessageListCursor(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "old")
	for _, cursor := range []string{"40", pastEnd} {
		if page := read(cursor, nil, 1); page.TotalCount != 40 || page.Items == nil || len(page.Items) != 0 || page.NextCursor != "" {
			t.Fatalf("past end: %+v", page)
		}
	}
	if page := read(pastEnd, &mailboxReadAccess{Mailbox: &Mailbox{ID: mb}, Scope: "all"}, 1); page.TotalCount != 0 || len(page.Items) != 0 {
		t.Fatal("hidden attachments contributed to empty page count")
	}

	if page := read("", &mailboxReadAccess{Mailbox: &Mailbox{ID: mb}, Scope: "all"}, 1); page.TotalCount != 0 || len(page.Items) != 0 {
		t.Fatal("hidden attachment matched")
	}
}

func TestWebmailSearchQuotedPhrasePreservesInternalWhitespace(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	want := insertSearchProbeMessage(t, a, mb.ID, inbox, "<double@example.test>", "annual  metrics", nil, nil)
	insertSearchProbeMessage(t, a, mb.ID, inbox, "<single@example.test>", "annual metrics", nil, nil)
	file := insertSearchProbeMessage(t, a, mb.ID, inbox, "<file@example.test>", "other", nil, []AttachmentInput{{Filename: "annual  metrics.pdf", ContentBase64: "YQ=="}})
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&q="+url.QueryEscape(`"annual  metrics"`))
		if page.TotalCount != 2 || !mailPageContains(page.Items, want) || !mailPageContains(page.Items, file) {
			t.Errorf("fts=%v count=%d matched subject=%t file=%t", fts, page.TotalCount, mailPageContains(page.Items, want), mailPageContains(page.Items, file))
		}
	}
}

func TestWebmailSearchOperatorsInMessagesAndThreads(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	first := insertSearchProbeMessage(t, a, mb.ID, inbox, "<first@example.test>", "Annual Report Q3", []string{"finance@example.test"}, []AttachmentInput{{Filename: "budget_100%.pdf", ContentBase64: "YQ=="}})
	last := insertSearchProbeMessage(t, a, mb.ID, inbox, "<last@example.test>", "Re: Annual Report Q3", nil, nil)
	other := insertSearchProbeMessage(t, a, mb.ID, inbox, "<other@example.test>", "from:billing tag:urgent -unknown:tag -is:read -42 -x -before:bad", nil, []AttachmentInput{{Filename: "budgetX1000.pdf", ContentBase64: "YQ=="}})
	if _, err := a.db.Exec("UPDATE messages SET thread_id='annual-thread',is_starred=1,is_read=0,from_name='Finance Team',received_at='2026-02-01T00:00:00.000000000Z' WHERE id=?", first); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET thread_id='annual-thread',is_read=1,received_at='2026-02-02T00:00:00.000000000Z' WHERE id=?", last); err != nil {
		t.Fatal(err)
	}
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		for _, tc := range []struct{ query, extra, expected string }{
			{"FROM:\"Finance Team\" to:finance subject:\"Annual Report\" is:unread is:starred has:attachment Q3 synthetic", "", first},
			{"filename:budget_100%", "", first},
			{"subject:annual is:read is:unstarred", "", last},
			{`subject:annual -from:"Finance Team"`, "", last},
			{"annual -IS:read -filename:other", "", first},
			// Scope broad exclusions to the probes so the seeded welcome message does not match.
			{"synthetic -has:attachment", "", last},
			{"synthetic -filename:budget_100% -subject:annual", "", other},
			{"-after:2026-02-02 subject:annual", "", first},
			{"-is:read is:read", "", ""},
			{"-unknown:tag", "", other},
			{"-42", "", other},
			{"-x", "", other},
			{"-before:bad", "", other},
			{`"-is:read"`, "", other},
			{"subject:annual is:read", "&filter=unread", ""},
			{"subject:annual subject:absent", "", ""},
			{"from:billing", "", ""},
			{"\"from:billing\" tag:urgent", "", other},
			{"subject:annual after:2026-02-01 before:2026-02-02", "", first},
		} {
			for _, endpoint := range []string{"messages", "threads"} {
				path := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&q=" + url.QueryEscape(tc.query) + tc.extra
				page := getMailMessagePage(t, client, path)
				want := tc.expected
				if endpoint == "threads" && want == first {
					want = last
				}
				if want == "" && len(page.Items) != 0 || want != "" && (len(page.Items) != 1 || page.Items[0].ID != want) || endpoint == "messages" && page.TotalCount != len(page.Items) {
					t.Errorf("fts=%t endpoint=%s query=%q matched %d, want %q", fts, endpoint, tc.query, len(page.Items), want)
				}
			}
		}
	}
}

func TestWebmailSearchRejectsInvalidFieldPatterns(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	user := benchUser(t, a)
	folder := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insertSearchProbeMessage(t, a, mb.ID, folder, "<pattern@example.test>", "invoice", nil, nil)
	for _, endpoint := range []string{"messages", "threads"} {
		for _, tc := range []struct{ field, value string }{
			{"cc", "cc\x00hidden"}, {"bcc", "bcc\x00hidden"}, {"body", "body\x00hidden"},
			{"subject", "invoice\x00hidden"}, {"from", "sender\x00hidden"}, {"to", "admin\x00hidden"}, {"attachment", "invoice\x00hidden"},
			{"participant", strings.Repeat("&", 8000)}, {"q", "-participant:" + strings.Repeat("&", 8000)},
			{"to", strings.Repeat("&", 8000)}, {"q", "-to:" + strings.Repeat("&", 8000)},
			{"cc", strings.Repeat("&", 8000)}, {"q", "-bcc:" + strings.Repeat("&", 8000)},
			{"subject", strings.Repeat("_", 26000)}, {"q", "subject:" + strings.Repeat("%", 26000)}, {"q", string([]byte{0xff, 0xfe})},
		} {
			req := benchHandlerReq(t, user, "/api/mail/"+endpoint+"?mailboxId="+mb.ID+"&"+tc.field+"="+url.QueryEscape(tc.value))
			rec := httptest.NewRecorder()
			if endpoint == "threads" {
				a.handleMailThreads(rec, req)
			} else {
				a.handleMailMessages(rec, req)
			}
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s (%d bytes) status=%d", endpoint, tc.field, len(tc.value), rec.Code)
			}
		}
	}
}

func TestWebmailSearchUsesOnlyVisibleLabels(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	domain := mustDefaultDomainID(t, a)
	mb := createTestMailbox(t, admin, domain, "tag-owner", "Tag Owner", "Password123!", nil)
	guest := createTestMailbox(t, admin, domain, "tag-reader", "Tag Reader", "Password123!", nil)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	shown := insertSearchProbeMessage(t, a, mb.ID, inbox, "<public@example.test>", "Quarterly invoice", nil, nil)
	hidden := insertSearchProbeMessage(t, a, mb.ID, inbox, "<private@example.test>", "Other invoice", nil, nil)
	label := func(name string, ids ...string) string {
		t.Helper()
		l, err := a.ensureLabel(t.Context(), mb.ID, name, "#2563eb")
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,?)", id, l.ID, queueTimestamp(a.now())); err != nil {
				t.Fatal(err)
			}
		}
		return l.ID
	}
	shared := label("Project A", shown)
	label("Private", shown, hidden)
	owner := loginAs(t, ts, mb.Address, "Password123!")
	if code := owner.do("POST", "/api/me/mailbox-shares", map[string]any{"mailboxId": mb.ID, "sharedWithUserId": guest.UserID, "scope": "custom", "folderIds": []string{inbox}, "labelIds": []string{shared}}, nil); code != http.StatusCreated {
		t.Fatalf("share=%d", code)
	}
	reader := loginAs(t, ts, guest.Address, "Password123!")
	for _, path := range []string{"/api/mail/threads?mailboxId=" + mb.ID, "/api/mail/messages/" + shown + "/thread", "/api/mail/messages/" + hidden + "/thread"} {
		page := getMailMessagePage(t, reader, path)
		if len(page.Items) == 0 {
			t.Fatalf("no visible messages at %s", path)
		}
		for _, msg := range page.Items {
			if msg.ID == shown && (len(msg.Labels) != 1 || msg.Labels[0].ID != shared) || msg.ID == hidden && len(msg.Labels) != 0 {
				t.Errorf("%s returned unexpected labels for %s: %v", path, msg.ID, msg.Labels)
			}
		}
	}
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		for _, endpoint := range []string{"messages", "threads"} {
			base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&q="
			for _, tc := range []struct {
				client  *testClient
				q, want string
			}{
				{owner, `label:"Project A" label:private`, shown},
				{owner, "is:unlabeled", ""},
				{reader, `LABEL:"project A" invoice`, shown},
				{reader, "label:Project", ""},
				{reader, "label:private", ""},
				{reader, `{label:private label:"Project A"}`, shown},
				{reader, `-{label:private label:"Project A"}`, hidden},
				{owner, "has:label -label:private", ""},
				{reader, "has:label", shown},
				{reader, "-has:label", hidden},
				{reader, "is:unlabeled", hidden},
				{reader, `-label:"Project A"`, hidden},
				{reader, "-label:private has:label", shown},
				{owner, "-label:private", ""},
				{reader, `"label:Private"`, ""},
			} {
				page := getMailMessagePage(t, tc.client, base+url.QueryEscape(tc.q))
				if tc.want == "" && len(page.Items) != 0 || tc.want != "" && (len(page.Items) != 1 || page.Items[0].ID != tc.want) || endpoint == "messages" && page.TotalCount != len(page.Items) {
					t.Errorf("fts=%t %s %q got %d items, want %q", fts, endpoint, tc.q, len(page.Items), tc.want)
				}
			}
		}
	}
}

func TestWebmailSearchSizeBounds(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(subject string, at time.Time, size int) string {
		t.Helper()
		id, err := a.insertMessage(t.Context(), storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<" + newID("size") + "@example.test>", ThreadID: "size-thread", Subject: subject, From: "a@example.test", To: []string{mb.Address}, ReceivedAt: at, SentAt: at, BodyText: "invoice"}, []AttachmentInput{{Filename: "data.bin", ContentType: "application/octet-stream", contentDecoded: true, decodedContent: make([]byte, size-len("invoice"))}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	now := a.now()
	small := insert("larger:1k", now, 1024)
	mid := insert("budget", now.Add(time.Minute), 1025)
	last := insert("larger:invalid", now.Add(2*time.Minute), 2048)
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		for _, endpoint := range []string{"messages", "threads"} {
			base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID
			for _, tc := range []struct{ q, extra, want string }{
				{"invoice LARGER:1KB smaller:2k has:attachment", "", mid},
				{"", "&larger=1024&smaller=2048B", mid},
				{"subject:budget smaller:1025", "", ""},
				{"subject:budget larger:1025", "", ""},
				{"larger:1m", "", ""},
				{"larger:invalid", "", last},
				{"\"larger:1k\"", "", small},
			} {
				page := getMailMessagePage(t, client, base+"&q="+url.QueryEscape(tc.q)+tc.extra)
				want := tc.want
				if endpoint == "threads" && want != "" {
					want = last
				}
				if want == "" && len(page.Items) != 0 || want != "" && (len(page.Items) != 1 || page.Items[0].ID != want) || endpoint == "messages" && page.TotalCount != len(page.Items) {
					t.Errorf("fts=%t %s %q %q got %d items, want %q", fts, endpoint, tc.q, tc.extra, len(page.Items), want)
				}
			}
			for _, bad := range []string{"larger=-1", "smaller=999999999999999999gb", "larger=2tb"} {
				if code := client.do("GET", base+"&"+bad, nil, nil); code != http.StatusBadRequest {
					t.Errorf("%s %s status=%d", endpoint, bad, code)
				}
			}
		}
	}
}

func TestWebmailSearchFindsExactMessageID(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	domain := mustDefaultDomainID(t, a)
	mb := createTestMailbox(t, admin, domain, "id-search-owner", "ID Search Owner", "Password123!", nil)
	guest := createTestMailbox(t, admin, domain, "id-search-reader", "ID Search Reader", "Password123!", nil)
	owner := loginAs(t, ts, mb.Address, "Password123!")
	reader := loginAs(t, ts, guest.Address, "Password123!")
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	archive := reconcileTestFolder(t, a, mb.ID, "Archive", "archive")
	first := insertSearchProbeMessage(t, a, mb.ID, inbox, "<Case+Test@example.test>", "Monthly invoice", nil, nil)
	latest := insertSearchProbeMessage(t, a, mb.ID, inbox, "<recent@example.test>", "Re: Monthly invoice", nil, nil)
	insertSearchProbeMessage(t, a, mb.ID, inbox, "<prefix-case+test@example.test>", "Other invoice", nil, nil)
	hidden := insertSearchProbeMessage(t, a, mb.ID, archive, "<hidden@example.test>", "Private invoice", nil, nil)
	if _, err := a.db.Exec("UPDATE messages SET thread_id='id-search-thread',received_at=CASE WHEN id=? THEN '2026-12-01T00:00:00.000000000Z' ELSE '2026-12-02T00:00:00.000000000Z' END WHERE id IN (?,?,?)", first, first, latest, hidden); err != nil {
		t.Fatal(err)
	}
	if code := owner.do("POST", "/api/me/mailbox-shares", map[string]any{"mailboxId": mb.ID, "sharedWithUserId": guest.UserID, "scope": "custom", "folderIds": []string{inbox}}, nil); code != http.StatusCreated {
		t.Fatalf("share=%d", code)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		want := first
		if endpoint == "threads" {
			want = latest
		}
		for _, tc := range []struct{ field, value, want string }{
			{"headerMessageId", "case+test@EXAMPLE.test", want},
			{"q", "HeaderMessageID:<case+test@example.test>", want},
			{"q", "Message-ID:\"<case+test@example.test>\" subject:monthly", want},
			{"q", "message-id:case+test@example.test subject:other", ""},
			{"headerMessageId", "test@example.test", ""},
			{"headerMessageId", "<hidden@example.test>", ""},
		} {
			path := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&" + tc.field + "=" + url.QueryEscape(tc.value)
			page := getMailMessagePage(t, reader, path)
			if tc.want == "" && len(page.Items) != 0 || tc.want != "" && (len(page.Items) != 1 || page.Items[0].ID != tc.want) {
				t.Errorf("%s %s=%q got %d items, want %q", endpoint, tc.field, tc.value, len(page.Items), tc.want)
			}
		}
		if code := reader.do("GET", "/api/mail/"+endpoint+"?mailboxId="+mb.ID+"&headerMessageId=invalid", nil, nil); code != http.StatusBadRequest {
			t.Errorf("%s invalid headerMessageId status=%d", endpoint, code)
		}
	}
}

func TestWebmailSearchScopesRecipientsAndBody(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	first := insertSearchProbeMessage(t, a, mb.ID, inbox, "<scoped-first@example.test>", "Field probe", []string{"a&b@example.test", "team_100%@example.test"}, nil)
	second := insertSearchProbeMessage(t, a, mb.ID, inbox, "<scoped-second@example.test>", "Field probe quarterly  sales", []string{"teamX1000@example.test"}, []AttachmentInput{{Filename: "quarterly  sales.pdf", ContentBase64: "YQ=="}})
	if _, err := a.db.Exec("UPDATE messages SET body_text=? WHERE id=?", "Quarterly  sales Q3 50%_ \"note\"", first); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET bcc_addrs=?,snippet=?,body_html=? WHERE id=?", jsonEncode([]string{"team_100%@example.test"}), "quarterly  sales", "<p>quarterly  sales</p>", second); err != nil {
		t.Fatal(err)
	}
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		for _, endpoint := range []string{"messages", "threads"} {
			for _, tc := range []struct{ field, value, want string }{
				{"q", "a&b@example.test", first}, {"q", "A&", first}, {"q", "&", first},
				{"q", "probe a&b", first}, {"q", "null", ""}, {"q", "[]", ""},
				{"to", "a&b@example.test", first}, {"q", "to:a&b@example.test", first},
				{"q", "subject:probe -to:a&b", second}, {"to", "null", ""}, {"q", "to:[]", ""},
				{"q", "CC:TEAM_100%", first}, {"cc", "a&b@example.test", first}, {"bcc", "team_100%", second},
				{"q", "bcc:team_100% -cc:team_100%", second}, {"q", "to:team_100% -bcc:team_100%", first},
				{"q", "subject:probe -cc:team_100%", second}, {"q", "bcc:null", ""},
				{"q", "body:\"quarterly  sales\" cc:team", first}, {"body", "Quarterly  sales", first},
				{"body", "quarterly sales", ""}, {"body", "\"note\"", first}, {"body", "50%_", first},
				{"q", "subject:probe body:Q3", first}, {"q", "subject:probe -body:quarterly", second},
				{"q", "bcc:team body:quarterly", ""},
			} {
				path := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&" + tc.field + "=" + url.QueryEscape(tc.value)
				page := getMailMessagePage(t, client, path)
				if tc.want == "" && len(page.Items) != 0 || tc.want != "" && (len(page.Items) != 1 || page.Items[0].ID != tc.want) || endpoint == "messages" && page.TotalCount != len(page.Items) {
					t.Errorf("fts=%t %s %s=%q got %d, want %q", fts, endpoint, tc.field, tc.value, len(page.Items), tc.want)
				}
			}
		}
	}
}

func TestWebmailStructuredSearchPagesAndCount(t *testing.T) {
	a, _, mb := benchSeed(t, 231)
	user := benchUser(t, a)
	queries := countMailQueries(t, a)
	for _, tc := range []struct {
		name, search          string
		newest, stride, total int
		queries               int64
	}{
		{"body", "body=body+text", 230, 1, 231, 2},
		{"starred", "q=is:starred", 220, 11, 21, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const limit = 20
			cursor := ""
			for _, start := range []int{0, limit} {
				req := benchHandlerReq(t, user, "/api/mail/messages?limit=20&"+tc.search+"&cursor="+url.QueryEscape(cursor))
				rec := httptest.NewRecorder()
				queries.Store(0)
				a.respondMailMessageList(rec, req, nil, "m.mailbox_id=?", []any{mb})
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s err=%v", rec.Code, rec.Body.String(), err)
				}
				if got := queries.Load(); got != tc.queries {
					t.Fatalf("queries=%d, want %d", got, tc.queries)
				}
				wantSize := min(limit, tc.total-start)
				if page.TotalCount != tc.total || (page.NextCursor != "") != (start+wantSize < tc.total) || len(page.Items) != wantSize {
					t.Fatalf("items=%d total=%d nextCursor=%q", len(page.Items), page.TotalCount, page.NextCursor)
				}
				for i, msg := range page.Items {
					if want := fmt.Sprintf("bench-msg-%d", tc.newest-(start+i)*tc.stride); msg.ID != want {
						t.Fatalf("items[%d]=%s, want %s", i, msg.ID, want)
					}
				}
				cursor = page.NextCursor
			}
		})
	}
}

func BenchmarkWebmailStructuredSearchPage(b *testing.B) {
	a, _, mb := benchSeed(b, 10000)
	user := benchUser(b, a)
	queries := countMailQueries(b, a)
	for _, tc := range []struct{ name, search string }{
		{"starred", "q=is:starred"},
		{"body", "body=body+text"},
		{"subject", "subject=subject"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/mail/messages?limit=20&"+tc.search)
			queries.Store(0)
			b.ReportAllocs()
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.respondMailMessageList(rec, req, nil, "m.mailbox_id=?", []any{mb})
				if rec.Code != 200 {
					b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestWebmailSearchFileType(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(key string, names ...string) string {
		t.Helper()
		var files []AttachmentInput
		for _, name := range names {
			files = append(files, AttachmentInput{Filename: name, ContentBase64: "YQ=="})
		}
		return insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+key+"@example.test>", key, nil, files)
	}
	report := insert("report", "report.PDF", "copy.pdf", "report.tsv")
	backup := insert("backup", "report.pdf.bak", "logs.TAR.GZ", "data.x_y")
	literal := insert("filetype:pdf", "reportpdf", "data.xay")
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct{ query, want string }{
			{"q=FILETYPE:pdf", report}, {"filetype=.PdF", report}, {"filetype=tar.gz", backup},
			{"q=filetype:gz+-filetype:pdf", backup}, {"q=filetype:pdf+filetype:tsv", report},
			{"q=filename:report.pdf+-filetype:pdf", backup}, {"filetype=x_y", backup},
			{"q=%22filetype:pdf%22", literal}, {"q=filetype:zip", ""},
		} {
			page := getMailMessagePage(t, client, base+tc.query)
			if tc.want == "" && len(page.Items) != 0 || tc.want != "" && (len(page.Items) != 1 || page.Items[0].ID != tc.want) || endpoint == "messages" && page.TotalCount != len(page.Items) {
				t.Errorf("%s %s got %d, want %q", endpoint, tc.query, len(page.Items), tc.want)
			}
		}
		for _, invalid := range []string{".", "..pdf", "tar..gz", "*.pdf", "pdf/zip", "pdf%"} {
			if code := client.do("GET", base+"filetype="+url.QueryEscape(invalid), nil, nil); code != http.StatusBadRequest {
				t.Errorf("%s filetype=%q status=%d", endpoint, invalid, code)
			}
		}
	}
}

func TestWebmailSearchRelativeAge(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	// The same instant is already April 1 in the server's local zone.
	now := time.Date(2024, 3, 31, 20, 30, 0, 123456789, time.UTC)
	a.setNow(func() time.Time { return now.In(time.FixedZone("test", 8*3600)) })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(subject string, at time.Time) string {
		t.Helper()
		id := insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+newID("age")+"@example.test>", subject, nil, nil)
		if _, err := a.db.Exec("UPDATE messages SET received_at=? WHERE id=?", messageTimestamp(at), id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	recent := insert("New invoice", now.Add(-time.Hour))
	week := insert("Week invoice", now.AddDate(0, 0, -7))
	month := insert("Month invoice", now.AddDate(0, 0, -31))
	old := insert("older_than:bad", now.AddDate(0, 0, -31).Add(-time.Nanosecond))
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct {
			query string
			want  []string
		}{
			{"q=newer_than:1h", []string{recent}},
			{"q=newerThan:1h", []string{recent}},
			{"q=invoice+NEWER_THAN:1W", []string{recent, week}},
			{"newerThan=7d&olderThan=24h", []string{week}},
			{"q=older_than:1w&newerThan=1m", []string{month}},
			{"q=older_than:1M", []string{old}},
			{"q=OLDERTHAN:1M", []string{old}},
			{"q=-newer_than:31d", []string{old}},
			{"q=older_than:bad", []string{old}},
			{"q=older_than:1y", nil},
			{"q=newer_than:1d&olderThan=24h", nil},
		} {
			t.Run(endpoint+"/"+tc.query, func(t *testing.T) {
				page := getMailMessagePage(t, client, base+tc.query)
				assertMailMessageIDs(t, page.Items, tc.want)
				if endpoint == "messages" && page.TotalCount != len(tc.want) {
					t.Errorf("total=%d", page.TotalCount)
				}
			})
		}
		for _, bad := range []string{"newerThan=0d", "olderThan=-2w", "olderThan=1.5h", "newerThan=7", "olderThan=9999999999999999999999d", "olderThan=5000y", "newerThan=3s"} {
			if code := client.do("GET", base+bad, nil, nil); code != http.StatusBadRequest {
				t.Errorf("%s %s status=%d", endpoint, bad, code)
			}
		}
	}
}

func TestWebmailSearchCalendarPeriods(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	// March 1 in the server's zone is still February 29 on the search calendar.
	now := time.Date(2024, 3, 1, 0, 30, 0, 0, time.FixedZone("test", 8*3600))
	a.setNow(func() time.Time { return now })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(at, subject string) string {
		t.Helper()
		id := insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+newID("period")+"@example.test>", subject, nil, nil)
		if _, err := a.db.Exec("UPDATE messages SET received_at=? WHERE id=?", at, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	previous := insert("2023-12-31T23:59:59.999999999Z", "on:2023-02-29")
	early := insert("2024-02-01T00:00:00.000000000Z", "February invoice")
	yesterday := insert("2024-02-28T23:59:59.999999999Z", "Yesterday invoice")
	start := insert("2024-02-29T00:00:00.000000000Z", "Morning invoice")
	end := insert("2024-02-29T23:59:59.999999999Z", "Late report")
	next := insert("2024-03-01T00:00:00.000000000Z", "March report")
	last := insert("9999-12-31T23:59:59.999999999Z", "on:2024")
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct {
			query string
			want  []string
		}{
			{"on=2024", []string{next, end, start, yesterday, early}},
			{"q=ON:2024-02", []string{end, start, yesterday, early}},
			{"on=2024-02-29", []string{end, start}},
			{"on=TODAY", []string{end, start}},
			{"q=on:today+invoice", []string{start}},
			{"q=on:yesterday", []string{yesterday}},
			{"on=yesterday&q=-on:today", []string{yesterday}},
			{"q=on:2024-02-29+invoice", []string{start}},
			{"on=2024-02&q=-on:2024-02-29", []string{yesterday, early}},
			{"on=2024&before=2024-02-01", nil},
			{"on=9999-12", []string{last}},
			{"q=on:2023-02-29", []string{previous}},
			{"q=%22on:2024%22", []string{last}},
		} {
			t.Run(endpoint+"/"+tc.query, func(t *testing.T) {
				page := getMailMessagePage(t, client, base+tc.query)
				assertMailMessageIDs(t, page.Items, tc.want)
				if endpoint == "messages" && page.TotalCount != len(tc.want) {
					t.Errorf("total=%d", page.TotalCount)
				}
			})
		}
		for _, bad := range []string{"2023-02-29", "2024-13", "2024-2", "2024-12-01T00:00:00Z", "tomorrow"} {
			if code := client.do("GET", base+"on="+url.QueryEscape(bad), nil, nil); code != http.StatusBadRequest {
				t.Errorf("%s on=%q status=%d", endpoint, bad, code)
			}
		}
	}
	var result struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "on:yesterday"}, &result); code != http.StatusOK || result.Updated != 1 || result.Remaining != 0 {
		t.Fatalf("read all status=%d result=%+v", code, result)
	}
	for _, id := range []string{previous, early, yesterday, start, end, next, last} {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead != (id == yesterday) {
			t.Errorf("id=%s read=%t err=%v", id, state.IsRead, err)
		}
	}
}

func TestWebmailSearchAttachmentMIME(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(subject string, files ...AttachmentInput) string {
		t.Helper()
		return insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+newID("type")+"@example.test>", subject, nil, files)
	}
	att := func(name, kind string) AttachmentInput {
		return AttachmentInput{Filename: name, ContentType: kind, ContentBase64: "YQ=="}
	}
	report := insert("Invoice", att("scan.bin", "Application/PDF; name=scan.bin"), att("copy", "application/pdf"))
	photo := insert("Photos", att("photo.pdf", "IMAGE/PNG"), att("logo", "image/svg+xml"))
	other := insert("mime:image/*", att("bundle", "application/pdf-extra"), att("notes", "text/x_log"))
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct{ query, want string }{
			{"mime=application%2Fpdf", report}, {"q=MIME:application/PDF+invoice", report},
			{"q=mime:image/*", photo}, {"mime=image/svg%2Bxml", photo}, {"q=mime:image/png+filetype:pdf", photo},
			{"q=has:attachment+-mime:image/*+-mime:application/pdf", other}, {"q=%22mime:image/*%22", other},
			{"mime=text/x_log", other}, {"mime=text/x%25log", ""}, {"q=mime:application/pdf+filetype:pdf", ""},
		} {
			t.Run(endpoint+"/"+tc.query, func(t *testing.T) {
				page := getMailMessagePage(t, client, base+tc.query)
				var want []string
				if tc.want != "" {
					want = []string{tc.want}
				}
				assertMailMessageIDs(t, page.Items, want)
				if endpoint == "messages" && page.TotalCount != len(want) {
					t.Errorf("total=%d", page.TotalCount)
				}
			})
		}
		for _, bad := range []string{"image", "image/", "*/png", "*/*", "image/*ng", "image/png; charset=utf-8", "image/png/x", "text/p lain"} {
			if code := client.do("GET", base+"mime="+url.QueryEscape(bad), nil, nil); code != http.StatusBadRequest {
				t.Errorf("%s mime=%q status=%d", endpoint, bad, code)
			}
		}
	}
}

func BenchmarkSparseMailboxSearch(b *testing.B) {
	a, ctx, mb := benchSeed(b, 8000)
	stopTestWorkers(a)
	user := benchUser(b, a)
	label, err := a.ensureLabel(ctx, mb, "Rare", "#123456")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES('bench-msg-0',?,'')", label.ID); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		b.Fatal(err)
	}
	queries := countMailQueries(b, a)
	for _, tc := range []struct{ name, path, want string }{
		{"labelID", "messages?labelId=" + label.ID, "bench-msg-0"},
		{"labelName", "messages?q=label:Rare", "bench-msg-0"},
		{"hasLabel", "messages?q=has:label", "bench-msg-0"},
		{"threadHasLabel", "threads?q=has:label", "bench-msg-3"},
		{"threadLabel", "threads?q=label:Rare", "bench-msg-3"},
		{"threadHeader", "threads?headerMessageId=bench-0@example.test", "bench-msg-3"},
		{"threadKeyword", "threads?q=bench-no-such-phrase", ""},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/mail/"+tc.path+"&mailboxId="+mb)
			handler := a.handleMailMessages
			if strings.HasPrefix(tc.path, "threads") {
				handler = a.handleMailThreads
			}
			queries.Store(0)
			for b.Loop() {
				rec := httptest.NewRecorder()
				handler(rec, req)
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || (tc.want == "" && len(page.Items) != 0) || (tc.want != "" && (len(page.Items) != 1 || page.Items[0].ID != tc.want)) {
					b.Fatal(rec.Body.String())
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestWebmailSearchInFolder(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	domain := mustDefaultDomainID(t, a)
	mb := createTestMailbox(t, admin, domain, "folder-owner", "Owner", "Password123!", nil)
	guest := createTestMailbox(t, admin, domain, "folder-guest", "Guest", "Password123!", nil)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	project := reconcileTestFolder(t, a, mb.ID, "Project Notes", "project")
	older := insertSearchProbeMessage(t, a, mb.ID, project, "<folder-project@example.test>", "Proposal", nil, nil)
	latest := insertSearchProbeMessage(t, a, mb.ID, inbox, "<folder-inbox@example.test>", "Approved in:Archive", nil, nil)
	if _, err := a.db.Exec("UPDATE messages SET thread_id='project', is_starred=1, received_at=CASE WHEN id=? THEN '2026-01-01T00:00:00.000000000Z' ELSE '2026-01-02T00:00:00.000000000Z' END WHERE id IN (?,?)", older, older, latest); err != nil {
		t.Fatal(err)
	}
	owner := loginAs(t, ts, mb.Address, "Password123!")
	if code := owner.do("POST", "/api/me/mailbox-shares", map[string]any{"mailboxId": mb.ID, "sharedWithUserId": guest.UserID, "scope": "custom", "folderIds": []string{inbox}, "includeStarred": false}, nil); code != http.StatusCreated {
		t.Fatalf("share=%d", code)
	}
	reader := loginAs(t, ts, guest.Address, "Password123!")
	for _, tc := range []struct {
		client                *testClient
		endpoint, query, want string
		count                 int
	}{
		{owner, "starred", "q=IN:%22project++NOTES%22", older, 0},
		{owner, "starred", "q=-in:%22Project+Notes%22", latest, 0},
		{owner, "starred", "inFolder=Project+Notes", older, 0},
		{owner, "starred", "q=inFolder:%22Project+Notes%22", older, 0},
		{owner, "starred", "q=in:Project%25", "", 0},
		{owner, "messages", "q=in:%22Project+Notes%22", "", 0},
		{owner, "messages", "q=%22in:Archive%22", latest, 0},
		{owner, "threads", "q=in:%22Project+Notes%22+subject:proposal", latest, 2},
		{owner, "threads", "inFolder=Project+Notes&q=subject:approved", "", 0},
		{owner, "threads", "q=in:Missing", "", 0},
		{reader, "threads", "q=in:%22Project+Notes%22", "", 0},
		{reader, "threads", "q=-in:%22Project+Notes%22", latest, 1},
	} {
		t.Run(tc.endpoint+"/"+tc.query, func(t *testing.T) {
			page := getMailMessagePage(t, tc.client, "/api/mail/"+tc.endpoint+"?mailboxId="+mb.ID+"&"+tc.query)
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			assertMailMessageIDs(t, page.Items, want)
			if tc.count > 0 && page.Items[0].ThreadCount != tc.count {
				t.Errorf("thread count=%d want %d", page.Items[0].ThreadCount, tc.count)
			}
			if tc.endpoint != "threads" && page.TotalCount != len(want) {
				t.Errorf("total=%d", page.TotalCount)
			}
		})
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND lower(name)='missing'", mb.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("unexpected folder count=%d err=%v", n, err)
	}
}

func TestWebmailSearchSpecialAttachments(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	raw := strings.Join([]string{
		"From: alice@example.test", "Content-Type: multipart/mixed; boundary=parts", "",
		"--parts", "Content-Type: text/plain", "", "Meeting",
		"--parts", "Content-Type: text/calendar; method=REQUEST", "", "BEGIN:VCALENDAR", "END:VCALENDAR",
		"--parts", "Content-Type: text/x-vcard", "", "BEGIN:VCARD", "FN:Alice", "END:VCARD",
		"--parts", "Content-Type: message/rfc822", "", "Subject: Forwarded", "", "Nested body",
		"--parts--", ""}, "\r\n")
	_, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil || len(files) != 3 {
		t.Fatalf("parts=%d err=%v", len(files), err)
	}
	insert := func(subject string, attachments ...AttachmentInput) string {
		t.Helper()
		return insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+newID("part")+"@example.test>", subject, nil, attachments)
	}
	att := func(name, kind string) AttachmentInput {
		return AttachmentInput{Filename: name, ContentType: kind, ContentBase64: "YQ=="}
	}
	meeting := insert("Meeting", files...)
	calendar := insert("Event", att("data.bin", "application/icalendar"), att("another", "application/ics"))
	contact := insert("Card", att("person.VCF", "application/octet-stream"))
	forwarded := insert("Original", att("original.bin", "message/global"))
	other := insert("has:calendar", att("fake.ics", "application/pdf"), att("note.vcf.bak", "application/octet-stream"), att("note.eml.zip", "application/octet-stream"))
	for _, endpoint := range []string{"messages", "threads"} {
		for _, tc := range []struct{ q, want string }{
			{"HAS:Calendar has:contact has:eml", meeting},
			{"has:calendar -has:contact", calendar},
			{"has:contact -has:eml", contact},
			{"has:eml -has:calendar", forwarded},
			{"has:attachment -has:calendar -has:contact -has:eml", other},
			{"\"has:calendar\"", other},
		} {
			t.Run(endpoint+"/"+tc.q, func(t *testing.T) {
				page := getMailMessagePage(t, client, "/api/mail/"+endpoint+"?mailboxId="+mb.ID+"&q="+url.QueryEscape(tc.q))
				assertMailMessageIDs(t, page.Items, []string{tc.want})
				if endpoint == "messages" && page.TotalCount != 1 {
					t.Errorf("total=%d", page.TotalCount)
				}
			})
		}
	}
	// Changing an attachment from generic to an explicit non-contact MIME
	// type must remove the extension fallback and its search index entry.
	if _, err := a.db.Exec("UPDATE attachments SET content_type='application/pdf' WHERE message_id=?", contact); err != nil {
		t.Fatal(err)
	}
	page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&q=has:contact")
	assertMailMessageIDs(t, page.Items, []string{meeting})
	var result struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "has:calendar"}, &result); code != 200 || result.Updated != 2 || result.Remaining != 0 {
		t.Fatalf("status=%d result=%+v", code, result)
	}
}

func seedSparseFolderFilters(tb testing.TB, n int) (*App, string, string) {
	tb.Helper()
	a, ctx, mb := benchSeed(tb, n)
	stopTestWorkers(a)
	inbox, err := a.ensureFolder(ctx, mb, "Inbox")
	if err != nil {
		tb.Fatal(err)
	}
	// 初始化时的欢迎邮件也在 Inbox，排除它以便精确核对过滤器的结果数。
	if _, err := a.db.Exec("UPDATE messages SET is_read=1 WHERE folder_id=? AND id NOT LIKE 'bench-msg-%'", inbox); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE messages SET folder_id=?,has_attachments=(rowid%100=0),is_read=(rowid%100<>1),
 reply_to=CASE WHEN rowid%100=2 THEN 'Sales <team@example.test>' ELSE '' END,
 cc_addrs=CASE WHEN rowid%100=3 THEN '["team@example.test"]' ELSE '[]' END,
 bcc_addrs=CASE WHEN rowid%100=4 THEN '["team@example.test"]' ELSE 'null' END WHERE id LIKE 'bench-msg-%'`, inbox); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		tb.Fatal(err)
	}
	return a, mb, inbox
}

// 邮箱的星标主要在归档中。收件箱筛选不应读取其它文件夹的星标。
func seedStarredFolderFilter(tb testing.TB, n int) (*App, string, string) {
	tb.Helper()
	a, mb, inbox := seedSparseFolderFilters(tb, n)
	archive, err := a.ensureFolder(tb.Context(), mb, "Archive")
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET is_starred=(rowid%100=0 OR rowid%4=1), folder_id=CASE WHEN rowid%4=1 THEN ? ELSE ? END WHERE id LIKE 'bench-msg-%'", archive, inbox); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		tb.Fatal(err)
	}
	return a, mb, inbox
}

func TestMessageSearchStarredFolderIndex(t *testing.T) {
	a, mb, inbox := seedStarredFolderFilter(t, 500)
	checkFolderSearchPlan(t, a, mb, inbox, "is:starred", "idx_messages_starred_folder_received_id")
}

func BenchmarkStarredFolderSearch(b *testing.B) {
	a, mb, _ := seedStarredFolderFilter(b, 8000)
	benchmarkFolderSearchIndex(b, a, mb, "filter=starred", "idx_messages_starred_folder_received_id")
}

func TestMessageSearchAttachmentFolderIndex(t *testing.T) {
	checkFolderSearchIndex(t, "has:attachment", "idx_messages_with_attachments")
}

func TestMessageSearchUnreadFolderIndex(t *testing.T) {
	checkFolderSearchIndex(t, "is:unread", "idx_messages_unread_folder_received_id")
}

func TestMessageSearchReplyToFolderIndex(t *testing.T) {
	for _, filter := range []string{"has:reply-to", "reply-to:team"} {
		t.Run(filter, func(t *testing.T) {
			checkFolderSearchIndex(t, filter, "idx_messages_with_reply_to")
		})
	}
}

func TestMessageSearchCopyRecipientFolderIndex(t *testing.T) {
	for _, filter := range []string{"cc:team", "bcc:team", "has:cc", "has:bcc"} {
		t.Run(filter, func(t *testing.T) {
			checkFolderSearchIndex(t, filter, "idx_messages_with_copy_recipients")
		})
	}
}

func checkFolderSearchIndex(t *testing.T, filter, index string) {
	t.Helper()
	a, mb, inbox := seedSparseFolderFilters(t, 500)
	checkFolderSearchPlan(t, a, mb, inbox, filter, index)
}

func checkFolderSearchPlan(t *testing.T, a *App, mb, inbox, filter, index string) {
	t.Helper()
	clause, args, _, err := a.webmailSearchFilter(filter, nil, a.now())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.Query(`EXPLAIN QUERY PLAN SELECT m.rowid FROM messages m WHERE m.mailbox_id=? AND m.folder_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)`+clause+` ORDER BY m.received_at DESC,m.id DESC LIMIT 31`, append([]any{mb, inbox}, args...)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	details := strings.Join(plan, " | ")
	if !strings.Contains(details, index) || strings.Contains(details, "TEMP B-TREE") {
		t.Fatal(details)
	}
}

func BenchmarkAttachmentFolderSearch(b *testing.B) {
	benchmarkSparseFolderFilter(b, "filter=attachments", "idx_messages_with_attachments")
}

func BenchmarkUnreadFolderSearch(b *testing.B) {
	benchmarkSparseFolderFilter(b, "filter=unread", "idx_messages_unread_folder_received_id")
}

func BenchmarkReplyToFolderSearch(b *testing.B) {
	benchmarkSparseFolderFilter(b, "replyTo=team", "idx_messages_with_reply_to")
}

func BenchmarkCopyRecipientFolderSearch(b *testing.B) {
	for _, field := range []string{"cc", "bcc"} {
		b.Run(field, func(b *testing.B) {
			benchmarkSparseFolderFilter(b, field+"=team", "idx_messages_with_copy_recipients")
		})
	}
}

func benchmarkSparseFolderFilter(b *testing.B, filter, index string) {
	a, mb, _ := seedSparseFolderFilters(b, 8000)
	benchmarkFolderSearchIndex(b, a, mb, filter, index)
}

func benchmarkFolderSearchIndex(b *testing.B, a *App, mb, filter, index string) {
	b.Helper()
	user := benchUser(b, a)
	queries := countMailQueries(b, a)
	for _, indexed := range []bool{true, false} {
		if !indexed {
			if _, err := a.db.Exec("DROP INDEX " + index); err != nil {
				b.Fatal(err)
			}
		}
		b.Run(fmt.Sprintf("indexed=%t", indexed), func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/mail/messages?mailboxId="+mb+"&"+filter)
			queries.Store(0)
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.handleMailMessages(rec, req)
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 30 || page.TotalCount != 80 || page.NextCursor == "" {
					b.Fatalf("status=%d items=%d total=%d err=%v", rec.Code, len(page.Items), page.TotalCount, err)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestWebmailSearchAttachmentSize(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(subject string, sizes ...int) string {
		t.Helper()
		var files []AttachmentInput
		for i, n := range sizes {
			files = append(files, AttachmentInput{Filename: fmt.Sprintf("file%d.bin", i), decodedContent: make([]byte, n), contentDecoded: true})
		}
		return insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+newID("size")+"@example.test>", subject, nil, files)
	}
	big := insert("large files", 1025, 2048)
	boundary := insert("one kilobyte", 1024)
	split := insert("split", 600, 600)
	literal := insert("attachment-larger:1KB")
	if _, err := a.db.Exec("UPDATE messages SET size_bytes=50000 WHERE id=?", literal); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct{ query, want string }{
			{"q=ATTACHMENT-LARGER:1kb", big}, {"attachmentLarger=1024", big}, {"q=attachmentLarger:1KB", big},
			{"q=attachment-smaller:1K", split}, {"attachmentSmaller=1024", split}, {"q=AttachmentSmaller:1024", split},
			{"q=has:attachment+-attachment-larger:1KB+-attachment-smaller:1024B", boundary},
			{"q=has:attachment+-attachmentLarger:1KB+-attachmentSmaller:1024B", boundary},
			{"q=attachment-larger:2KB", ""}, {"q=attachment-smaller:600", ""},
			{"q=%22attachment-larger:1KB%22", literal}, {"q=larger:10kb+-attachment-larger:1KB", literal},
		} {
			page := getMailMessagePage(t, client, base+tc.query)
			var want []string
			if tc.want != "" {
				want = []string{tc.want}
			}
			if len(page.Items) != len(want) || (len(want) > 0 && page.Items[0].ID != tc.want) || (endpoint == "messages" && page.TotalCount != len(want)) {
				t.Errorf("%s %s items=%d total=%d want=%q", endpoint, tc.query, len(page.Items), page.TotalCount, tc.want)
			}
		}
		for _, bad := range []string{"attachmentLarger=-2", "attachmentSmaller=1TB", "attachmentLarger=99999999999999999GB"} {
			if code := client.do("GET", base+bad, nil, nil); code != http.StatusBadRequest {
				t.Errorf("%s %s status=%d", endpoint, bad, code)
			}
		}
	}
	req := map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "attachmentLarger:1KB", "preview": true}
	var res struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", req, &res); code != 200 || res.Updated != 0 || res.Remaining != 1 {
		t.Fatalf("preview status=%d result=%+v", code, res)
	}
	req["preview"] = false
	if code := client.do("POST", "/api/mail/read-all", req, &res); code != 200 || res.Updated != 1 || res.Remaining != 0 {
		t.Fatalf("read status=%d result=%+v", code, res)
	}
	for _, id := range []string{big, boundary, split, literal} {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead != (id == big) {
			t.Fatalf("%s read=%v err=%v", id, state.IsRead, err)
		}
	}
}

func TestWebmailSearchParticipantAcrossDirections(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	const address = "alex&team_50%@example.test"
	stamp := a.now().UTC()
	var ids []string
	for i, field := range []string{"from", "to", "cc", "bcc", "body"} {
		msg := storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<" + field + "@example.test>", Subject: "Project", From: "owner@example.test", To: []string{"alex&teamX500@example.test"}, ReceivedAt: stamp.Add(-time.Duration(i) * time.Minute), SentAt: stamp, BodyText: "notes"}
		switch field {
		case "from":
			msg.From = address
			msg.FromName = "Alex Team"
		case "to":
			msg.To = []string{address}
		case "cc":
			msg.CC = []string{address}
		case "bcc":
			msg.BCC = []string{address}
		case "body":
			msg.BodyText = address
			msg.Subject += " participant:Alex Team"
		}
		id, err := a.insertMessage(t.Context(), msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		for _, endpoint := range []string{"messages", "threads"} {
			base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
			for _, tc := range []struct {
				key, value string
				want       []string
			}{
				{"participant", strings.ToUpper(address), ids[:4]},
				{"q", "project PARTICIPANT:" + address, ids[:4]},
				{"q", "project -participant:" + address, ids[4:]},
				{"q", `participant:"Alex Team"`, ids[:1]},
				{"q", `"participant:Alex Team"`, ids[4:]},
				{"q", "participant:" + address + " -from:alex -cc:alex -bcc:alex", ids[1:2]},
			} {
				page := getMailMessagePage(t, client, base+tc.key+"="+url.QueryEscape(tc.value))
				assertMailMessageIDs(t, page.Items, tc.want)
				if endpoint == "messages" && page.TotalCount != len(tc.want) {
					t.Errorf("%s total=%d", tc.value, page.TotalCount)
				}
			}
		}
	}
}

func BenchmarkSearchPastEnd(b *testing.B) {
	a, _, mb := benchSeed(b, 5000)
	user := benchUser(b, a)
	req := benchHandlerReq(b, user, "/api/mail/messages?q=subject&cursor=5000")
	queries := countMailQueries(b, a)
	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		a.respondMailMessageList(rec, req, nil, "m.mailbox_id=? AND m.id LIKE 'bench-msg-%'", []any{mb})
		var page mailMessagePage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 0 || page.TotalCount != 5000 {
			b.Fatal(rec.Body.String())
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}

func TestWebmailReplyToSearchAndReadAll(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	stamp := a.now().UTC()
	const address = "team_50%+sales@example.test"
	var ids []string
	for i, reply := range []string{"Sales Desk <" + address + ">, assist@example.test", "TeamX500+sales@example.test", ""} {
		raw := "From: " + address + "\r\nTo: " + mb.Address + "\r\nReply-To: " + reply + "\r\nSubject: Quote\r\nMessage-ID: <" + newID("reply") + "@example.test>\r\n\r\nreply-to:" + address
		msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
		if err != nil {
			t.Fatal(err)
		}
		msg.MailboxID, msg.FolderID, msg.ReceivedAt = mb.ID, inbox, stamp.Add(time.Duration(i)*time.Minute)
		id, err := a.insertMessage(t.Context(), msg, files)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// A historical whitespace-only header must still be empty for has:reply-to.
	if _, err := a.db.Exec("UPDATE messages SET reply_to='   ' WHERE id=?", ids[2]); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		for _, tc := range []struct {
			key, value string
			want       []string
		}{
			{"replyTo", strings.ToUpper(address), ids[:1]},
			{"q", "replyTO:" + address, ids[:1]},
			{"q", "REPLY-TO:" + address, ids[:1]},
			{"q", "reply-to:\"sales desk\" subject:quote", ids[:1]},
			{"q", "reply-to:assist@example.test", ids[:1]},
			{"q", "has:reply-to -reply-to:assist", ids[1:2]},
			{"q", "-has:reply-to", ids[2:]},
			{"q", "-reply-to:assist", []string{ids[2], ids[1]}},
			{"q", "\"reply-to:" + address + "\"", []string{ids[2], ids[1], ids[0]}},
		} {
			path := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&" + tc.key + "=" + url.QueryEscape(tc.value)
			page := getMailMessagePage(t, client, path)
			assertMailMessageIDs(t, page.Items, tc.want)
			if endpoint == "messages" && page.TotalCount != len(tc.want) {
				t.Errorf("%s total=%d", path, page.TotalCount)
			}
		}
	}
	req := map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "reply-to:" + address}
	var res struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", req, &res); code != 200 || res.Updated != 1 || res.Remaining != 0 {
		t.Fatalf("status=%d result=%+v", code, res)
	}
	for i, id := range ids {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead != (i == 0) {
			t.Errorf("id=%s state=%+v err=%v", id, state, err)
		}
	}
}

func TestWebmailSearchFilesAndInlineImages(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(subject string, files ...AttachmentInput) string {
		t.Helper()
		return insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+newID("part")+"@example.test>", subject, nil, files)
	}
	logo := AttachmentInput{Filename: "logo.png", ContentType: "image/png", ContentID: "logo@example.test", ContentBase64: "YQ=="}
	photo := AttachmentInput{Filename: "snapshot.png", ContentType: "image/png", ContentBase64: "YQ=="}
	doc := AttachmentInput{Filename: "invoice.pdf", ContentType: "application/pdf", ContentID: "document@example.test", ContentBase64: "YQ=="}
	signature := insert("Signature", logo)
	mixed := insert("Invoice", logo, doc)
	plain := insert("Photos", photo, photo)
	empty := insert("has:file")
	for _, endpoint := range []string{"messages", "threads"} {
		for _, tc := range []struct{ q, id string }{
			{"HAS:INLINE-IMAGE -has:file", signature},
			{"has:file has:inline-image", mixed},
			{"HAS:File -has:inline-image", plain},
			{"has:attachment -has:file", signature},
			{"-has:file -has:inline-image", empty},
			{"\"has:file\"", empty},
		} {
			page := getMailMessagePage(t, client, "/api/mail/"+endpoint+"?mailboxId="+mb.ID+"&q="+url.QueryEscape(tc.q))
			assertMailMessageIDs(t, page.Items, []string{tc.id})
			if endpoint == "messages" && page.TotalCount != 1 {
				t.Errorf("%s count=%d", tc.q, page.TotalCount)
			}
		}
	}
	var result struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "has:file"}, &result); code != 200 || result.Updated != 2 || result.Remaining != 0 {
		t.Fatalf("status=%d result=%+v", code, result)
	}
	for _, id := range []string{signature, mixed, plain, empty} {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead != (id == mixed || id == plain) {
			t.Errorf("id=%s state=%+v err=%v", id, state, err)
		}
	}
}

func TestWebmailSearchDoesNotMatchRecipientJSONSyntax(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	first := insertSearchProbeMessage(t, a, mb.ID, inbox, "<first@example.test>", "Project [A]", []string{"r&d@example.test", "other@example.test"}, nil)
	wanted := insertSearchProbeMessage(t, a, mb.ID, inbox, "<second@example.test>", "Project", []string{"u0026d@example.test"}, nil)
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		for _, tc := range []struct{ field, term, want string }{
			{"q", ",", ""}, {"q", "[", first}, {"q", "[A]", first}, {"q", "-cc:0026", first}, {"cc", "]", ""}, {"to", `\`, ""}, {"participant", ",", ""},
			{"q", "u0026", wanted}, {"q", "26d", wanted}, {"q", "cc:0", wanted}, {"q", "to:U0026", wanted},
			{"q", "participant:6d@example.test", wanted},
		} {
			for _, endpoint := range []string{"messages", "threads"} {
				path := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&" + tc.field + "=" + url.QueryEscape(tc.term)
				page := getMailMessagePage(t, client, path)
				if tc.want == "" && len(page.Items) != 0 || tc.want != "" && (len(page.Items) != 1 || page.Items[0].ID != tc.want) {
					t.Errorf("fts=%t %s %s=%q got %d want %q", fts, endpoint, tc.field, tc.term, len(page.Items), tc.want)
				}
			}
		}
	}
	var result struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "cc:0026"}, &result); code != 200 || result.Updated != 1 || result.Remaining != 0 {
		t.Errorf("read-all status=%d result=%+v", code, result)
	}
}

func TestWebmailSearchRecipientHeaders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	now := a.now().UTC()
	const addr = "ops&team_50%@example.test"
	var ids []string
	for i, recipients := range []struct{ to, cc, bcc []string }{
		{[]string{addr}, nil, nil},
		{[]string{"ops&teamX500@example.test"}, []string{addr}, []string{}},
		{nil, []string{}, []string{addr}},
		{[]string{}, nil, nil},
	} {
		id, err := a.insertMessage(t.Context(), storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<" + newID("msg") + "@example.test>", From: "sender@example.test", Subject: "has:cc", To: recipients.to, CC: recipients.cc, BCC: recipients.bcc, SentAt: now, ReceivedAt: now.Add(-time.Duration(i) * time.Minute)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		for _, tc := range []struct {
			query string
			want  []string
		}{
			{"to:" + addr, ids[:3]}, {"HEADER-TO:" + strings.ToUpper(addr), ids[:1]},
			{"has:to -header-to:" + addr, ids[1:2]}, {"HAS:CC -has:bcc", ids[1:2]},
			{"has:bcc -has:to", ids[2:3]}, {"-has:to -has:cc -has:bcc", ids[3:]},
			{"header-to:26team", nil}, {`"has:cc"`, ids},
		} {
			path := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&q=" + url.QueryEscape(tc.query)
			page := getMailMessagePage(t, client, path)
			assertMailMessageIDs(t, page.Items, tc.want)
			if endpoint == "messages" && page.TotalCount != len(tc.want) {
				t.Errorf("%s total=%d", path, page.TotalCount)
			}
		}
	}
	req := map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "has:cc -header-to:" + addr}
	var res struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", req, &res); code != 200 || res.Updated != 1 || res.Remaining != 0 {
		t.Fatalf("status=%d result=%+v", code, res)
	}
	for i, id := range ids {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead != (i == 1) {
			t.Errorf("id=%s state=%+v err=%v", id, state, err)
		}
	}
}

func TestWebmailSearchAuthenticationResults(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	now := a.now().UTC()
	insert := func(n int, extra string) string {
		t.Helper()
		raw := fmt.Sprintf("From: sender@example.test\r\nTo: %s\r\nMessage-ID: <auth%d@example.test>\r\nSubject: Report\r\n%s\r\nspf:pass dkim:fail dmarc:pass", mb.Address, n, extra)
		msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
		if err != nil {
			t.Fatal(err)
		}
		msg.MailboxID, msg.FolderID, msg.ReceivedAt = mb.ID, inbox, now.Add(time.Duration(n)*time.Minute)
		id, err := a.insertMessage(t.Context(), msg, files)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	fail := insert(0, "Authentication-Results: mx.test; spf=softfail; dkim=pass; dmarc=fail\r\n")
	pass := insert(1, "In-Reply-To: <auth0@example.test>\r\nAuthentication-Results: mx.test; spf=pass; dkim=fail; dmarc=pass\r\n")
	other := insert(2, "Received-SPF: TempError (lookup)\r\nAuthentication-Results: mx.test; dkim=none\r\n")
	missing := insert(3, "")
	base := "/api/mail/messages?mailboxId=" + mb.ID + "&"
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"q=SPF:softFail+DKIM:pass", []string{fail}},
		{"spf=PASS&q=dkim:fail", []string{pass}},
		{"q=dmarc:unknown+-dkim:none", []string{missing}},
		{"dkim=none&spf=temperror", []string{other}},
		{"q=-spf:pass&dmarc=fail", []string{fail}},
		{"q=spf:pass+dmarc:fail", nil},
		{"q=%22spf:pass%22", []string{missing, other, pass, fail}},
	} {
		page := getMailMessagePage(t, client, base+tc.query)
		assertMailMessageIDs(t, page.Items, tc.want)
		if page.TotalCount != len(tc.want) {
			t.Errorf("%s total=%d", tc.query, page.TotalCount)
		}
	}
	for _, bad := range []string{"spf=typo", "dkim=pass%20extra", "dmarc=pass%25"} {
		if code := client.do("GET", base+bad, nil, nil); code != http.StatusBadRequest {
			t.Errorf("%s status=%d", bad, code)
		}
	}
	page := getMailMessagePage(t, client, "/api/mail/threads?mailboxId="+mb.ID+"&q=dmarc:fail")
	assertMailMessageIDs(t, page.Items, []string{pass})
	var thread struct {
		Items             []MailMessage
		MatchedMessageIDs []string
	}
	if code := client.do("GET", "/api/mail/messages/"+pass+"/thread?dmarc=fail", nil, &thread); code != 200 || len(thread.MatchedMessageIDs) != 1 || thread.MatchedMessageIDs[0] != fail {
		t.Fatalf("thread status=%d matches=%v", code, thread.MatchedMessageIDs)
	}
	assertMailMessageIDs(t, thread.Items, []string{fail, pass})
	var res struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "dmarc:fail"}, &res); code != 200 || res.Updated != 1 || res.Remaining != 0 {
		t.Fatalf("read status=%d result=%+v", code, res)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, client, base+"q=is:read").Items, []string{fail})
}

func TestWebmailSearchRollingCalendarPeriods(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	// Sunday in UTC, already Monday and April in the server zone.
	now := time.Date(2024, 4, 1, 1, 0, 0, 0, time.FixedZone("local", 8*3600))
	a.setNow(func() time.Time { return now })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(at string) string {
		t.Helper()
		id := insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+newID("date")+"@example.test>", "Report", nil, nil)
		if _, err := a.db.Exec("UPDATE messages SET received_at=? WHERE id=?", at, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	prev := insert("2023-12-31T23:59:59.999999999Z")
	leap := insert("2024-02-29T23:59:59.999999999Z")
	last := insert("2024-03-24T23:59:59.999999999Z")
	monday := insert("2024-03-25T00:00:00.000000000Z")
	sunday := insert("2024-03-31T23:59:59.999999999Z")
	april := insert("2024-04-01T00:00:00.000000000Z")
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct {
			q    string
			want []string
		}{
			{"q=on:this-week", []string{sunday, monday}},
			{"on=LAST-WEEK", []string{last}},
			{"q=on:this-month+-on:this-week", []string{last}},
			{"on=last-month", []string{leap}},
			{"q=on:last-year", []string{prev}},
			{"on=this-year", []string{april, sunday, monday, last, leap}},
		} {
			page := getMailMessagePage(t, client, base+tc.q)
			assertMailMessageIDs(t, page.Items, tc.want)
			if endpoint == "messages" && page.TotalCount != len(tc.want) {
				t.Errorf("%s total=%d", tc.q, page.TotalCount)
			}
		}
	}
	a.setNow(func() time.Time { return now.Add(7 * time.Hour) })
	base := "/api/mail/messages?mailboxId=" + mb.ID + "&q=on:"
	assertMailMessageIDs(t, getMailMessagePage(t, client, base+"this-week").Items, []string{april})
	assertMailMessageIDs(t, getMailMessagePage(t, client, base+"last-month").Items, []string{sunday, monday, last})
}

func TestWebmailSearchReports(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	now := a.now()
	var ids []string
	for i, media := range []string{"message/delivery-status", "message/global-delivery-status", "message/disposition-notification", "message/global-disposition-notification", "message/feedback-report", "text/plain; name=delivery-status.txt"} {
		raw := strings.Join([]string{"From: sender@example.test", "Subject: has:report", "Message-ID: <" + newID("report") + "@example.test>", "Content-Type: multipart/report; boundary=r", "",
			"--r", "Content-Type: text/plain", "", "Status update", "--r", "Content-Type: " + media, "", "Status data", "--r--", ""}, "\r\n")
		msg, files, err := a.parseMaildirMessage([]byte(raw), mb.Address)
		if err != nil {
			t.Fatal(err)
		}
		msg.MailboxID, msg.FolderID, msg.ReceivedAt = mb.ID, inbox, now.Add(time.Duration(i)*time.Minute)
		id, err := a.insertMessage(t.Context(), msg, files)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		for _, tc := range []struct {
			q    string
			want []string
		}{
			{"has:DELIVERY-report", []string{ids[1], ids[0]}},
			{"has:disposition-notification", []string{ids[3], ids[2]}},
			{"has:report -has:delivery-report -has:disposition-notification", []string{ids[4]}},
			{"has:feedback-report", []string{ids[4]}},
			{"-has:report", []string{ids[5]}},
		} {
			page := getMailMessagePage(t, client, "/api/mail/"+endpoint+"?mailboxId="+mb.ID+"&q="+url.QueryEscape(tc.q))
			assertMailMessageIDs(t, page.Items, tc.want)
			if endpoint == "messages" && page.TotalCount != len(tc.want) {
				t.Errorf("%s total=%d", tc.q, page.TotalCount)
			}
		}
	}
	var res struct{ Updated int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "has:delivery-report"}, &res); code != 200 || res.Updated != 2 {
		t.Fatalf("status=%d updated=%d", code, res.Updated)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&q=is:read").Items, []string{ids[1], ids[0]})
}

func TestWebmailSearchAddressDomains(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	stamp := a.now().UTC()
	var ids []string
	for i, field := range []string{"from", "subdomain", "to", "cc", "bcc", "decoy"} {
		msg := storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<" + field + "@example.test>", Subject: "Domain", From: "sender@notexample.test", FromName: "team@example.test", To: []string{"sales@example.test.other"}, ReceivedAt: stamp.Add(-time.Duration(i) * time.Minute), SentAt: stamp, BodyText: "support@example.test"}
		switch field {
		case "from":
			msg.From = "owner@EXAMPLE.test"
		case "subdomain":
			msg.From = "alerts@eu.mail.example.test"
		case "to":
			msg.To = append(msg.To, "one&two@example.test")
		case "cc":
			msg.CC = []string{"team@EXAMPLE.test"}
		case "bcc":
			msg.BCC = []string{"hidden@sub.example.test"}
		case "decoy":
			msg.Subject = "from-domain:example.test"
		}
		id, err := a.insertMessage(t.Context(), msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct {
			key, query string
			want       []string
		}{
			{"q", "FROM-domain:EXAMPLE.TEST.", ids[:1]},
			{"fromDomain", "*.example.test", ids[1:2]},
			{"q", "fromDomain:*.example.test", ids[1:2]},
			{"toDomain", "example.test", ids[2:4]},
			{"q", "TODOMAIN:example.test", ids[2:4]},
			{"q", "to-domain:*.example.test", ids[4:5]},
			{"participantDomain", "*.example.test", []string{ids[1], ids[4]}},
			{"q", "participantDomain:*.example.test", []string{ids[1], ids[4]}},
			{"q", "participant-domain:example.test -from-domain:example.test", ids[2:4]},
			{"q", "-participant-domain:example.test -participant-domain:*.example.test", ids[5:]},
			{"q", "\"from-domain:example.test\"", ids[5:]},
		} {
			page := getMailMessagePage(t, client, base+tc.key+"="+url.QueryEscape(tc.query))
			assertMailMessageIDs(t, page.Items, tc.want)
			if endpoint == "messages" && page.TotalCount != len(tc.want) {
				t.Errorf("%s total=%d", tc.query, page.TotalCount)
			}
		}
		for _, bad := range []string{"fromDomain=mail%40example.test", "toDomain=_.example.test", "participantDomain=example..test", "fromDomain=*example.test"} {
			if code := client.do("GET", base+bad, nil, nil); code != 400 {
				t.Errorf("%s status=%d", bad, code)
			}
		}
	}
	var result struct{ Updated int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "participant-domain:*.example.test"}, &result); code != 200 || result.Updated != 2 {
		t.Fatalf("status=%d updated=%d", code, result.Updated)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&q=is:read").Items, []string{ids[1], ids[4]})
}

// A rare report can sit behind thousands of messages with ordinary attachments.
// Two diagnostic parts on the same message must still produce one result.
func BenchmarkMailReportSearch(b *testing.B) {
	a, _, mb := benchSeed(b, 8000)
	stopTestWorkers(a)
	user := benchUser(b, a)
	for _, stmt := range []string{
		`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
  SELECT 'att-'||id,id,'notes.txt','text/plain',42,'','' FROM messages WHERE id LIKE 'bench-msg-%'`,
		`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES
  ('report1','bench-msg-0','report.txt','Message/Delivery-Status',42,'',''),
  ('report2','bench-msg-0','report.txt','message/global-delivery-status',42,'',''),
  ('meeting','bench-msg-0','invite.dat','Text/Calendar',42,'',''),
  ('meeting2','bench-msg-0','invite.ICS','application/octet-stream',42,'',''),
  ('contact','bench-msg-0','person.VCF','',42,'',''),
  ('forward','bench-msg-0','attached.dat','message/rfc822',42,'','')`,
		`INSERT INTO attachments(id,message_id,filename,content_type,content_id,size_bytes,storage_path,created_at) VALUES
  ('logo','bench-msg-0','logo.png','Image/PNG','logo',42,'',''),
  ('icon','bench-msg-0','icon.jpg','image/jpeg','icon',42,'','')`,
		"ANALYZE",
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			b.Fatal(err)
		}
	}
	queries := countMailQueries(b, a)
	for _, search := range []string{"has:report", "has:delivery-report", "mime:message/delivery-status", "has:calendar", "has:contact", "has:eml", "has:inline-image"} {
		b.Run(search, func(b *testing.B) {
			req := benchHandlerReq(b, user, "/api/mail/messages?q="+url.QueryEscape(search))
			queries.Store(0)
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.respondMailMessageList(rec, req, nil, "m.mailbox_id=?", []any{mb})
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != "bench-msg-0" {
					b.Fatalf("status=%d total=%d err=%v", rec.Code, page.TotalCount, err)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestReportSearchUsesPartialMIMEIndex(t *testing.T) {
	a, _, mb := benchSeed(t, 100)
	stopTestWorkers(a)
	for _, search := range []string{"has:report", "has:delivery-report", "has:disposition-notification", "has:feedback-report", "mime:message/*", "mime:message/rfc822"} {
		t.Run(search, func(t *testing.T) {
			filter, args, _, err := a.webmailSearchFilter(search, nil, a.now())
			if err != nil {
				t.Fatal(err)
			}
			details := messageSearchPlan(t, a, mb, filter, args)
			if !strings.Contains(details, "idx_attachments_message_mime") || strings.Contains(details, "CORRELATED") {
				t.Fatal(details)
			}
		})
	}
}

func TestSpecialAttachmentSearchUsesPartialIndex(t *testing.T) {
	a, _, mb := benchSeed(t, 100)
	stopTestWorkers(a)
	for _, search := range []string{"has:calendar", "has:contact", "has:eml", "-has:calendar"} {
		filter, args, _, err := a.webmailSearchFilter(search, nil, a.now())
		if err != nil {
			t.Fatal(err)
		}
		details := messageSearchPlan(t, a, mb, filter, args)
		if !strings.Contains(details, "idx_attachments_special_kind") || strings.Contains(details, "CORRELATED") {
			t.Errorf("%s: %s", search, details)
		}
	}
}

func TestInlineImageSearchUsesPartialIndex(t *testing.T) {
	a, ctx, mb := benchSeed(t, 100)
	stopTestWorkers(a)
	// Recreate search indexes over existing mail, including a duplicate image,
	// a blank Content-ID, and a document with a Content-ID.
	for _, stmt := range []string{
		"DROP INDEX IF EXISTS idx_attachments_inline_image",
		`INSERT INTO attachments(id,message_id,filename,content_type,content_id,size_bytes,storage_path,created_at)
   SELECT 'att-'||id,id,'notes.txt','text/plain','',42,'','' FROM messages WHERE id LIKE 'bench-msg-%'`,
		`INSERT INTO attachments(id,message_id,filename,content_type,content_id,size_bytes,storage_path,created_at) VALUES
   ('logo','bench-msg-0','logo.png','Image/PNG','logo',42,'',''),
   ('icon','bench-msg-0','icon.jpg','image/jpeg','icon',42,'',''),
   ('photo','bench-msg-1','photo.png','image/png','   ',42,'',''),
   ('doc','bench-msg-2','doc.pdf','application/pdf','doc',42,'','')`,
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := a.ensureMessageSearchFTS(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}
	for _, search := range []string{"HAS:INLINE-IMAGE", "-has:inline-image"} {
		filter, args, _, err := a.webmailSearchFilter(search, nil, a.now())
		if err != nil {
			t.Fatal(err)
		}
		details := messageSearchPlan(t, a, mb, filter, args)
		if !strings.Contains(details, "idx_attachments_inline_image") || strings.Contains(details, "CORRELATED") {
			t.Errorf("%s: %s", search, details)
		}
	}
	filter, args, _, err := a.webmailSearchFilter("has:inline-image", nil, a.now())
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		var ids string
		if err := a.db.QueryRow("SELECT group_concat(m.id) FROM messages m WHERE m.mailbox_id=?"+filter, append([]any{mb}, args...)...).Scan(&ids); err != nil || ids != want {
			t.Fatalf("matches=%q want=%q err=%v", ids, want, err)
		}
	}
	check("bench-msg-0")
	if _, err := a.db.Exec(`UPDATE attachments SET content_id=CASE WHEN id='photo' THEN 'cid' ELSE '' END WHERE id IN ('logo','icon','photo')`); err != nil {
		t.Fatal(err)
	}
	check("bench-msg-1")
}

func TestWebmailSearchFieldAlternatives(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	first := insertSearchProbeMessage(t, a, mb.ID, inbox, "<annual@example.test>", "Annual  report", nil, nil)
	second := insertSearchProbeMessage(t, a, mb.ID, inbox, "<budget@example.test>", "Quarterly numbers", []string{"finance@example.test"}, []AttachmentInput{{Filename: "budget_100%.pdf", ContentBase64: "YQ=="}})
	other := insertSearchProbeMessage(t, a, mb.ID, inbox, "<other@example.test>", "Annual report", nil, nil)
	literal := insertSearchProbeMessage(t, a, mb.ID, inbox, "<literal@example.test>", "{subject:alpha subject:beta} {unknown:foo bad:bar} {subject:annual subject:beta}", nil, nil)
	const either = `{SUBJECT:"Annual  report" filename:budget_100%}`
	for _, fts := range []bool{true, false} {
		a.messageSearchFTS = fts
		for _, endpoint := range []string{"messages", "threads"} {
			for _, tc := range []struct {
				q   string
				ids []string
			}{
				{either, []string{first, second}},
				{either + " -has:attachment", []string{first}},
				{either + " {cc:finance subject:missing}", []string{second}},
				{"synthetic -" + either + " subject:Annual", []string{other, literal}},
				{"{ cc:finance filetype:pdf }", []string{second}},
				{"{body:synthetic subject:missing} subject:quarterly", []string{second}},
				{"{subject:missing from:missing}", nil},
				{"{subject:annual subject:beta}", []string{first, other, literal}},
				{`"{subject:annual subject:beta}"`, []string{literal}},
				{"{subject:annual before:bad}", nil},
				{"{subject:annual has:attachment", nil},
				{"{unknown:foo bad:bar}", []string{literal}},
			} {
				path := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&q=" + url.QueryEscape(tc.q)
				page := getMailMessagePage(t, client, path)
				if len(page.Items) != len(tc.ids) || (endpoint == "messages" && page.TotalCount != len(tc.ids)) {
					t.Errorf("fts=%t %s %q count=%d items=%d want=%d", fts, endpoint, tc.q, page.TotalCount, len(page.Items), len(tc.ids))
					continue
				}
				for _, id := range tc.ids {
					if !mailPageContains(page.Items, id) {
						t.Errorf("%s %q missing %s", endpoint, tc.q, id)
					}
				}
			}
		}
	}
	var saved savedSearch
	if code := client.do("POST", savedSearchURL, map[string]string{"name": "Reports", "query": either}, &saved); code != 201 || saved.Query != either {
		t.Fatalf("save status=%d query=%q", code, saved.Query)
	}
	var result struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": saved.Query}, &result); code != 200 || result.Updated != 2 || result.Remaining != 0 {
		t.Fatalf("read-all status=%d result=%+v", code, result)
	}
	for _, id := range []string{first, second, other, literal} {
		if state, err := a.maildirMessageState(t.Context(), id); err != nil || state.IsRead != (id == first || id == second) {
			t.Errorf("id=%s read=%t err=%v", id, state.IsRead, err)
		}
	}
}

func TestWebmailSearchFieldAlternativesLimit(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	var fields []string
	for i := 0; i < 64; i++ {
		fields = append(fields, fmt.Sprintf("subject:term%d", i))
	}
	group := "{" + strings.Join(fields, " ") + "}"
	for _, tc := range []struct {
		q    string
		code int
	}{
		{group, 200}, {group + " is:read", 400}, {strings.TrimSuffix(group, "}") + " is:read}", 400},
		{group + " " + group, 200},
	} {
		if code := client.do("GET", "/api/mail/messages?q="+url.QueryEscape(tc.q), nil, nil); code != tc.code {
			t.Errorf("status=%d want=%d", code, tc.code)
		}
	}
}

func TestWebmailSearchExactAddresses(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	const addr = "r&d_%+team@example.test"
	stamp := a.now().UTC()
	var ids []string
	for i, field := range []string{"from", "to", "cc", "bcc", "decoy", "invalid"} {
		msg := storedMessage{MailboxID: mb.ID, FolderID: inbox, MessageUID: newID("uid"), MessageID: "<" + field + "@example.test>", Subject: "Correspondence", From: "other" + addr, FromName: addr, To: []string{addr + ".other", "r&daaaa+team@example.test"}, BodyText: addr, ReceivedAt: stamp.Add(-time.Duration(i) * time.Minute), SentAt: stamp}
		switch field {
		case "from":
			msg.From = strings.ToUpper(addr)
		case "to":
			msg.To = append(msg.To, addr)
		case "cc":
			msg.CC = []string{strings.ToUpper(addr)}
		case "bcc":
			msg.BCC = []string{addr}
		case "invalid":
			msg.Subject = "from-address:bad"
		}
		id, err := a.insertMessage(t.Context(), msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := a.db.Exec("UPDATE messages SET to_addrs='broken',cc_addrs=?,bcc_addrs=? WHERE id=?", jsonEncode(map[string]string{"recipient": addr}), jsonEncode(addr), ids[5]); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct {
			key, value string
			want       []string
		}{
			{"q", "FROM-ADDRESS:" + addr, ids[:1]},
			{"fromAddress", addr, ids[:1]},
			{"q", "toAddress:" + addr, ids[1:4]},
			{"toAddress", strings.ToUpper(addr), ids[1:4]},
			{"q", "header-to-address:" + addr, ids[1:2]},
			{"headerToAddress", addr, ids[1:2]},
			{"q", "cc-address:" + addr, ids[2:3]},
			{"ccAddress", addr, ids[2:3]},
			{"q", "bcc-address:" + addr, ids[3:4]},
			{"bccAddress", addr, ids[3:4]},
			{"participantAddress", addr, ids[:4]},
			{"q", "participant-address:" + addr + " -to-address:" + addr, ids[:1]},
			{"q", "-{fromAddress:" + addr + " to-address:" + addr + "}", ids[4:]},
			{"q", "from-address:bad", ids[5:]},
			{"q", "from:" + addr, ids},
		} {
			page := getMailMessagePage(t, client, base+tc.key+"="+url.QueryEscape(tc.value))
			assertMailMessageIDs(t, page.Items, tc.want)
			if endpoint == "messages" && page.TotalCount != len(tc.want) {
				t.Errorf("query=%s count=%d", tc.key, page.TotalCount)
			}
		}
		for _, bad := range []string{"not-an-address", "*@example.test,other@example.test", "A <user@example.test>", "one@two@three.test", "user@%.test"} {
			if code := client.do("GET", base+"fromAddress="+url.QueryEscape(bad), nil, nil); code != 400 {
				t.Errorf("invalid %q status=%d", bad, code)
			}
		}
	}
	var result struct{ Updated int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": "to-address:" + addr + " -cc-address:" + addr}, &result); code != 200 || result.Updated != 2 {
		t.Fatalf("status=%d updated=%d", code, result.Updated)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&q=is:read").Items, []string{ids[1], ids[3]})
}

func TestWebmailSearchExactInternationalAddresses(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	const raw = "From: Équipe@example.test\r\nTo: Åsa@example.test\r\nCc: Óscar@example.test\r\nBcc: Ümit@example.test\r\nMessage-ID: <international@example.test>\r\n\r\nHello"
	msg, _, err := a.parseMaildirMessage([]byte(raw), mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	msg.MailboxID, msg.FolderID = mb.ID, inbox
	id, err := a.insertMessage(t.Context(), msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct{ key, value string }{
			{"fromAddress", "Équipe@example.test"}, {"toAddress", "Åsa@example.test"},
			{"ccAddress", "Óscar@EXAMPLE.TEST"}, {"bccAddress", "ÜMIT@example.test"},
			{"q", "participant-address:Équipe@example.test"}, {"q", "header-to-address:Åsa@example.test"},
		} {
			page := getMailMessagePage(t, client, base+tc.key+"="+url.QueryEscape(tc.value))
			if len(page.Items) != 1 || page.Items[0].ID != id {
				t.Errorf("%s %s=%s: matches=%d", endpoint, tc.key, tc.value, len(page.Items))
			}
		}
	}
}

func seedExactSenderSearch(tb testing.TB, n int) (*App, string, string) {
	tb.Helper()
	a, mb, inbox := seedSparseFolderFilters(tb, n)
	if _, err := a.db.Exec(`UPDATE messages SET from_addr=CASE WHEN rowid%100=0 THEN 'Team@example.test' ELSE id||'@example.test' END WHERE id LIKE 'bench-msg-%'`); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		tb.Fatal(err)
	}
	return a, mb, inbox
}

func TestMessageSearchExactSenderIndex(t *testing.T) {
	a, mb, inbox := seedExactSenderSearch(t, 500)
	clause, args, _, err := a.webmailSearchFilter("from-address:TEAM@example.test", nil, a.now())
	if err != nil {
		t.Fatal(err)
	}
	plan := messageSearchPlan(t, a, mb, " AND m.folder_id=?"+clause, append([]any{inbox}, args...))
	if !strings.Contains(plan, "idx_messages_mailbox_sender") {
		t.Fatal(plan)
	}
}

func BenchmarkExactSenderSearch(b *testing.B) {
	a, mb, _ := seedExactSenderSearch(b, 8000)
	benchmarkFolderSearchIndex(b, a, mb, "fromAddress=team@example.test", "idx_messages_mailbox_sender")
}

func TestWebmailSearchReceivedTimestamps(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	// 同一个本地时间在秋季回拨时出现两次。显式偏移必须能区分这两个时刻。
	start := time.Date(2025, 11, 2, 5, 30, 0, 100000001, time.UTC)
	var ids []string
	for _, d := range []time.Duration{-time.Nanosecond, 0, time.Hour - time.Nanosecond, time.Hour} {
		ids = append(ids, insertPaginationTestMessage(t, a, mb, inbox, start.Add(d), false))
	}
	const lower = "2025-11-02T01:30:00.100000001-04:00"
	const upper = "2025-11-02T01:30:00.100000001-05:00"
	const query = "after:" + lower + " before:" + upper
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		for _, tc := range []struct {
			query string
			want  []string
		}{
			{"q=" + url.QueryEscape(query), []string{ids[2], ids[1]}},
			{"after=" + lower + "&before=" + upper, []string{ids[2], ids[1]}},
			{"after=" + url.QueryEscape("2025-11-02T14:30:00.1+08:00") + "&before=2025-11-03", []string{ids[3], ids[2]}},
			{"q=-after:2025-11-02T05:30:00.100000001Z", []string{ids[0]}},
			{"q=" + url.QueryEscape("{before:"+lower+" after:"+upper+"}"), []string{ids[3], ids[0]}},
		} {
			t.Run(endpoint+"/"+tc.query, func(t *testing.T) {
				page := getMailMessagePage(t, client, base+tc.query)
				assertMailMessageIDs(t, page.Items, tc.want)
				if endpoint == "messages" && page.TotalCount != len(tc.want) {
					t.Errorf("total=%d", page.TotalCount)
				}
			})
		}
		for _, bad := range []string{"2025-11-02T05:30:00", "2025-11-02T05:30:00.1234567890Z", "2025-11-02T05:30:00+24:00", "9999-12-31T23:30:00-01:00", "0001-01-01T00:00:00+01:00"} {
			if code := client.do("GET", base+"before="+url.QueryEscape(bad), nil, nil); code != 400 {
				t.Errorf("before=%s status=%d", bad, code)
			}
		}
	}
	var result struct{ Updated, Remaining int }
	if code := client.do("POST", "/api/mail/read-all", map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "q": query}, &result); code != 200 || result.Updated != 2 || result.Remaining != 0 {
		t.Fatalf("read all status=%d result=%+v", code, result)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mb.ID+"&filter=read").Items, []string{ids[2], ids[1]})
}

func TestWebmailSearchReceivedTimeZone(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	// The New York date is still March 9 while the UTC date is March 10.
	now := time.Date(2025, 3, 10, 2, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mb.ID)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insert := func(at string) string {
		t.Helper()
		stamp, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			t.Fatal(err)
		}
		return insertPaginationTestMessage(t, a, mb, inbox, stamp, false)
	}
	yearEnd := insert("2025-01-01T04:59:59.999999999Z")
	newYear := insert("2025-01-01T05:00:00Z")
	monthEnd := insert("2025-03-01T04:59:59.999999999Z")
	monthStart := insert("2025-03-01T05:00:00Z")
	before := insert("2025-03-09T04:59:59.999999999Z")
	start := insert("2025-03-09T05:00:00Z")
	end := insert("2025-03-10T03:59:59.999999999Z")
	after := insert("2025-03-10T04:00:00Z")
	last := insert("9999-12-31T23:59:59.999999999Z")
	const zone = "America/New_York"
	for _, endpoint := range []string{"messages", "threads"} {
		base := "/api/mail/" + endpoint + "?mailboxId=" + mb.ID + "&"
		assertMailMessageIDs(t, getMailMessagePage(t, client, base+"q=on:today").Items, []string{after, end})
		for _, tc := range []struct {
			query string
			want  []string
		}{
			{"q=on:today", []string{end, start}},
			{"on=2025-03-09", []string{end, start}},
			{"q=after:2025-03-09+before:2025-03-10", []string{end, start}},
			{"after=2025-03-09T05:00:00Z&before=2025-03-10", []string{end, start}},
			{"q=on:this-week", []string{end, start, before}},
			{"on=last-month", []string{monthEnd}},
			{"on=this-month", []string{after, end, start, before, monthStart}},
			{"on=last-year", []string{yearEnd}},
			{"on=2025-01", []string{newYear}},
			{"on=9999-12", []string{last}},
		} {
			t.Run(endpoint+"/"+tc.query, func(t *testing.T) {
				page := getMailMessagePage(t, client, base+"receivedTimeZone="+zone+"&"+tc.query)
				assertMailMessageIDs(t, page.Items, tc.want)
				if endpoint == "messages" && page.TotalCount != len(tc.want) {
					t.Errorf("total=%d, want %d", page.TotalCount, len(tc.want))
				}
			})
		}
		for _, bad := range []string{"", "Local", "../UTC", "Unknown/Zone", zone + "&receivedTimeZone=UTC"} {
			if code := client.do("GET", base+"on=today&receivedTimeZone="+bad, nil, nil); code != http.StatusBadRequest {
				t.Errorf("%s invalid zone %q status=%d", endpoint, bad, code)
			}
		}
	}
	// The date was skipped when Samoa changed sides of the date line.
	apiaStart := insert("2011-12-30T10:00:00Z")
	base := "/api/mail/messages?mailboxId=" + mb.ID + "&"
	assertMailMessageIDs(t, getMailMessagePage(t, client, base+"receivedTimeZone=Pacific/Apia&on=2011-12-30").Items, nil)
	assertMailMessageIDs(t, getMailMessagePage(t, client, base+"receivedTimeZone=Pacific/Apia&on=2011-12-31").Items, []string{apiaStart})

	var result struct{ Updated, Remaining int }
	for _, bad := range []map[string]any{
		{"q": "on:today", "receivedTimeZone": "Local"},
		{"receivedTimeZone": zone},
		{"receivedTimeZone": zone, "on": "2025-02-29"},
	} {
		bad["mailboxId"], bad["folder"] = mb.ID, "Inbox"
		if code := client.do("POST", "/api/mail/read-all", bad, nil); code != http.StatusBadRequest {
			t.Fatalf("read all invalid criteria %v status=%d", bad, code)
		}
	}
	action := map[string]any{"mailboxId": mb.ID, "folder": "Inbox", "receivedTimeZone": zone, "q": "on:today", "preview": true}
	if code := client.do("POST", "/api/mail/read-all", action, &result); code != http.StatusOK || result.Updated != 0 || result.Remaining != 2 {
		t.Fatalf("read all preview status=%d result=%+v", code, result)
	}
	delete(action, "q")
	action["after"], action["before"], action["preview"] = "2025-03-09", "2025-03-10", false
	if code := client.do("POST", "/api/mail/read-all", action, &result); code != http.StatusOK || result.Updated != 2 || result.Remaining != 0 {
		t.Fatalf("read all status=%d result=%+v", code, result)
	}
	assertMailMessageIDs(t, getMailMessagePage(t, client, base+"filter=read").Items, []string{end, start})
}
