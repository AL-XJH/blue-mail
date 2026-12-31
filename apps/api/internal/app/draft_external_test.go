package app

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func externalDraftFixture(t *testing.T, driver string) *App {
	t.Helper()
	a := labelFixture(t, driver)
	cfg := *a.config()
	cfg.DataDir = t.TempDir()
	a.setConfig(cfg)
	a.policy = NewHTMLPolicy()
	a.log = slog.Default()
	if _, err := a.db.Exec("UPDATE folders SET name='Drafts',role='drafts' WHERE id='f'"); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestExternalDraftAttachments(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := externalDraftFixture(t, driver)
			now := time.Now().UTC()
			attachments := []AttachmentInput{
				{Filename: "old.txt", ContentType: "text/plain", ContentBase64: "YWJj"},
				{Filename: "logo.png", ContentType: "image/png", ContentID: "图@example.test", ContentBase64: "AA=="},
			}
			id, err := a.insertMessage(t.Context(), storedMessage{
				MailboxID: "a", FolderID: "f", MessageUID: newID("test"), ReceivedAt: now, SentAt: now,
			}, attachments)
			if err != nil {
				t.Fatal(err)
			}
			var size, count, headers int64
			err = a.db.QueryRow(draftAttachmentTotalsSQL(driver), id).Scan(&size, &count, &headers)
			if err != nil || size != 4 || count != 2 || headers != draftAttachmentHeaderBytes(attachments) {
				t.Fatalf("attachment bytes/count/header bytes = %d/%d/%d: %v", size, count, headers, err)
			}
			path := func(name, cid string) string {
				t.Helper()
				var p, contentID string
				if err := a.db.QueryRow("SELECT storage_path,content_id FROM attachments WHERE message_id=? AND filename=?", id, name).Scan(&p, &contentID); err != nil || contentID != cid {
					t.Fatal("attachment", name, err)
				}
				if _, err := os.Stat(p); err != nil {
					t.Fatal(err)
				}
				return p
			}
			old := path("old.txt", "")
			logo := path("logo.png", "图@example.test")
			save := func(extra string, want int) {
				t.Helper()
				r := httptest.NewRequest(http.MethodPost, "/api/mail/drafts/"+id, strings.NewReader(`{"mailboxId":"a","text":"updated"`+extra+"}"))
				rc := chi.NewRouteContext()
				rc.URLParams.Add("id", id)
				ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rc)
				ctx = context.WithValue(ctx, userContextKey, &User{ID: "u"})
				w := httptest.NewRecorder()
				a.handleSaveDraft(w, r.WithContext(ctx))
				if w.Code != want {
					t.Fatalf("save draft HTTP %d, want %d", w.Code, want)
				}
			}
			save("", 200)
			if path("old.txt", "") != old || path("logo.png", "图@example.test") != logo {
				t.Fatal("omitting attachments replaced them")
			}
			const replace = `,"attachments":[{"filename":"new.txt","contentType":"text/plain","contentBase64":"eA=="}]`
			cfg := *a.config()
			bad := cfg
			bad.DataDir = old // A regular file forces the replacement write to fail.
			a.setConfig(bad)
			save(replace, 500)
			a.setConfig(cfg)
			if path("old.txt", "") != old || path("logo.png", "图@example.test") != logo {
				t.Fatal("failed replacement lost old attachments")
			}
			save(replace, 200)
			fresh := path("new.txt", "")
			save(`,"attachments":[]`, 200)
			for _, p := range []string{old, logo, fresh} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatal("old file retained", err)
				}
			}
			save("", 200)
			if err := a.db.QueryRow("SELECT COUNT(*) FROM attachments WHERE message_id=?", id).Scan(&count); err != nil || count != 0 {
				t.Fatal("attachments remaining", count, err)
			}
		})
	}
}

