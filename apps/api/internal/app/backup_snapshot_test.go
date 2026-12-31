package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/online"
	"filippo.io/age"
)

type onlineSnapshotFixture struct {
	db         *sql.DB
	cfg        Config
	workspace  string
	raw, draft string
	unindexed  string
	attachment string
	rawBytes   []byte
	privateKey []byte
}

func snapshotFixture(t *testing.T) onlineSnapshotFixture {
	t.Helper()
	draft := backupDraftFixture(t, nil)
	db := draft.live
	_, err := db.Exec(`ALTER TABLE mailboxes ADD COLUMN domain_id TEXT;
		ALTER TABLE mailboxes ADD COLUMN local_part TEXT;
		CREATE TABLE domains(id TEXT PRIMARY KEY,name TEXT,status TEXT,dkim_selector TEXT,dkim_public_key TEXT,dkim_private_key TEXT);
		UPDATE mailboxes SET domain_id='domain_fixture',local_part='owner';
		INSERT INTO folders VALUES('fld_inbox','mb_backup','Inbox','inbox');`)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := generateDKIMMaterial()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO domains VALUES('domain_fixture','capture.example.test','active','blue-mail',?,?)`, public, private); err != nil {
		t.Fatal(err)
	}
	mail := t.TempDir()
	write := func(relative string, data []byte) string {
		t.Helper()
		name := filepath.Join(mail, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-time.Minute)
		if err := os.Chtimes(name, past, past); err != nil {
			t.Fatal(err)
		}
		return name
	}
	rawBytes := []byte("From: sender@example.test\r\nTo: owner@capture.example.test\r\nSubject: Synthetic received\r\nMessage-ID: <original@example.test>\r\nX-Synthetic-Trace: retain-exactly\r\n\r\noriginal received body\r\n")
	raw := write("capture.example.test/owner/Maildir/new/received-stable", rawBytes)
	oldDraft := write("capture.example.test/owner/Maildir/.Drafts/cur/draft-stable", []byte("Subject: old live draft MIME\r\n\r\nnot the frozen draft body"))
	unindexed := write("capture.example.test/owner/Maildir/new/unindexed", []byte("Subject: not indexed yet\r\n\r\nsynthetic delivery"))
	catchall := write("capture.example.test/__unregistered__/Maildir/new/catchall", []byte("Subject: synthetic catchall\r\n\r\ncatchall bytes"))
	if _, err := db.Exec(`UPDATE messages SET raw_path=? WHERE id=?`, oldDraft, backupDraftFixtureID); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ id, mailbox, folder, recipient, raw string }{
		{"msg_received", "mb_backup", "fld_inbox", "", raw},
		{"msg_catchall", "", "", "missing@capture.example.test", catchall},
	} {
		_, err := db.Exec(`INSERT INTO messages VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, item.id, item.mailbox, item.folder, item.recipient, "uid_"+item.id, "<"+item.id+"@example.test>",
			"Synthetic received", "sender@example.test", "Synthetic sender", `["recipient@example.test"]`, `[]`, `[]`, "2026-10-29T08:00:00Z", "2026-10-29T08:00:00Z", "synthetic snippet", "original received body", "", 0, 0, item.raw)
		if err != nil {
			t.Fatal(err)
		}
	}
	var seq int
	var schema, database string
	if err := db.QueryRow(`PRAGMA database_list`).Scan(&seq, &schema, &database); err != nil {
		t.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(private)
	if err != nil {
		t.Fatal(err)
	}
	return onlineSnapshotFixture{db: db, cfg: Config{DBDriver: "sqlite", DBPath: database, DataDir: draft.dataDir, MaildirRoot: mail}, workspace: privateBackupTestDir(t), raw: raw, draft: oldDraft, unindexed: unindexed, attachment: filepath.Join(draft.dataDir, draft.attachment), rawBytes: rawBytes, privateKey: key}
}

