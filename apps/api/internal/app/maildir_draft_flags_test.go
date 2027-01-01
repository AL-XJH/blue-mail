package app

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaildirDraftSavePublishesDraftFlag(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	check := func() {
		t.Helper()
		path := trackedRawPath(t, a, draft.ID)
		if !strings.HasSuffix(path, maildirFlagSeparator()+"DS") || filepath.Base(filepath.Dir(path)) != "cur" {
			t.Errorf("draft file = %q; want cur file with DS flags", path)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	check()
	if code := client.do(http.MethodPost, "/api/mail/drafts/"+draft.ID, map[string]any{
		"mailboxId": draft.MailboxID, "subject": "edited draft", "text": "new body",
	}, nil); code != http.StatusOK {
		t.Fatalf("save status = %d", code)
	}
	check()
}

func TestMaildirDraftSaveRetainsClientFlags(t *testing.T) {
	for _, tc := range []struct {
		name, sep, source, want string
		starred                 bool
	}{
		{"native", maildirFlagSeparator(), "DFRSta,extra=FS", "DRSat,extra=FS", false},
		{"alternate_separator", "!2,", "zTDRFSaa,extra=keep", "DFRSTaz,extra=keep", true},
		{"missing_draft_flag", maildirFlagSeparator(), "FRa", "DRSa", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, client, draft := draftConsistencyFixture(t)
			original := trackedRawPath(t, a, draft.ID)
			path := filepath.Join(filepath.Dir(original), "client-state"+tc.sep+tc.source)
			if err := os.Rename(original, path); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET raw_path=?,is_read=0,is_starred=? WHERE id=?", path, boolInt(tc.starred), draft.ID); err != nil {
				t.Fatal(err)
			}
			before, err := a.maildirMessageState(t.Context(), draft.ID)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				body := fmt.Sprintf("edited version %d", i)
				if code := client.do(http.MethodPost, "/api/mail/drafts/"+draft.ID, map[string]any{
					"mailboxId": draft.MailboxID, "subject": "edited draft", "text": body,
				}, nil); code != http.StatusOK {
					t.Fatalf("save status = %d", code)
				}
				next := trackedRawPath(t, a, draft.ID)
				if !strings.HasSuffix(next, maildirFlagSeparator()+tc.want) {
					t.Errorf("saved file = %q; want flags %q", next, tc.want)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("replaced file still exists: %v", err)
				}
				raw, err := os.ReadFile(next)
				if err != nil {
					t.Fatal(err)
				}
				parsed, _, err := a.parseMaildirMessage(raw, "owner@example.test")
				if err != nil || strings.TrimSpace(parsed.BodyText) != body {
					t.Fatalf("saved body = %q, want %q: %v", parsed.BodyText, body, err)
				}
				if _, err := a.syncMaildirOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
				after, err := a.maildirMessageState(t.Context(), draft.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.RawPath != next || after.FolderID != before.FolderID || after.IMAPUID != before.IMAPUID || after.IMAPModSeq <= before.IMAPModSeq || !after.IsRead || after.IsStarred != tc.starred {
					t.Errorf("save/sync changed message state: before=%+v after=%+v", before, after)
				}
				path = next
				before = after
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil || len(entries) != 1 {
				t.Fatalf("draft directory has %d entries: %v", len(entries), err)
			}
		})
	}
}

func TestMaildirRebuildFlagsStayInSameFolder(t *testing.T) {
	for _, tc := range []struct {
		name, source, target, want string
	}{
		{"draft_rewrite", "Drafts", "Drafts", "DRat,extra=keep"},
		{"inbox_rewrite", "Inbox", "Inbox", "Rat,extra=keep"},
		{"archive_rewrite", "Archive", "Archive", "Rat,extra=keep"},
		{"rebuild_into_drafts", "Inbox", "Drafts", "D"},
		{"rebuild_into_sent", "Drafts", "Sent", ""},
		{"rebuild_into_archive", "Drafts", "Archive", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, box, _, _, _ := maildirCrashFixture(t)
			stopTestWorkers(a)
			source, err := a.ensureFolder(t.Context(), box, tc.source)
			if err != nil {
				t.Fatal(err)
			}
			target, err := a.ensureFolder(t.Context(), box, tc.target)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := insertCrashFixtureMessage(t, a, box, source, "<rewrite-flags@example.test>")
			original := trackedRawPath(t, a, id)
			path := filepath.Join(filepath.Dir(filepath.Dir(original)), "cur", "client-state"+maildirFlagSeparator()+"Rat,extra=keep")
			if err := os.Rename(original, path); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id=?", path, id); err != nil {
				t.Fatal(err)
			}
			if source != target {
				// Exercise MIME reconstruction after the original file disappears.
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.writeMessageToNewMaildirFolder(t.Context(), id, target); err != nil {
				t.Fatal(err)
			}
			next := trackedRawPath(t, a, id)
			if !strings.HasSuffix(next, maildirFlagSeparator()+tc.want) {
				t.Errorf("rebuilt file = %q; want flags %q", next, tc.want)
			}
			if filepath.Base(filepath.Dir(next)) != "cur" {
				t.Errorf("rebuilt file = %q; want cur directory", next)
			}
			if _, err := os.Stat(next); err != nil {
				t.Fatal(err)
			}
		})
	}
}
