package app

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type externalIMAPWorkerTestClient struct {
	externalIMAPSyncTestClient
	listFolders func(context.Context) ([]externalIMAPRemoteFolder, error)
}

func (c *externalIMAPWorkerTestClient) ListFolders(ctx context.Context) ([]externalIMAPRemoteFolder, error) {
	return c.listFolders(ctx)
}

type externalIMAPWorkerTestFactory struct {
	client     externalIMAPClient
	accountIDs []string
}

func (f *externalIMAPWorkerTestFactory) openExternalIMAPClient(_ context.Context, account externalIMAPAccountRecord) (externalIMAPClient, error) {
	f.accountIDs = append(f.accountIDs, account.ID)
	return f.client, nil
}

func TestSyncDueExternalIMAPAccountsReleasesConnectionBeforeSync(t *testing.T) {
	for _, cancelSync := range []bool{false, true} {
		name := "complete"
		if cancelSync {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPEnabled = true })
			if got := a.db.Stats().MaxOpenConnections; got != 1 {
				t.Fatalf("SQLite max open connections = %d, want 1", got)
			}
			_, mailbox := defaultAdminUserAndMailbox(t, a)
			accounts := []struct {
				id      string
				mode    string
				enabled int
			}{
				{"ximap_worker_first", externalIMAPStorageLocal, 1},
				{"ximap_worker_second", externalIMAPStorageLocal, 1},
				{"ximap_worker_disabled", externalIMAPStorageLocal, 0},
				{"ximap_worker_remote", externalIMAPStorageRemote, 1},
			}
			for i, account := range accounts {
				now := a.now().UTC().Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
				if _, err := a.db.ExecContext(t.Context(), `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
					VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, account.id, mailbox.UserID, mailbox.ID, "Worker test", "imap.example.test", 993, externalIMAPTLS, "remote@example.test", "unused", account.mode, 1, account.enabled, "idle", now, now); err != nil {
					t.Fatal(err)
				}
			}

			started := make(chan struct{}, 1)
			resume := make(chan struct{})
			factory := &externalIMAPWorkerTestFactory{client: &externalIMAPWorkerTestClient{
				listFolders: func(ctx context.Context) ([]externalIMAPRemoteFolder, error) {
					select {
					case started <- struct{}{}:
					default:
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-resume:
						return nil, nil
					}
				},
			}}
			a.externalIMAP = factory
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			done := make(chan struct{})
			go func() {
				defer close(done)
				a.syncDueExternalIMAPAccounts(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				<-done
			})
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("sync could not acquire the SQLite connection to reach the IMAP client")
			}

			// Network synchronization must not retain the only SQLite connection.
			probeCtx, probeCancel := context.WithTimeout(t.Context(), time.Second)
			defer probeCancel()
			if err := a.checkDatabaseReady(probeCtx); err != nil {
				t.Fatalf("database unavailable during IMAP network wait: %v", err)
			}
			if err := a.checkSchemaReady(probeCtx); err != nil {
				t.Fatalf("schema unavailable during IMAP network wait: %v", err)
			}
			var messageCount int
			if err := a.db.QueryRowContext(probeCtx, `SELECT COUNT(*) FROM messages`).Scan(&messageCount); err != nil {
				t.Fatalf("local mail query blocked during IMAP network wait: %v", err)
			}

			if cancelSync {
				cancel()
			} else {
				close(resume)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("sync did not exit after completion or cancellation")
			}
			wantIDs := []string{"ximap_worker_first"}
			if !cancelSync {
				wantIDs = append(wantIDs, "ximap_worker_second")
			}
			if !reflect.DeepEqual(factory.accountIDs, wantIDs) {
				t.Fatalf("synced accounts = %v, want %v", factory.accountIDs, wantIDs)
			}
			verifyCtx, verifyCancel := context.WithTimeout(t.Context(), time.Second)
			defer verifyCancel()
			if err := a.checkDatabaseReady(verifyCtx); err != nil {
				t.Fatalf("database unavailable after sync exits: %v", err)
			}
			if !cancelSync {
				var successfulRuns int
				if err := a.db.QueryRowContext(verifyCtx, `SELECT COUNT(*) FROM external_imap_sync_runs WHERE status='ok'`).Scan(&successfulRuns); err != nil || successfulRuns != len(wantIDs) {
					t.Fatalf("successful sync runs = %d, want %d; error = %v", successfulRuns, len(wantIDs), err)
				}
			}
		})
	}
}

func TestExternalIMAPAccountChangesDuringSync(t *testing.T) {
	a, _, admin := newExternalReadSyncTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	id, _, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{41})
	url := "/api/me/external-imap-accounts/" + id
	update := map[string]any{"mailboxId": mb.ID, "name": "replacement", "host": "imap.example.test", "username": "new@example.test", "password": "test-new-password", "tlsMode": externalIMAPTLS, "storageMode": externalIMAPStorageLocal}
	// LIST 尚未返回时变更账号。旧连接还会写入快照和游标，必须先让本次同步结束。
	factory := &externalIMAPWorkerTestFactory{client: &externalIMAPWorkerTestClient{listFolders: func(context.Context) ([]externalIMAPRemoteFolder, error) {
		if code := admin.do(http.MethodPost, url, update, nil); code != http.StatusConflict {
			t.Errorf("replace during sync returned %d", code)
		}
		if code := admin.do(http.MethodDelete, url, nil, nil); code != http.StatusConflict {
			t.Errorf("delete during sync returned %d", code)
		}
		return []externalIMAPRemoteFolder{{Name: "INBOX", UIDValidity: 7}}, nil
	}}}
	a.externalIMAP = factory
	if _, err := a.syncExternalIMAPAccount(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := a.db.QueryRow("SELECT count(*) FROM external_imap_messages WHERE account_id=? AND local_message_id=?", id, ids[0]).Scan(&count); err != nil || count != 1 {
		t.Fatalf("lost original mapping: count=%d err=%v", count, err)
	}
	if code := admin.do(http.MethodPost, url, update, nil); code != http.StatusOK {
		t.Fatalf("replace after sync returned %d", code)
	}
	if err := a.db.QueryRow("SELECT count(*) FROM external_imap_folder_states WHERE account_id=?", id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("replacement retained cursor: count=%d err=%v", count, err)
	}
	if code := admin.do(http.MethodDelete, url, nil, nil); code != http.StatusOK {
		t.Fatalf("delete after sync returned %d", code)
	}
}

func seedExternalIMAPPoll(tb testing.TB, a *App, n int) {
	tb.Helper()
	_, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,last_sync_at,created_at,updated_at)
 SELECT printf('poll-%05d',i),mb.user_id,mb.id,'poll','imap.example.test',993,'tls','test','unused',
 CASE WHEN i%2=0 THEN printf('2025-01-01T00:00:00.%09dZ',i) END,printf('2025-01-01T00:00:00.%09dZ',i), '2025-01-01T00:00:00Z'
 FROM seq CROSS JOIN (SELECT id,user_id FROM mailboxes LIMIT 1) mb`, n)
	if err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkExternalIMAPWorkerPoll(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedExternalIMAPPoll(b, a, 10000)
	calls.Store(0)
	for b.Loop() {
		ids, err := a.dueExternalIMAPAccountIDs(b.Context())
		if err != nil || len(ids) != 10 || ids[0] != "poll-00001" || ids[9] != "poll-00010" {
			b.Fatalf("ids=%v err=%v", ids, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestExternalIMAPWorkerPollOrder(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	seedExternalIMAPPoll(t, a, 16)
	for _, stmt := range []string{
		"UPDATE external_imap_accounts SET last_status='reauth' WHERE id='poll-00001'",
		"UPDATE external_imap_accounts SET enabled=0 WHERE id='poll-00002'",
		"UPDATE external_imap_accounts SET storage_mode='remote' WHERE id='poll-00003'",
		"UPDATE external_imap_accounts SET last_sync_at='2026-01-01T00:00:00Z' WHERE id='poll-00004'",
		"UPDATE external_imap_accounts SET last_sync_at='2024-01-01T00:00:00Z' WHERE id IN ('poll-00015','poll-00016')",
	} {
		if _, err := a.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := a.dueExternalIMAPAccountIDs(t.Context())
	want := []string{"poll-00015", "poll-00016", "poll-00005", "poll-00006", "poll-00007", "poll-00008", "poll-00009", "poll-00010", "poll-00011", "poll-00012"}
	if err != nil || !reflect.DeepEqual(ids, want) {
		t.Fatalf("poll=%v want=%v err=%v", ids, want, err)
	}
	rows, err := a.db.Query("EXPLAIN QUERY PLAN " + externalIMAPPollSQL)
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
	if !strings.Contains(plan, "idx_external_imap_poll") || strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("expected ordered worker poll, got %s", plan)
	}
}