func TestPrepareOnlineBackupConcurrentMoveDraftAndRealEncryptedRecovery(t *testing.T) {
	f := snapshotFixture(t)
	// The collector cannot borrow this only live pool connection. The simulated
	// writer still commits while the independently exported DB is being collected.
	writer, err := f.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	userFile := filepath.Join(f.workspace, "operator-owned.txt")
	if err := os.WriteFile(userFile, []byte("must remain"), 0o600); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(f.cfg.MaildirRoot, "capture.example.test", "owner", "Maildir", ".Archive", "cur", "received-stable"+maildirFlagSeparator()+"S")
	hooks := &backupSnapshotHooks{afterSnapshot: func(attempt int, _ string) error {
		if attempt != 1 {
			t.Fatal("unexpected retry")
		}
		if err := os.MkdirAll(filepath.Dir(moved), 0o700); err != nil {
			return err
		}
		if err := os.Rename(f.raw, moved); err != nil {
			return err
		}
		if err := os.WriteFile(f.draft, []byte("newer live MIME, must not be read"), 0o600); err != nil {
			return err
		}
		_, err := writer.ExecContext(t.Context(), `UPDATE messages SET body_text='newer live draft body',subject='new live subject' WHERE id=?;
			UPDATE domains SET dkim_private_key='rotated-live-key';`, backupDraftFixtureID)
		return err
	}}
	prepared, err := prepareOnlineBackup(t.Context(), f.cfg, f.workspace, DefaultOnlineBackupOptions(), hooks)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	summary := prepared.Report.Summary
	if summary.Messages != 3 || summary.Drafts != 1 || summary.Attachments != 1 || summary.Unindexed != 1 || summary.DKIMKeys != 1 || summary.Attempts != 1 {
		t.Fatalf("wrong collection counts: %+v", summary)
	}
	for _, entry := range prepared.Report.Files {
		data, err := os.ReadFile(filepath.Join(prepared.Path, filepath.FromSlash(entry.Destination)))
		hash := sha256.Sum256(data)
		if err != nil || int64(len(data)) != entry.Bytes || hex.EncodeToString(hash[:]) != entry.SHA256 {
			t.Fatal("collection report does not describe actual bytes", entry.Kind, err)
		}
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	var ciphertext bytes.Buffer
	if _, err := backup.WriteOnline(t.Context(), prepared.Path, &ciphertext, identity.Recipient().String(), backup.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(ciphertext.Bytes())
	out := filepath.Join(t.TempDir(), "recovery")
	if _, err := backup.Restore(t.Context(), bytes.NewReader(ciphertext.Bytes()), out, identity.String(), hex.EncodeToString(hash[:]), backup.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(out, "snapshot")
	for _, entry := range prepared.Report.Files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(entry.Destination)))
		hash := sha256.Sum256(data)
		if err != nil || hex.EncodeToString(hash[:]) != entry.SHA256 {
			t.Fatal("recovered file differs", entry.Kind, err)
		}
		if entry.Kind == "message" && entry.MessageID == "msg_received" && !bytes.Equal(data, f.rawBytes) {
			t.Fatal("original RFC822 headers/body changed")
		}
		if entry.Kind == "reconstructed-draft" {
			parser := App{policy: NewHTMLPolicy()}
			parser.setNow(time.Now)
			msg, attachments, err := parser.parseMaildirMessage(data, "unused@example.test")
			if err != nil || msg.BodyText != "frozen draft body" || len(attachments) != 1 {
				t.Fatal("draft did not use frozen state and captured attachments", err)
			}
		}
	}
	key, err := os.ReadFile(filepath.Join(root, "dkim", "capture.example.test.blue-mail.key"))
	if err != nil || !bytes.Equal(key, f.privateKey) {
		t.Fatal("live key rotation changed frozen DKIM material", err)
	}
	rel, err := backupRelativePath(f.cfg.MaildirRoot, f.unindexed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "mail", filepath.FromSlash(rel))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unindexed candidate was automatically activated")
	}
	frozen, err := openFrozenBackupDB(filepath.Join(root, "data", "blue-mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	var body string
	err = frozen.QueryRow(`SELECT body_text FROM messages WHERE id=?`, backupDraftFixtureID).Scan(&body)
	frozen.Close()
	if err != nil || body != "frozen draft body" {
		t.Fatal("recovered DB is not frozen generation", err)
	}
	owned := prepared.Path
	prepared.Path = f.cfg.DataDir // Close must use its private captured path.
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatal("Close is not idempotent", err)
	}
	if _, err := os.Stat(owned); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("private plaintext workspace left behind")
	}
	if data, err := os.ReadFile(userFile); err != nil || string(data) != "must remain" {
		t.Fatal("cleanup removed operator-owned data", err)
	}
	if _, err := os.Stat(f.attachment); err != nil {
		t.Fatal("cleanup removed source attachment", err)
	}
}

