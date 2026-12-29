package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The waiting reader has already loaded the Inbox row. A second instance
// archives it and sets one flag before the first instance takes its lock.
func TestLane9PersistedFlagsAfterConcurrentArchive(t *testing.T) {
	for _, action := range []string{"open", "mark-read", "star"} {
		t.Run(action, func(t *testing.T) {
			a, ctx, box := invariantFixture(t)
			stopTestWorkers(a)
			_, owner := testServerClient(t, a)
			id, _, inbox := insertInboxMessage(t, a, ctx, box, "<moved@example.test>", false)
			archive, err := a.ensureFolder(ctx, box, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			rescan := func() {
				t.Helper()
				a.maildirRuns = maildirFullScanEvery - 1
				if scan, err := a.syncMaildirOnceDetailed(ctx); err != nil || scan.FileErrors != 0 || scan.Imported != 0 {
					t.Fatalf("scan: errors=%d imports=%d err=%v", scan.FileErrors, scan.Imported, err)
				}
			}
			rescan()
			folder := func(fid string) MailFolder {
				t.Helper()
				f, err := a.folderByID(ctx, fid, box)
				if err != nil {
					t.Fatal(err)
				}
				return *f
			}
			state := func() maildirMessageState {
				t.Helper()
				row, err := a.maildirMessageState(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return row
			}
			before := state()
			raw, err := os.ReadFile(before.RawPath)
			if err != nil || len(raw) == 0 {
				t.Fatalf("original MIME: %v", err)
			}
			source, dest := folder(inbox), folder(archive)
			path := "/api/mail/messages/" + id
			method, url := http.MethodPost, path+"/"+action
			if action == "open" {
				method, url = http.MethodGet, path
			}
			waiting := cloneTestApp(a)
			router := waiting.Router()
			unlock := sync.OnceFunc(waiting.lockMaildirMessage(id))
			request := httptest.NewRequest(method, url, nil)
			request.AddCookie(owner.cookie)
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				router.ServeHTTP(w, request)
			}()
			finish := sync.OnceFunc(func() { unlock(); <-done })
			defer finish()
			waitForMaildirLockWaiters(t, waiting, id, 1)
			post := func(suffix string, body any) {
				t.Helper()
				if code := owner.do("POST", path+suffix, body, nil); code != http.StatusOK {
					t.Fatalf("%s: HTTP %d", suffix, code)
				}
			}
			post("/move", map[string]string{"folder": "Archive"})
			if action == "star" {
				post("/mark-read", map[string]bool{"read": true})
			} else {
				post("/star", map[string]bool{"starred": true})
			}
			intermediate := state()
			if intermediate.FolderID != archive || intermediate.IsRead != (action == "star") || intermediate.IsRead == intermediate.IsStarred {
				t.Fatal("second request did not set exactly the complementary flag in Archive")
			}
			finish()
			if w.Code != http.StatusOK {
				t.Fatalf("waiting request: %d", w.Code)
			}
			if action == "open" {
				var msg MailMessage
				if err := json.Unmarshal(w.Body.Bytes(), &msg); err != nil || msg.ID != id || !msg.IsRead {
					t.Fatalf("automatic read: read=%t err=%v", msg.IsRead, err)
				}
			} else {
				var result struct{ OK, Read, Starred bool }
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !result.OK || (action == "star" && !result.Starred) || (action == "mark-read" && !result.Read) {
					t.Fatalf("%s receipt=%+v err=%v", action, result, err)
				}
			}
			source.TotalCount--
			source.UnreadCount--
			source.HighestModSeq++
			dest.TotalCount++
			dest.UIDNext++
			dest.HighestModSeq += 3 // move, then one change per flag
			check := func() {
				t.Helper()
				row := state()
				if row.FolderID != archive || !row.IsRead || !row.IsStarred || row.IMAPUID != dest.UIDNext-1 || row.IMAPModSeq != dest.HighestModSeq {
					t.Fatalf("flags=%t/%t UID=%d seq=%d want=%d", row.IsRead, row.IsStarred, row.IMAPUID, row.IMAPModSeq, dest.HighestModSeq)
				}
				if folder(inbox) != source || folder(archive) != dest {
					t.Fatalf("folder counts or versions changed: Inbox %+v want %+v Archive %+v want %+v", folder(inbox), source, folder(archive), dest)
				}
				_, _, flags, _ := splitMaildirName(filepath.Base(row.RawPath))
				data, err := os.ReadFile(row.RawPath)
				if err != nil || !bytes.Equal(raw, data) || !strings.Contains(flags, "S") || !strings.Contains(flags, "F") {
					t.Fatalf("archive MIME flags=%s err=%v", flags, err)
				}
				for _, old := range []string{before.RawPath, intermediate.RawPath} {
					if _, err := os.Stat(old); !os.IsNotExist(err) {
						t.Fatalf("stale Maildir file: %v", err)
					}
				}
			}
			check()
			post("/mark-read", map[string]bool{"read": true})
			post("/star", map[string]bool{"starred": true})
			rescan()
			check()
			var fresh MailMessage
			if code := owner.do("GET", path+"?markRead=0", nil, &fresh); code != 200 || fresh.ID != id || fresh.FolderID != archive || !fresh.IsRead || !fresh.IsStarred || fresh.IMAPModSeq != dest.HighestModSeq || fresh.IMAPUID != dest.UIDNext-1 {
				t.Fatalf("fresh detail HTTP %d folder=%s read=%t starred=%t seq=%d", code, fresh.Folder, fresh.IsRead, fresh.IsStarred, fresh.IMAPModSeq)
			}
		})
	}
}
