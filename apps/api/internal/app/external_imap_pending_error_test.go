package app

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func newExternalIMAPPendingErrorTestApp(t *testing.T, driver string) (*App, externalIMAPAccountRecord) {
	t.Helper()
	if driver == databaseDriverSQLite {
		a := newTestApp(t)
		stopTestWorkers(a)
		_, mailbox := defaultAdminUserAndMailbox(t, a)
		return a, insertExternalIMAPPendingTestAccount(t, a, "pending_errors", mailbox.UserID, mailbox.ID)
	}
	a := labelFixture(t, driver)
	cfg := *a.config()
	cfg.DataDir, cfg.MaildirRoot = t.TempDir(), t.TempDir()
	a.setConfig(cfg)
	a.log, a.policy = slog.Default(), NewHTMLPolicy()
	return a, insertExternalIMAPPendingTestAccount(t, a, "pending_errors", "u", "a")
}

func TestExternalIMAPPendingFetchErrorText(t *testing.T) {
	for _, driver := range []string{databaseDriverSQLite, databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a, account := newExternalIMAPPendingErrorTestApp(t, driver)
			base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
			a.setNow(func() time.Time { return base })
			var uid uint32
			for _, tc := range []struct{ name, input, want string }{
				{"short", "读取邮件失败", "读取邮件失败"},
				{"ascii limit", strings.Repeat("a", 500), strings.Repeat("a", 500)},
				{"long ascii", strings.Repeat("a", 501), strings.Repeat("a", 500)},
				{"long chinese", strings.Repeat("错", 200), strings.Repeat("错", 166)},
				{"complete boundary", strings.Repeat("a", 497) + "错误", strings.Repeat("a", 497) + "错"},
				{"partial boundary", strings.Repeat("a", 498) + "错误", strings.Repeat("a", 498)},
				{"four byte boundary", strings.Repeat("a", 497) + "📬", strings.Repeat("a", 497)},
				{"text column bytes", "远程\xff返回\x00错误", "远程返回错误"},
			} {
				for _, retry := range []bool{false, true} {
					stage := "insert"
					if retry {
						stage = "retry"
					}
					t.Run(tc.name+"/"+stage, func(t *testing.T) {
						uid++
						row := externalIMAPPendingFetch{uid: uid, retry: retry}
						wantAttempts, delay := 1, 5*time.Minute
						if retry {
							due := base.Add(-time.Minute)
							seedExternalIMAPPendingRow(t, a, account.ID, 7, uid, due)
							row.attempts, row.next = 1, due.Format(time.RFC3339Nano)
							wantAttempts, delay = 2, 15*time.Minute
						}
						if err := a.recordExternalIMAPPendingFetch(t.Context(), account.ID, "INBOX", 7, row, errors.New(tc.input)); err != nil {
							t.Fatal("persist pending error:", err)
						}
						var message, next string
						var attempts int
						if err := a.db.QueryRowContext(t.Context(), `SELECT last_error,attempts,next_attempt_at FROM external_imap_pending_fetches
							WHERE account_id=? AND remote_folder='INBOX' AND uid_validity=7 AND uid=?`, account.ID, uid).Scan(&message, &attempts, &next); err != nil {
							t.Fatal(err)
						}
						if message != tc.want || !utf8.ValidString(message) || len(message) > 500 || strings.IndexByte(message, 0) >= 0 {
							t.Errorf("stored error bytes=%d valid UTF-8=%t contains NUL=%t, want expected text of %d bytes", len(message), utf8.ValidString(message), strings.IndexByte(message, 0) >= 0, len(tc.want))
						}
						if attempts != wantAttempts || !parseTime(next).Equal(base.Add(delay)) {
							t.Errorf("attempts=%d next=%q, want %d at %s", attempts, next, wantAttempts, base.Add(delay))
						}
					})
				}
			}
		})
	}
}

type externalIMAPPendingErrorTestClient struct {
	externalIMAPPendingTestClient
	cause    error
	metadata bool
}

