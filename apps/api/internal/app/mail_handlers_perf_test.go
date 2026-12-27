package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestActiveRecipientDomainsUsesOneQueryForRepeatedDomains(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	queries := countMailQueries(t, a)

	active, err := a.activeRecipientDomains(context.Background(), []string{
		"one@blue-mail.local",
		"two@blue-mail.local",
		"three@example.invalid",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !active["blue-mail.local"] || active["example.invalid"] {
		t.Fatalf("active domains = %#v", active)
	}
	if got := queries.Load(); got != 1 {
		t.Fatalf("domain lookup queries = %d, want 1", got)
	}
}

func TestScheduledSendListBatchesPreviewQueries(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	for i := 0; i < scheduledSendPreviewBatchSize*2+1; i++ {
		if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,payload_json,send_at,status,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?)`, fmt.Sprintf("perf-scheduled-%03d", i), user.ID, mailbox.ID, `{"subject":"subject","to":["recipient@example.test"],"text":"body"}`, now, "pending", now, now); err != nil {
			t.Fatal(err)
		}
	}
	queries := countMailQueries(t, a)
	rec := httptest.NewRecorder()
	req := benchHandlerReq(t, user, "/api/mail/scheduled-sends?mailboxId="+mailbox.ID)
	a.handleScheduledSends(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := queries.Load(); got > 6 {
		t.Fatalf("scheduled list queries = %d, want <= 6", got)
	}
}

func BenchmarkOpenLocalMail(b *testing.B) {
	for _, name := range []string{"owner", "custom-share"} {
		b.Run(name, func(b *testing.B) {
			a, mailboxID, _ := seedSharedLabels(b)
			user := benchUser(b, a)
			if name == "custom-share" {
				user = &User{ID: "guest"}
			}
			const id = "bench-msg-0"
			queries := countMailQueries(b, a)
			req := withChiParam(benchHandlerReq(b, user, "/api/mail/messages/"+id+"?mailboxId="+mailboxID+"&markRead=0"), "id", id)
			b.ReportAllocs()
			for b.Loop() {
				rec := httptest.NewRecorder()
				a.handleMailMessage(rec, req)
				if rec.Code != 200 {
					b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestOpenLocalMailBoundsShareQueries(t *testing.T) {
	a, mailboxID, _ := seedSharedLabels(t)
	const id = "bench-msg-0"
	if _, err := a.db.Exec(`UPDATE mailbox_shares SET allow_attachments=0 WHERE id='shared'`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES('file',?,'private.pdf','application/pdf',10,'','')`, id); err != nil {
		t.Fatal(err)
	}
	user := &User{ID: "guest"}
	queries := countMailQueries(t, a)
	request := func(thread bool) *httptest.ResponseRecorder {
		path := "/api/mail/messages/" + id
		if thread {
			path += "/thread"
		}
		req := withChiParam(benchHandlerReq(t, user, path+"?mailboxId="+mailboxID+"&markRead=0"), "id", id)
		rec := httptest.NewRecorder()
		if thread {
			a.handleMailMessageThread(rec, req)
		} else {
			a.handleMailMessage(rec, req)
		}
		return rec
	}
	rec := request(false)
	var msg MailMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &msg); rec.Code != http.StatusOK || err != nil || msg.BodyText != "body text" || len(msg.Attachments) != 0 || len(msg.Labels) != 2 || msg.Labels[0].Name != "first" || msg.Labels[1].Name != "last" {
		t.Fatalf("status=%d err=%v body=%s", rec.Code, err, rec.Body.String())
	}
	if got := queries.Swap(0); got != 6 {
		t.Fatalf("shared detail issued %d queries, want 6", got)
	}
	rec = request(true)
	var page mailMessagePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil || len(page.Items) != 4 || len(page.Items[0].Labels) != 2 {
		t.Fatalf("status=%d err=%v body=%s", rec.Code, err, rec.Body.String())
	}
	if got := queries.Load(); got != 6 {
		t.Fatalf("shared thread detail issued %d queries, want 6", got)
	}
}

func BenchmarkOwnedMessageLookup(b *testing.B) {
	a, _, _ := seedSharedLabels(b)
	req := benchHandlerReq(b, benchUser(b, a), "/api/mail/messages/bench-msg-0")
	queries := countMailQueries(b, a)
	for _, full := range []bool{false, true} {
		b.Run(fmt.Sprintf("body=%t", full), func(b *testing.B) {
			queries.Store(0)
			for b.Loop() {
				if _, err := a.loadMessageForRequest(req, "bench-msg-0", full); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

func TestOwnedMessageLookupScopesMetadataAndDetails(t *testing.T) {
	a, mb, _ := seedSharedLabels(t)
	const id = "bench-msg-0"
	if _, err := a.db.Exec("INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES('file',?,'sample.pdf','application/pdf',10,'','')", id); err != nil {
		t.Fatal(err)
	}
	owner := benchHandlerReq(t, benchUser(t, a), "/")
	guest := benchHandlerReq(t, &User{ID: "guest"}, "/")
	queries := countMailQueries(t, a)
	meta, err := a.loadMessageForRequest(owner, id, false)
	if err != nil || meta.MailboxID != mb || meta.Folder != "Inbox" || !meta.IsStarred || meta.BodyText != "" || len(meta.Labels) != 0 {
		t.Fatalf("metadata=%+v err=%v", meta, err)
	}
	if n := queries.Swap(0); n != 1 {
		t.Fatalf("metadata queries=%d, want 1", n)
	}
	full, err := a.loadMessageForRequest(owner, id, true)
	if err != nil || full.BodyText != "body text" || len(full.Labels) != 3 || len(full.Attachments) != 1 {
		t.Fatalf("detail=%+v err=%v", full, err)
	}
	if n := queries.Load(); n > 4 {
		t.Fatalf("detail queries=%d, want <=4", n)
	}
	for _, body := range []bool{false, true} {
		if msg, err := a.loadMessageForRequest(guest, id, body); err == nil || msg != nil {
			t.Fatalf("shared reader passed owner check, body=%v", body)
		}
	}
	if _, err := a.db.Exec("UPDATE domains SET status='disabled' WHERE id=(SELECT domain_id FROM mailboxes WHERE id=?)", mb); err != nil {
		t.Fatal(err)
	}
	if msg, err := a.loadMessageForRequest(owner, id, false); err == nil || msg != nil {
		t.Fatal("disabled domain allowed mutation")
	}
}

func BenchmarkSaveDraftTokenRetry(b *testing.B) {
	a, ctx, mb := benchSeed(b, 8000)
	stopTestWorkers(a)
	user := benchUser(b, a)
	folder, err := a.ensureFolder(ctx, mb, "Drafts")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET folder_id=?,draft_token='compose' WHERE id='bench-msg-7999'", folder); err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		b.Fatal(err)
	}
	payload := fmt.Sprintf(`{"mailboxId":%q,"subject":"retry","text":"body","clientToken":"compose"}`, mb)
	queries := countMailQueries(b, a)
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/api/mail/drafts", strings.NewReader(payload))
		rec := httptest.NewRecorder()
		a.handleSaveDraft(rec, req.WithContext(context.WithValue(req.Context(), userContextKey, user)))
		var msg MailMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &msg); err != nil || rec.Code != http.StatusOK || msg.ID != "bench-msg-7999" || msg.Subject != "retry" {
			b.Fatal(rec.Body.String())
		}
	}
	b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
}