func TestPrepareOnlineBackupMaildirFlagExtensions(t *testing.T) {
	f := snapshotFixture(t)
	// A flag update preserves client metadata even when the message moves to cur/.
	flagged := maildirPathWithFlags(f.raw+maildirFlagSeparator()+",extra=F,tag=42", true, false)
	if err := os.MkdirAll(filepath.Dir(flagged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.raw, flagged); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE messages SET raw_path=? WHERE id='msg_received'", flagged); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.unindexed, f.unindexed+"!2,,extra"); err != nil {
		t.Fatal(err)
	}
	prepared, err := prepareOnlineBackup(t.Context(), f.cfg, f.workspace, DefaultOnlineBackupOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	summary := prepared.Report.Summary
	if !prepared.Report.Complete || summary.Attempts != 1 || summary.Messages != 3 || summary.Unindexed != 1 {
		t.Fatalf("unexpected Maildir collection: %+v", summary)
	}
	name := "received-stable" + maildirFlagSeparator() + "S,extra=F,tag=42"
	data, err := os.ReadFile(filepath.Join(prepared.Path, "mail", "capture.example.test", "owner", "Maildir", "cur", name))
	if err != nil || !bytes.Equal(data, f.rawBytes) {
		t.Fatal("flagged message path or content changed", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(prepared.Path, "data", "blue-mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkBackupRestoreReferences(t, db, prepared.Report)
}

func TestPrepareOnlineBackupRetriesScanReplacementAndDeletedAttachment(t *testing.T) {
	for _, scenario := range []string{"same-size-replacement", "deleted-attachment"} {
		t.Run(scenario, func(t *testing.T) {
			f := snapshotFixture(t)
			hooks := &backupSnapshotHooks{}
			if scenario == "same-size-replacement" {
				hooks.afterInventory = func(attempt int) error {
					if attempt != 1 {
						return nil
					}
					before, err := os.Stat(f.raw)
					if err != nil {
						return err
					}
					data := append([]byte(nil), f.rawBytes...)
					data[len(data)-3] ^= 1
					name := filepath.Join(filepath.Dir(f.raw), "replacement-tmp")
					if err := os.WriteFile(name, data, 0o600); err != nil {
						return err
					}
					if err := os.Chtimes(name, before.ModTime(), before.ModTime()); err != nil {
						return err
					}
					if err := os.Rename(name, f.raw); err != nil {
						return err
					}
					_, err = f.db.Exec(`UPDATE messages SET body_text='new live generation' WHERE id='msg_received'`)
					return err
				}
			} else {
				hooks.afterSnapshot = func(attempt int, _ string) error {
					if attempt != 1 {
						return nil
					}
					if err := os.Remove(f.attachment); err != nil {
						return err
					}
					_, err := f.db.Exec(`DELETE FROM attachments`)
					return err
				}
			}
			prepared, err := prepareOnlineBackup(t.Context(), f.cfg, f.workspace, DefaultOnlineBackupOptions(), hooks)
			if err != nil {
				t.Fatal(err)
			}
			defer prepared.Close()
			if prepared.Report.Summary.Attempts != 2 {
				t.Fatal("a mixed generation was accepted instead of restarting from SQLite")
			}
			entries, err := os.ReadDir(f.workspace)
			if err != nil || len(entries) != 1 {
				t.Fatal("failed private attempt not discarded", err)
			}
			if scenario == "deleted-attachment" && prepared.Report.Summary.Attachments != 0 {
				t.Fatal("fresh snapshot did not use current attachment references")
			}
		})
	}
}

func TestPrepareOnlineBackupFailureBoundsAndSourceOwnership(t *testing.T) {
	for _, scenario := range []string{"missing-raw", "foreign-mailbox", "foreign-attachment", "attachment-trigger", "entry-limit", "byte-limit", "mime-limit", "source-workspace", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			f := snapshotFixture(t)
			opts := DefaultOnlineBackupOptions()
			opts.Attempts = 2
			workspace := f.workspace
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch scenario {
			case "missing-raw":
				if err := os.Remove(f.raw); err != nil {
					t.Fatal(err)
				}
			case "foreign-mailbox":
				_, err := f.db.Exec(`UPDATE messages SET raw_path=? WHERE id='msg_received'`, filepath.Join(f.cfg.MaildirRoot, "capture.example.test", "other-user", "Maildir", "new", "received-stable"))
				if err != nil {
					t.Fatal(err)
				}
			case "foreign-attachment":
				_, err := f.db.Exec(`UPDATE attachments SET storage_path=?`, filepath.Join(t.TempDir(), "outside.txt"))
				if err != nil {
					t.Fatal(err)
				}
			case "attachment-trigger":
				if _, err := f.db.Exec(`UPDATE attachments SET message_id='msg_gone';
					CREATE TRIGGER unexpected AFTER DELETE ON attachments BEGIN SELECT 1; END`); err != nil {
					t.Fatal(err)
				}
			case "entry-limit":
				opts.MaxEntries = 4
			case "byte-limit":
				opts.MaxBytes = 4096
			case "mime-limit":
				opts.MaxMIMEBytes = 8192
				if _, err := f.db.Exec(`UPDATE messages SET body_text=? WHERE id=?`, strings.Repeat("x", 8192), backupDraftFixtureID); err != nil {
					t.Fatal(err)
				}
			case "source-workspace":
				workspace = f.cfg.DataDir
			case "cancelled":
				cancel()
			}
			prepared, err := PrepareOnlineBackup(ctx, f.cfg, workspace, opts)
			if err == nil || prepared != nil {
				t.Fatal("unsafe/incomplete snapshot accepted")
			}
			entries, err := os.ReadDir(f.workspace)
			if err != nil || len(entries) != 0 {
				t.Fatal("failed collection left private plaintext", err)
			}
			if _, err := os.Stat(f.cfg.DataDir); err != nil {
				t.Fatal("source directory removed", err)
			}
		})
	}
}

func TestPrepareOnlineBackupSkipsStaleAttachmentRows(t *testing.T) {
	f := snapshotFixture(t)
	// 把附件行挪到非草稿邮件上，并让文件保持不存在：这类既有损坏应跳过并计数。
	var id string
	if err := f.db.QueryRow(`SELECT id FROM attachments`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(f.cfg.DataDir, "attachments", "msg_received", id+"_stale.pdf")
	if _, err := f.db.Exec(`UPDATE attachments SET message_id='msg_received',storage_path=? WHERE id=?`, stale, id); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareOnlineBackup(t.Context(), f.cfg, f.workspace, DefaultOnlineBackupOptions())
	if err != nil {
		t.Fatalf("stale attachment row must not block the snapshot: %v", err)
	}
	defer prepared.Close()
	summary := prepared.Report.Summary
	if summary.Attachments != 0 || summary.AttachmentsMissing != 1 {
		t.Fatalf("wrong attachment accounting: %+v", summary)
	}
}

func TestPrepareOnlineBackupSkipsOrphanAttachmentRows(t *testing.T) {
	f := snapshotFixture(t)
	// 附件行指向已删除的邮件：没有恢复对象，应跳过并计数而不是整份失败。
	var id string
	if err := f.db.QueryRow(`SELECT id FROM attachments`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE attachments SET message_id='msg_gone' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareOnlineBackup(t.Context(), f.cfg, f.workspace, DefaultOnlineBackupOptions())
	if err != nil {
		t.Fatalf("orphan attachment row must not block the snapshot: %v", err)
	}
	defer prepared.Close()
	summary := prepared.Report.Summary
	if summary.Attachments != 0 || summary.AttachmentsOrphaned != 1 || summary.AttachmentsMissing != 0 {
		t.Fatalf("wrong attachment accounting: %+v", summary)
	}
}

func TestPrepareOnlineBackupAttachmentRestoreReferences(t *testing.T) {
	f := snapshotFixture(t)
	ctx := t.Context()
	dir := filepath.Join(f.cfg.DataDir, "attachments", "msg_received")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty_file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"empty", "missing"} {
		name := filepath.Join(dir, id+"_file")
		if _, err := f.db.Exec(`INSERT INTO attachments(id,message_id,storage_path,size_bytes) VALUES(?,'msg_received',?,0)`, id, name); err != nil {
			t.Fatal(err)
		}
	}
	// The missing file disappears between the reference check and copying.
	// A fresh snapshot must account for it alongside multiple batches of orphans.
	missing := filepath.Join(dir, "missing_file")
	if err := os.WriteFile(missing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<256)
		INSERT INTO attachments(id,message_id,storage_path,size_bytes) SELECT 'orphan'||n,'msg_deleted','',0 FROM seq`); err != nil {
		t.Fatal(err)
	}
	hooks := &backupSnapshotHooks{afterSnapshot: func(attempt int, _ string) error {
		if attempt == 1 {
			return os.Remove(missing)
		}
		return nil
	}}
	prepared, err := prepareOnlineBackup(ctx, f.cfg, f.workspace, DefaultOnlineBackupOptions(), hooks)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	summary := prepared.Report.Summary
	if !prepared.Report.Complete || summary.Attempts != 2 || summary.Attachments != 2 || summary.AttachmentsMissing != 1 || summary.AttachmentsOrphaned != 256 {
		t.Fatalf("unexpected attachment summary %+v", summary)
	}
	var count int
	if err := f.db.QueryRow("SELECT COUNT(*) FROM attachments").Scan(&count); err != nil || count != 259 {
		t.Fatalf("live attachments changed, count=%d err=%v", count, err)
	}
	database := filepath.Join(prepared.Path, "data", "blue-mail.db")
	data, err := os.ReadFile(database)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	for _, item := range prepared.Report.Files {
		if item.Kind == "database" && (item.SHA256 != hex.EncodeToString(digest[:]) || item.Bytes != int64(len(data))) {
			t.Fatal("database changed after recording the snapshot digest")
		}
	}
	db, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkBackupRestoreReferences(t, db, prepared.Report)
}

func TestPrepareOnlineBackupAttachmentNativeRestore(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			cfg := *a.config()
			cfg.DataDir, cfg.MaildirRoot = t.TempDir(), t.TempDir()
			raw := filepath.Join(cfg.MaildirRoot, "example.test", "a", "Maildir", "new", "original")
			dir := filepath.Join(cfg.DataDir, "attachments", "m")
			for _, name := range []string{raw, filepath.Join(dir, "present_file")} {
				if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte("mail"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := a.db.Exec("UPDATE domains SET status='disabled'"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id='m'", raw); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"missing", "present"} {
				if _, err := a.db.Exec("INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES(?,'m','file','text/plain',4,?,'')", id, filepath.Join(dir, id+"_file")); err != nil {
					t.Fatal(err)
				}
			}
			prepared, err := PrepareOnlineBackup(t.Context(), cfg, privateBackupTestDir(t), DefaultOnlineBackupOptions())
			if err != nil {
				t.Fatal(err)
			}
			defer prepared.Close()
			if s := prepared.Report.Summary; !prepared.Report.Complete || s.Attachments != 1 || s.AttachmentsMissing != 1 {
				t.Fatalf("unexpected attachment summary %+v", s)
			}
			var count int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM attachments").Scan(&count); err != nil || count != 2 {
				t.Fatal("live attachments changed", count, err)
			}
			dst := labelTestDatabase(t, driver)
			path := filepath.Join(prepared.Path, "data", "blue-mail-native.jsonl")
			if _, _, err := restoreNativeDatabaseRows(t.Context(), *dst.config(), path, 1<<25); err != nil {
				t.Fatal(err)
			}
			checkBackupRestoreReferences(t, dst.db, prepared.Report)
		})
	}
}

func checkBackupRestoreReferences(t *testing.T, db *sql.DB, report OnlineBackupReport) {
	t.Helper()
	ctx := t.Context()
	var files []backup.ReferenceFile
	for _, item := range report.Files {
		files = append(files, backup.ReferenceFile{Kind: item.Kind, MessageID: item.MessageID, AttachmentID: item.AttachmentID, Destination: item.Destination, Bytes: item.Bytes})
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, mapped := range []bool{false, true} {
		if _, err := backup.MapRestoreReferences(ctx, tx, files, report.Sources.Data, report.Sources.Mail, "/new/data", "/new/mail", mapped, 100); err != nil {
			t.Fatalf("complete backup failed restore reference check (mapped=%v): %v", mapped, err)
		}
	}
}

func TestPrepareOnlineBackupAttachmentSizeMismatch(t *testing.T) {
	f := snapshotFixture(t)
	name := filepath.Join(f.cfg.DataDir, "attachments", "msg_received", "short_file")
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO attachments(id,message_id,storage_path,size_bytes) VALUES('short','msg_received',?,4)`, name); err != nil {
		t.Fatal(err)
	}
	opts := DefaultOnlineBackupOptions()
	opts.Attempts = 2
	prepared, err := PrepareOnlineBackup(t.Context(), f.cfg, f.workspace, opts)
	if prepared != nil || !errors.Is(err, online.ErrSourceChanged) {
		t.Fatalf("expected size mismatch to prevent publication, got prepared=%t err=%v", prepared != nil, err)
	}
	if entries, err := os.ReadDir(f.workspace); err != nil || len(entries) != 0 {
		t.Fatal("incomplete snapshot retained", err)
	}
}

func TestPrepareOnlineBackupExplicitRootAliasesAndReportContract(t *testing.T) {
	f := snapshotFixture(t)
	aliasParent := t.TempDir()
	dataAlias, mailAlias := filepath.Join(aliasParent, "data-alias"), filepath.Join(aliasParent, "mail-alias")
	if err := os.Symlink(f.cfg.DataDir, dataAlias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := os.Symlink(f.cfg.MaildirRoot, mailAlias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := f.db.Exec(`UPDATE attachments SET storage_path=replace(storage_path,?,?)`, f.cfg.DataDir, dataAlias); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE messages SET raw_path=replace(raw_path,?,?)`, f.cfg.MaildirRoot, mailAlias); err != nil {
		t.Fatal(err)
	}
	f.cfg.DataDir, f.cfg.MaildirRoot = dataAlias, mailAlias
	prepared, err := PrepareOnlineBackup(t.Context(), f.cfg, f.workspace, DefaultOnlineBackupOptions())
	if err != nil {
		t.Fatal("configured alias was confused with a forbidden child symlink", err)
	}
	defer prepared.Close()
	data, err := os.ReadFile(filepath.Join(prepared.Path, "data", "backup-online.json"))
	if err != nil {
		t.Fatal(err)
	}
	var report OnlineBackupReport
	if err := json.Unmarshal(data, &report); err != nil || !report.Complete || report.Scope != "sqlite-reference-closure" || report.Sources.Data != dataAlias || len(report.Files) != len(prepared.Report.Files) {
		t.Fatal("report contract incorrect", err)
	}
}

func TestPrepareOnlineBackupFutureInternalDateIsNotAWriteTimestamp(t *testing.T) {
	f := snapshotFixture(t)
	future := time.Date(2035, 6, 7, 8, 9, 10, 0, time.UTC)
	if err := os.Chtimes(f.raw, future, future); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareOnlineBackup(t.Context(), f.cfg, f.workspace, DefaultOnlineBackupOptions())
	if err != nil {
		t.Fatal("legitimate future IMAP INTERNALDATE prevented backup", err)
	}
	defer prepared.Close()
	found := false
	for _, file := range prepared.Report.Files {
		if file.MessageID == "msg_received" {
			found = file.InternalDate != nil && file.InternalDate.Equal(future)
		}
	}
	if !found {
		t.Fatal("original INTERNALDATE omitted from encrypted recovery metadata")
	}
}

func TestPreparedOnlineBackupCloseRefusesReplacementDirectory(t *testing.T) {
	f := snapshotFixture(t)
	prepared, err := PrepareOnlineBackup(t.Context(), f.cfg, f.workspace, DefaultOnlineBackupOptions())
	if err != nil {
		t.Fatal(err)
	}
	original := prepared.Path
	moved := original + ".moved-by-owner"
	if !backupPathWithin(f.workspace, moved) {
		t.Fatal("test target escaped private workspace")
	}
	if err := os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(original, "replacement-owned.txt")
	if err := os.WriteFile(file, []byte("do not delete"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepared.Close(); err == nil {
		t.Fatal("cleanup accepted a replacement directory identity")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "do not delete" {
		t.Fatal("cleanup deleted data it did not create", err)
	}
	if _, err := os.Stat(filepath.Join(moved, "data", "blue-mail.db")); err != nil {
		t.Fatal("original private staging directory was altered", err)
	}
}