func (c *externalIMAPPendingErrorTestClient) FetchNew(ctx context.Context, folder string, afterUID uint32, limit int) ([]externalIMAPRemoteMessage, error) {
	if c.metadata && c.cause != nil && afterUID == 0 && limit == 1 {
		return nil, c.cause
	}
	return c.externalIMAPPendingTestClient.FetchNew(ctx, folder, afterUID, limit)
}

func (c *externalIMAPPendingErrorTestClient) FetchRaw(ctx context.Context, folder string, uid uint32) ([]byte, externalIMAPRemoteMessage, error) {
	if uid == 1 && c.cause != nil {
		return nil, externalIMAPRemoteMessage{}, c.cause
	}
	return c.externalIMAPPendingTestClient.FetchRaw(ctx, folder, uid)
}

func TestExternalIMAPPendingLongErrorAllowsSyncProgress(t *testing.T) {
	for _, driver := range []string{databaseDriverSQLite, databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			for _, stage := range []string{"metadata", "body"} {
				t.Run(stage, func(t *testing.T) {
					a, account := newExternalIMAPPendingErrorTestApp(t, driver)
					base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
					a.setNow(func() time.Time { return base })
					client := &externalIMAPPendingErrorTestClient{
						externalIMAPPendingTestClient: externalIMAPPendingTestClient{
							items: uidValidityRescanItems("pending-error-"+stage, 1, 7, 3),
							raw:   map[uint32][]byte{}, uidValidity: 7,
						},
						cause: errors.New(strings.Repeat("无法读取邮件", 40)), metadata: stage == "metadata",
					}
					client.raw[1], client.items[0].Raw = client.items[0].Raw, nil
					folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
					if err := a.saveExternalIMAPFolderState(t.Context(), account.ID, folder.Name, "", 7, 2, base.Format(time.RFC3339Nano)); err != nil {
						t.Fatal(err)
					}
					for _, uid := range []uint32{1, 2} {
						seedExternalIMAPPendingRow(t, a, account.ID, 7, uid, base.Add(-time.Minute))
					}
					sync := func(wantImported, wantFailed int) {
						t.Helper()
						imported, skipped, failed, err := a.syncExternalIMAPFolder(t.Context(), account, client, folder)
						if err != nil || imported != wantImported || skipped != 0 || failed != wantFailed {
							t.Fatalf("sync imported=%d skipped=%d failed=%d err=%v, want %d/0/%d", imported, skipped, failed, err, wantImported, wantFailed)
						}
					}
					sync(2, 1) // UID 2 retries successfully; UID 3 arrives through the incremental scan.
					var message, next string
					var attempts int
					if err := a.db.QueryRow(`SELECT last_error,attempts,next_attempt_at FROM external_imap_pending_fetches WHERE account_id=? AND uid=1`, account.ID).Scan(&message, &attempts, &next); err != nil {
						t.Fatal(err)
					}
					if !utf8.ValidString(message) || len(message) != 498 || attempts != 2 || !parseTime(next).Equal(base.Add(15*time.Minute)) {
						t.Errorf("pending error bytes=%d valid UTF-8=%t attempts=%d next=%q", len(message), utf8.ValidString(message), attempts, next)
					}
					sync(0, 0) // The failing UID must respect the newly persisted backoff.
					a.setNow(func() time.Time { return base.Add(15 * time.Minute) })
					client.cause = nil
					sync(1, 0)
					var pending, mapped int
					if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?", account.ID).Scan(&pending); err != nil {
						t.Fatal(err)
					}
					if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_messages WHERE account_id=? AND local_message_id<>''", account.ID).Scan(&mapped); err != nil {
						t.Fatal(err)
					}
					state, err := a.loadExternalIMAPFolderState(t.Context(), account.ID, folder.Name)
					if err != nil || pending != 0 || mapped != 3 || state.LastUID != 3 {
						t.Errorf("pending=%d mapped=%d lastUID=%d err=%v, want 0/3/3", pending, mapped, state.LastUID, err)
					}
				})
			}
		})
	}
}
