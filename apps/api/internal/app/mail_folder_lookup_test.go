package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestDetachedMirrorFolderCanBeOpenedByListedName(t *testing.T) {
	for _, remote := range []string{"Work/2026", strings.Repeat("年", 42)} {
		t.Run(remote, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
			_, client := testServerClient(t, a)
			_, mailbox := defaultAdminUserAndMailbox(t, a)
			_, account := seedExternalIMAPUIDBatch(t, a, 0)
			account.Name = "UID batch"
			account.StorageMode = externalIMAPStorageLocal
			ctx := t.Context()
			mirrorName := a.externalIMAPLocalFolderName(ctx, account, remote)
			folderID := reconcileTestFolder(t, a, mailbox.ID, mirrorName, "")
			reconcileTestState(t, a, account.ID, remote, folderID, 1)
			messageID := insertExternalMappedMessage(t, a, mailbox.ID, folderID, account.ID, remote, "kept-local-copy")
			rawPath := writeMirrorCleanupCopy(t, a, messageID)
			raw, err := os.ReadFile(rawPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.reconcileExternalIMAPFolders(ctx, account, []externalIMAPRemoteFolder{{Name: "INBOX", UIDValidity: 2}}); err != nil {
				t.Fatal(err)
			}
			folder, err := a.folderByID(ctx, folderID, mailbox.ID)
			if err != nil || !strings.HasSuffix(folder.Name, externalIMAPDetachedFolderSuffix) {
				t.Fatalf("detached folder=%+v err=%v", folder, err)
			}
			if code := client.do(http.MethodPost, "/api/mail/folders", map[string]string{"name": folder.Name}, nil); code != http.StatusBadRequest {
				t.Errorf("create custom folder with retained name: HTTP %d, want 400", code)
			}
			for _, scope := range []struct{ folders, messages string }{
				{"/api/mail/folders", "/api/mail/messages"},
				{"/api/mail/folders-all", "/api/mail/messages-all"},
			} {
				var list struct{ Items []MailFolder }
				if code := client.do(http.MethodGet, scope.folders, nil, &list); code != http.StatusOK {
					t.Fatalf("list folders: HTTP %d", code)
				}
				listedName := ""
				for _, item := range list.Items {
					if item.Name == folder.Name && item.TotalCount == 1 {
						listedName = item.Name
					}
				}
				if listedName == "" {
					t.Fatalf("detached folder missing from %s: %+v", scope.folders, list.Items)
				}
				for _, name := range []string{listedName, strings.ToLower(listedName)} {
					var page mailMessagePage
					code := client.do(http.MethodGet, scope.messages+"?folder="+url.QueryEscape(name), nil, &page)
					if code != http.StatusOK || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != messageID {
						t.Errorf("open %s folder %q: HTTP %d total=%d items=%d, want its one local copy", scope.messages, name, code, page.TotalCount, len(page.Items))
					}
				}
			}
			if after, err := os.ReadFile(rawPath); err != nil || string(after) != string(raw) {
				t.Fatalf("listing changed retained raw copy: err=%v", err)
			}
			if got := trackedRawPath(t, a, messageID); got != rawPath {
				t.Fatalf("listing changed raw path: %q, want %q", got, rawPath)
			}
			var result struct{ Updated, Remaining int }
			code := client.do(http.MethodPost, "/api/mail/read-all", map[string]any{"mailboxId": mailbox.ID, "folder": folder.Name}, &result)
			if code != http.StatusOK || result.Updated != 1 || result.Remaining != 0 {
				t.Errorf("mark retained folder read: HTTP %d updated=%d remaining=%d", code, result.Updated, result.Remaining)
			}
			var read int
			if err := a.db.QueryRowContext(ctx, "SELECT is_read FROM messages WHERE id=?", messageID).Scan(&read); err != nil || read != 1 {
				t.Errorf("retained message read=%d err=%v, want 1", read, err)
			}
		})
	}
}

func TestStoredFolderLookupBoundaries(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	const stored = "外部 · Work/2026（远端已删除）"
	if _, err := a.ensureFolder(t.Context(), mailbox.ID, stored); err != nil {
		t.Fatal(err)
	}
	calls := countDeliverySQL(t, a)
	request := benchHandlerReq(t, user, "/api/mail/messages")
	for _, mailboxID := range []string{mailbox.ID, ""} {
		for _, tc := range []struct {
			name, raw, want string
			status          int
			queries         int64
		}{
			{"normal", "  Work\tItems  ", "Work Items", http.StatusOK, 0},
			{"stored", stored, stored, http.StatusOK, 1},
			{"case and whitespace", "  " + strings.ToLower(stored) + "  ", strings.ToLower(stored), http.StatusOK, 1},
			{"missing nested", "Missing/2026", "", http.StatusBadRequest, 1},
			{"missing long", strings.Repeat("A", 49), "", http.StatusBadRequest, 1},
		} {
			t.Run(mailboxID+"/"+tc.name, func(t *testing.T) {
				calls.Store(0)
				w := httptest.NewRecorder()
				got, ok := a.mailFolderNameForLookup(w, request, mailboxID, tc.raw)
				if got != tc.want || ok != (tc.status == http.StatusOK) || w.Code != tc.status || calls.Load() != tc.queries {
					t.Fatalf("lookup name=%q ok=%v HTTP %d queries=%d; want %q HTTP %d queries=%d", got, ok, w.Code, calls.Load(), tc.want, tc.status, tc.queries)
				}
				if inUse := a.db.Stats().InUse; inUse != 0 {
					t.Fatalf("lookup retained %d database connections", inUse)
				}
			})
		}
		ctx, cancel := context.WithCancel(request.Context())
		cancel()
		w := httptest.NewRecorder()
		if name, ok := a.mailFolderNameForLookup(w, request.WithContext(ctx), mailboxID, stored); name != "" || ok || w.Code != http.StatusInternalServerError {
			t.Errorf("canceled lookup name=%q ok=%v HTTP %d", name, ok, w.Code)
		}
	}
	if _, err := a.db.Exec("ALTER TABLE folders RENAME TO unavailable_folders"); err != nil {
		t.Fatal(err)
	}
	for _, mailboxID := range []string{mailbox.ID, ""} {
		w := httptest.NewRecorder()
		if name, ok := a.mailFolderNameForLookup(w, request, mailboxID, stored); name != "" || ok || w.Code != http.StatusInternalServerError {
			t.Errorf("failed lookup name=%q ok=%v HTTP %d", name, ok, w.Code)
		}
	}
}
