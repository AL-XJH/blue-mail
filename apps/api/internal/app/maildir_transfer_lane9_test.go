package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 管理端转移邮箱时不拿邮件锁。让转移恰好落在 Maildir 改名成功之后、
// 写事务开始之前，覆盖锁内首次权限检查仍然通过的情况。
func TestLane9MailboxTransferAfterMaildirRename(t *testing.T) {
	for _, action := range []string{"open", "star", "move"} {
		t.Run(action, func(t *testing.T) {
			a, admin, primary := newAdminPaginationTest(t)
			root := t.TempDir()
			a.updateConfig(func(c *Config) { c.MaildirRoot = root })
			ctx := t.Context()
			password := "Fixture-3!" + newID("test")
			box := createTestMailbox(t, admin, primary.DomainID, "handover", "Handover", password, nil)
			old := loginAs(t, admin.server, box.Address, password)
			id, _, inbox := insertInboxMessage(t, a, ctx, box.ID, "<handover@example.test>", false)
			archive, err := a.ensureFolder(ctx, box.ID, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			rescan := func() {
				t.Helper()
				if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
					t.Fatal(err)
				}
			}
			rescan()
			state := func() maildirMessageState {
				t.Helper()
				s, err := a.maildirMessageState(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			folder := func(fid string) MailFolder {
				t.Helper()
				f, err := a.folderByID(ctx, fid, box.ID)
				if err != nil {
					t.Fatal(err)
				}
				return *f
			}
			original, src, dst := state(), folder(inbox), folder(archive)
			raw, err := os.ReadFile(original.RawPath)
			if err != nil || len(raw) == 0 {
				t.Fatalf("read original: %v", err)
			}
			path := "/api/mail/messages/" + id
			var payload any
			method, want := http.MethodGet, http.StatusNotFound
			target := maildirPathWithFlags(original.RawPath, true, false)
			switch action {
			case "star":
				path += "/star"
				method, payload = http.MethodPost, map[string]bool{"starred": true}
				target = maildirPathWithFlags(original.RawPath, false, true)
			case "move":
				path += "/move"
				method, payload, want = http.MethodPost, map[string]string{"folder": "Archive"}, http.StatusConflict
				base := filepath.Dir(filepath.Dir(original.RawPath))
				target = maildirPathWithFlags(filepath.Join(maildirFolderPath(base, "Archive"), "cur", filepath.Base(original.RawPath)), false, false)
			}
			checkFiles := func(present, missing string) {
				t.Helper()
				got, err := os.ReadFile(present)
				if err != nil || !bytes.Equal(got, raw) {
					t.Fatalf("mail bytes changed or missing: %v", err)
				}
				if _, err := os.Stat(missing); !os.IsNotExist(err) {
					t.Fatalf("unexpected extra file: %v", err)
				}
			}
			transferred := false
			instance := interleaveBeforeEachTransaction(t, a, func() {
				// 打开邮件先用独立事务读取详情。按实际改名时机触发转移，
				// 避免把详情读取误当成已读标记的写事务。
				if transferred {
					return
				}
				if _, err := os.Stat(target); os.IsNotExist(err) {
					return
				}
				checkFiles(target, original.RawPath)
				if code := admin.do("POST", "/api/admin/mailboxes/"+box.ID, map[string]string{"userId": primary.UserID}, nil); code != http.StatusOK {
					t.Fatalf("transfer code=%d", code)
				}
				transferred = true
			})
			body := ""
			if payload != nil {
				body = jsonEncode(payload)
			}
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(old.cookie)
			w := httptest.NewRecorder()
			instance.Router().ServeHTTP(w, req)
			if !transferred || w.Code != want {
				t.Fatalf("transferred=%t stale response=%d want=%d", transferred, w.Code, want)
			}
			checkRollback := func() {
				t.Helper()
				checkFiles(original.RawPath, target)
				if state() != original || folder(inbox) != src || folder(archive) != dst {
					t.Fatal("rollback changed flags, counts, UID allocation or MODSEQ")
				}
			}
			checkRollback()
			rescan()
			checkRollback()
			if code := old.do("GET", "/api/mail/messages/"+id+"?markRead=0", nil, nil); code != http.StatusNotFound {
				t.Fatalf("former owner detail=%d", code)
			}
			if code := admin.do(method, path, payload, nil); code != http.StatusOK {
				t.Fatalf("new owner action=%d", code)
			}
			rescan()
			checkFiles(target, original.RawPath)
			after := state()
			if after.RawPath != target || after.IsRead != (action == "open") || after.IsStarred != (action == "star") {
				t.Fatalf("new owner flags read=%t star=%t", after.IsRead, after.IsStarred)
			}
			src.HighestModSeq++
			if action == "open" {
				src.UnreadCount--
			}
			if action == "move" {
				src.TotalCount--
				src.UnreadCount--
				dst.TotalCount++
				dst.UnreadCount++
				dst.HighestModSeq++
				dst.UIDNext++
				if after.FolderID != archive || after.IMAPUID != dst.UIDNext-1 || after.IMAPModSeq != dst.HighestModSeq {
					t.Fatal("move used unexpected destination metadata")
				}
			} else if after.FolderID != inbox || after.IMAPUID != original.IMAPUID || after.IMAPModSeq != src.HighestModSeq {
				t.Fatal("flag update changed UID or skipped MODSEQ")
			}
			if folder(inbox) != src || folder(archive) != dst {
				t.Fatalf("after retry inbox=%+v archive=%+v want=%+v/%+v", folder(inbox), folder(archive), src, dst)
			}
		})
	}
}
