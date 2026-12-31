package app

import (
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

func TestExternalDatabasePermanentDelete(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			cfg := *a.config()
			cfg.DataDir = t.TempDir()
			a.setConfig(cfg)
			a.log = slog.Default()
			ctx := t.Context()
			const tombstones = "external_imap_deleted_messages"
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := a.db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			count := func(app *App, query string, want int) {
				t.Helper()
				var n int
				if err := app.db.QueryRowContext(ctx, query).Scan(&n); err != nil || n != want {
					t.Fatalf("count = %d, want %d: %v (%s)", n, want, err, query)
				}
			}
			deleteMail := func(expected []externalIMAPRemoteMapping) error {
				return a.deleteMessageVersion(ctx, &MailMessage{ID: "m", MailboxID: "a", FolderID: "f", Folder: "Trash"}, nil, expected)
			}
			restore := func() *App {
				t.Helper()
				const limit = 1 << 24
				path := filepath.Join(t.TempDir(), "native.jsonl")
				cut, err := prepareNativeDatabaseCut(ctx, *a.config(), path, limit)
				if err != nil {
					t.Fatal("export:", err)
				}
				cut.Close()
				dst := labelTestDatabase(t, driver)
				if _, _, err := restoreNativeDatabaseRows(ctx, *dst.config(), path, limit); err != nil {
					t.Fatal("restore:", err)
				}
				return dst
			}
			if err := deleteMail(nil); err != nil {
				t.Fatal("permanent delete without mappings:", err)
			}
			count(a, "SELECT COUNT(*) FROM messages WHERE id='m'", 0)
			exec("INSERT INTO messages(id,mailbox_id,folder_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at) VALUES('m','a','f','uid','mid','','','[]','','','','','','','')")
			exec("DROP TABLE " + tombstones)
			dst := restore()
			count(dst, "SELECT COUNT(*) FROM "+tombstones, 0)
			count(dst, "SELECT COUNT(*) FROM messages WHERE id='m'", 1)
			for range 2 {
				if err := initializeExternalSchema(ctx, a.db, driver); err != nil {
					t.Fatal("start over existing schema:", err)
				}
			}
			exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,payload_json,send_at,status,created_at,updated_at,batch_id) VALUES
 ('head','u','a','m','{}','','pending','','','batch'),
 ('next','u','a',NULL,'{}','','pending','','','batch'),
 ('claimed','u','a',NULL,'{}','','sending','','claim','batch'),
 ('other','u','b',NULL,'{}','','pending','','','batch')`)

			exec("INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,created_at,updated_at) VALUES('acc','u','a','Remote','imap.example.test',993,'tls','u','','','')")
			exec("INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at) VALUES('acc','Trash',4294967295,4294967294,'m','',''),('acc','Other',2,3,'m','','')")
			exec("INSERT INTO " + tombstones + "(account_id,remote_folder,uid_validity,uid,created_at) VALUES('acc','Trash',4294967295,4294967294,'2000-01-01T00:00:00Z')")
			expected := []externalIMAPRemoteMapping{
				{AccountID: "acc", RemoteFolder: "Trash", UIDValidity: 4294967295, UID: 4294967294},
				{AccountID: "acc", RemoteFolder: "Other", UIDValidity: 2, UID: 3},
			}
			// A failure after the tombstone write must roll back the mappings as well.
			guard := "CREATE TABLE delete_guard(id VARCHAR(64) PRIMARY KEY, message_id VARCHAR(64) NOT NULL, FOREIGN KEY (message_id) REFERENCES messages(id))"
			if driver == databaseDriverMySQL {
				guard += " ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"
			}
			exec(guard)
			exec("INSERT INTO delete_guard VALUES('keep','m')")
			if err := deleteMail(expected); err == nil || !strings.Contains(err.Error(), "delete_guard") {
				t.Fatalf("expected the delete guard to reject deletion: %v", err)
			}
			count(a, "SELECT COUNT(*) FROM messages WHERE id='m'", 1)
			count(a, "SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id='m'", 2)
			count(a, "SELECT COUNT(*) FROM "+tombstones, 1)
			count(a, "SELECT COUNT(*) FROM scheduled_sends WHERE mailbox_id='a' AND payload_json='{}' AND batch_revoked=0", 3)
			exec("DROP TABLE delete_guard")
			if err := deleteMail(expected); err != nil {
				t.Fatal("permanent delete with mappings:", err)
			}
			count(a, "SELECT COUNT(*) FROM messages WHERE id='m'", 0)
			count(a, "SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id='m'", 0)
			count(a, "SELECT COUNT(*) FROM "+tombstones, 2)
			count(a, "SELECT COUNT(*) FROM "+tombstones+" WHERE remote_folder='Trash' AND created_at='2000-01-01T00:00:00Z'", 1)
			count(a, "SELECT COUNT(*) FROM scheduled_sends WHERE mailbox_id='a' AND status='canceled' AND draft_id IS NULL AND payload_json='' AND batch_revoked=1", 2)
			count(a, "SELECT COUNT(*) FROM scheduled_sends WHERE id='claimed' AND status='sending' AND updated_at='claim' AND payload_json=''", 1)
			count(a, "SELECT COUNT(*) FROM scheduled_sends WHERE id='other' AND status='pending' AND payload_json='{}'", 1)
			dst = restore()
			count(dst, "SELECT COUNT(*) FROM "+tombstones, 2)
		})
	}
}