func TestExternalScheduledSend(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			ctx := t.Context()
			now := time.Now().UTC()
			for _, batch := range []string{"", strings.Repeat("批", 128)} {
				item := ScheduledSend{MailboxID: "a", SendAt: now, Status: "pending"}
				ok, _, err := a.insertScheduledSend(ctx, "u", &item, scheduledSendPayload{BatchID: batch}, queueTimestamp(now), nil)
				if !ok || err != nil {
					t.Fatal("insert", err)
				}
				claim, err := a.claimScheduledSend(ctx, item.ID, queueTimestamp(now))
				if err != nil || claim == nil || claim.batchID != batch {
					t.Fatal("claim", err)
				}
				if again, err := a.claimScheduledSend(ctx, item.ID, queueTimestamp(now)); err != nil || again != nil {
					t.Fatal("claimed twice", err)
				}
			}
		})
	}
}

func TestExternalSingleDraftScheduleRetry(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := externalDraftFixture(t, driver)
			ctx := t.Context()
			draft, err := a.messageByID(ctx, "m", false)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			item := ScheduledSend{MailboxID: draft.MailboxID, DraftID: draft.ID, SendAt: now.Add(time.Hour), Status: "pending"}
			p := scheduledSendPayload{MailboxID: item.MailboxID, DraftID: item.DraftID, To: []string{"one@example.test"}, Subject: "edit", Text: "before"}
			if ok, _, err := a.insertScheduledSend(ctx, "u", &item, p, queueTimestamp(now), draft); !ok || err != nil {
				t.Fatal("insert", err)
			}
			edit := mailComposeInput{To: p.To, Text: "after", HTML: plainMailHTML("after")}
			if err := a.refreshPendingScheduledSendContent(ctx, "u", draft.ID, edit, p.Subject, nil); err != nil {
				t.Fatal(err)
			}
			p.Text, p.HTML = edit.Text, edit.HTML
			for _, status := range []string{"pending", "sending"} {
				if status == "sending" {
					if claim, err := a.claimScheduledSend(ctx, item.ID, queueTimestamp(item.SendAt)); err != nil || claim == nil {
						t.Fatal("claim", err)
					}
				}
				retry := item
				if ok, _, err := a.insertScheduledSend(ctx, "u", &retry, p, queueTimestamp(now), draft); ok || err != nil || retry.ID != item.ID {
					t.Fatalf("%s retry inserted=%t same ID=%t err=%v", status, ok, retry.ID == item.ID, err)
				}
			}
		})
	}
}

func TestExternalScheduledBatchDraftEdit(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := externalDraftFixture(t, driver)
			ctx := t.Context()
			draft, err := a.messageByID(ctx, "m", false)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			insert := func(recipient, text, draftID string) (bool, error) {
				t.Helper()
				item := ScheduledSend{MailboxID: draft.MailboxID, DraftID: draftID, SendAt: now.Add(time.Hour), Status: "pending"}
				payload := scheduledSendPayload{MailboxID: item.MailboxID, DraftID: draftID, BatchID: "edit", To: []string{recipient}, Subject: "batch edit", Text: text, HTML: plainMailHTML(text)}
				ok, capped, err := a.insertScheduledSend(ctx, "u", &item, payload, queueTimestamp(now), draft)
				if capped {
					t.Fatal("unexpected batch limit")
				}
				return ok, err
			}
			if ok, err := insert("first@example.test", "before", draft.ID); !ok || err != nil {
				t.Fatal("head", ok, err)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/mail/drafts/"+draft.ID, strings.NewReader(
				`{"mailboxId":"a","subject":"batch edit","text":"after"}`))
			rc := chi.NewRouteContext()
			rc.URLParams.Add("id", draft.ID)
			ctx = context.WithValue(ctx, chi.RouteCtxKey, rc)
			ctx = context.WithValue(ctx, userContextKey, &User{ID: "u"})
			w := httptest.NewRecorder()
			a.handleSaveDraft(w, r.WithContext(ctx))
			if w.Code != http.StatusOK {
				t.Fatalf("save draft HTTP=%d, want 200", w.Code)
			}
			if ok, err := insert("late@example.test", "before", ""); ok || err != errMessageSourceChanged {
				t.Fatal("stale", ok, err)
			}
			if ok, err := insert("late@example.test", "after", ""); !ok || err != nil {
				t.Fatal("updated", ok, err)
			}
			if ok, err := insert("late@example.test", "after", ""); ok || err != nil {
				t.Fatal("replay", ok, err)
			}
		})
	}
}
