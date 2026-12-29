package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 管理端更新邮箱是部分更新：只传 displayName 不能把 status/quota 写回默认值。
func TestAdminUpdateMailboxKeepsOmittedFields(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec(`UPDATE mailboxes SET quota_mb=2048 WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	var updated Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"displayName": "改过的名字"}, &updated); code != http.StatusOK {
		t.Fatalf("update code=%d", code)
	}
	if updated.DisplayName != "改过的名字" {
		t.Fatalf("displayName=%q", updated.DisplayName)
	}
	if updated.QuotaMB != 2048 {
		t.Fatalf("quotaMb=%d, want 2048 preserved (partial update)", updated.QuotaMB)
	}
	if updated.Status != mailbox.Status {
		t.Fatalf("status=%q, want %q preserved", updated.Status, mailbox.Status)
	}
	// 显式空显示名仍然是 400，不能静默清空。
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"displayName": " "}, nil); code != http.StatusBadRequest {
		t.Fatalf("empty displayName code=%d, want 400", code)
	}
}

// 编辑邮箱配额填 0 以前被 `> 0` 判断吞掉：接口 200、库里仍是旧值，界面却
// 显示已保存。0 在本项目里表示「不限」（配额校验与 Dovecot 的 0M 同一口径）。
func TestAdminUpdateMailboxQuotaZeroMeansUnlimited(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	if _, err := a.db.Exec(`UPDATE mailboxes SET quota_mb=2048 WHERE id=?`, mailbox.ID); err != nil {
		t.Fatal(err)
	}
	var updated Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"quotaMb": 0}, &updated); code != http.StatusOK {
		t.Fatalf("quota 0 update code=%d", code)
	}
	if updated.QuotaMB != 0 {
		t.Fatalf("quotaMb=%d, want 0 (unlimited)", updated.QuotaMB)
	}
	var stored int
	if err := a.db.QueryRow(`SELECT quota_mb FROM mailboxes WHERE id=?`, mailbox.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("stored quota_mb=%d, want 0", stored)
	}
	// 负数不是「不限」，写库前就拒绝，库里保持 0。
	if code := admin.do("POST", "/api/admin/mailboxes/"+mailbox.ID, map[string]any{"quotaMb": -5}, nil); code != http.StatusBadRequest {
		t.Fatalf("negative quota code=%d, want 400", code)
	}
	if err := a.db.QueryRow(`SELECT quota_mb FROM mailboxes WHERE id=?`, mailbox.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 0 {
		t.Fatalf("negative quota changed stored value to %d", stored)
	}
}

// 删邮箱要连带清掉挂在 mailbox_id 上的签名/规则/拦截/白名单行：这些表的
// mailbox_id 没有外键，留着会让用户继续「管理」指向已删邮箱的条目。
func TestDeleteMailboxRemovesOwnedSettingsRows(t *testing.T) {
	a := newTestApp(t)
	owner, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	stmts := []string{
		`INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES('sig1',?,?,'s','c',0,?,?)`,
		`INSERT INTO mail_rules(id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at,updated_at) VALUES('rule1',?,?,'r','all','[]','[]','','','archive',0,0,1,?,?)`,
		`INSERT INTO blocked_senders(id,user_id,mailbox_id,email,reason,created_at,updated_at) VALUES('blk1',?,?,'bad@example.test','',?,?)`,
		`INSERT INTO allowed_senders(id,user_id,mailbox_id,email,reason,created_at,updated_at) VALUES('alw1',?,?,'good@example.test','',?,?)`,
	}
	for _, stmt := range stmts {
		if _, err := a.db.Exec(stmt, owner.ID, mailbox.ID, now, now); err != nil {
			t.Fatalf("%v: %s", err, stmt)
		}
	}
	// 待重试表没有外键，删邮箱时要显式清掉该账号的行。
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_mailbox_delete", owner.ID, mailbox.ID)
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 3, a.now().UTC().Add(-time.Minute))
	if err := a.deleteMailboxWithFiles(ctx, mailbox.ID, ""); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d pending fetch rows left after mailbox deletion", pending)
	}
	for _, table := range []string{"mail_signatures", "mail_rules", "blocked_senders", "allowed_senders"} {
		var n int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE mailbox_id=?`, mailbox.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s still has %d rows for the deleted mailbox", table, n)
		}
	}
}

// 删用户要清掉 system_settings 里的用户偏好/转发验证键与头像文件。
func TestPurgeUserRemovesPreferencesAndAvatar(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)
	keyColumn := keyColumnSQL(databaseDriverSQLite)
	for _, key := range []string{
		"userPreference:" + user.ID + ":showRemoteImages",
		forwardAddressSettingPrefix + user.ID + ":abc",
	} {
		if _, err := a.db.Exec(`INSERT INTO system_settings(`+keyColumn+`,value,updated_at) VALUES(?,?,?)`, key, "1", now); err != nil {
			t.Fatal(err)
		}
	}
	avatar := a.avatarPath(user.ID)
	if avatar == "" {
		t.Fatal("avatar path empty")
	}
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_user_purge", user.ID, mailbox.ID)
	seedExternalIMAPPendingRow(t, a, account.ID, 7, 4, a.now().UTC().Add(-time.Minute))
	if err := os.MkdirAll(filepath.Dir(avatar), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(avatar, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.purgeUserMailData(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	var leftover int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM system_settings WHERE `+keyColumn+` LIKE ? OR `+keyColumn+` LIKE ?`,
		"userPreference:"+user.ID+":%", forwardAddressSettingPrefix+user.ID+":%").Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("%d user preference rows left after purge", leftover)
	}
	var pending int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?`, account.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d pending fetch rows left after user purge", pending)
	}
	if _, err := os.Stat(avatar); !os.IsNotExist(err) {
		t.Fatalf("avatar file still present: %v", err)
	}
}

func TestAdminPurgeCleanupPreservesRecreatedMaildir(t *testing.T) {
	for _, kind := range []string{"mailbox", "user"} {
		t.Run(kind, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			ctx := t.Context()
			user, mb := defaultAdminUserAndMailbox(t, a)
			root := t.TempDir()
			a.updateConfig(func(c *Config) { c.MaildirRoot = root })
			var domain string
			if err := a.db.QueryRow("SELECT name FROM domains WHERE id=?", mb.DomainID).Scan(&domain); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, domain, mb.LocalPart, "Maildir", "new", "message")
			write := func(file, body string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(path, "old")
			folder, err := a.ensureFolder(ctx, mb.ID, "Inbox")
			if err != nil {
				t.Fatal(err)
			}
			id, err := a.insertMessage(ctx, storedMessage{MailboxID: mb.ID, FolderID: folder, MessageUID: newID("uid"), MessageID: "<purge@example.test>", From: "old@example.test", To: []string{mb.Address}, SentAt: a.now(), ReceivedAt: a.now(), RawPath: path}, nil)
			if err != nil {
				t.Fatal(err)
			}
			attachment := filepath.Join(a.config().DataDir, "attachments", id, "old.txt")
			write(attachment, "old attachment")
			var cleanup func()
			if kind == "mailbox" {
				cleanup, err = a.deleteMailboxRecord(ctx, mb.ID, user.ID)
			} else {
				cleanup, err = a.purgeUserMailDataRecord(ctx, user.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("old maildir still present", err)
			}
			// A new delivery at the same address can reuse the old relative path
			// while the caller has released collectionMu but cleanup is still pending.
			write(path, "new")
			cleanup()
			if body, err := os.ReadFile(path); err != nil || string(body) != "new" {
				t.Fatal("cleanup touched the replacement mailbox", err)
			}
			if _, err := os.Stat(attachment); !os.IsNotExist(err) {
				t.Fatal("old attachment survived", err)
			}
			if files, err := os.ReadDir(filepath.Join(root, ".purged")); err != nil || len(files) != 0 {
				t.Fatal("old maildir not removed", err)
			}
		})
	}
}

func TestAdminPurgeRequiresMaildirIsolation(t *testing.T) {
	for _, kind := range []string{"user", "mailbox"} {
		t.Run(kind, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			user, mb := defaultAdminUserAndMailbox(t, a)
			root := t.TempDir()
			a.updateConfig(func(c *Config) { c.MaildirRoot = root })
			var domain string
			if err := a.db.QueryRow("SELECT name FROM domains WHERE id=?", mb.DomainID).Scan(&domain); err != nil {
				t.Fatal(err)
			}
			base := filepath.Join(root, domain, mb.LocalPart)
			if err := os.MkdirAll(base, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(base, "old-message")
			if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".purged"), []byte("blocked"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			if kind == "user" {
				err = a.purgeUserMailData(t.Context(), user.ID)
			} else {
				err = a.deleteMailboxWithFiles(t.Context(), mb.ID, user.ID)
			}
			if err == nil {
				t.Fatal("deleted mailbox without moving old mail out of the delivery path")
			}
			if _, err := a.mailboxByID(t.Context(), mb.ID); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
				t.Fatal("original mail not preserved", err)
			}
		})
	}
}

func TestAdminPurgePartialQuarantineRestoresEarlierMaildirs(t *testing.T) {
	a := newTestApp(t)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	first := filepath.Join(root, "example.test", "first")
	if err := os.MkdirAll(first, 0700); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "example.test", "second"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.quarantineMaildirs([]mailboxPath{{domain: "example.test", localPart: "first"}, {domain: "example.test", localPart: "second"}}); err == nil {
		t.Fatal("unexpected quarantine success")
	}
	if after, err := os.Stat(first); err != nil || !os.SameFile(before, after) {
		t.Fatal("first maildir not restored", err)
	}
}

func TestAdminDeleteRechecksMailboxOwnershipAndSession(t *testing.T) {
	for _, kind := range []string{"mailbox", "user"} {
		for _, change := range []string{"transfer", "logout", "rollback", "ignored"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				a := newTestApp(t)
				stopTestWorkers(a)
				actor, mb := defaultAdminUserAndMailbox(t, a)
				seedAdminTarget(t, a, 0)
				if _, err := a.db.Exec("UPDATE mailboxes SET user_id='target' WHERE id=?", mb.ID); err != nil {
					t.Fatal(err)
				}
				root := t.TempDir()
				a.updateConfig(func(c *Config) { c.MaildirRoot = root })
				var domain string
				if err := a.db.QueryRow("SELECT name FROM domains WHERE id=?", mb.DomainID).Scan(&domain); err != nil {
					t.Fatal(err)
				}
				base := filepath.Join(root, domain, mb.LocalPart)
				if err := os.MkdirAll(base, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(base, "keep")
				if err := os.WriteFile(path, []byte("mail"), 0600); err != nil {
					t.Fatal(err)
				}
				route := "/api/admin/mailboxes/" + mb.ID
				table := "mailboxes"
				if kind == "user" {
					route = "/api/admin/users/target"
					table = "users"
				}
				req := httptest.NewRequest("DELETE", route, strings.NewReader(jsonEncode(map[string]string{"currentPassword": a.config().AdminPassword})))
				req.Header.Set("Content-Type", "application/json")
				cookie, err := a.insertSession(req, a.db, actor.ID)
				if err != nil {
					t.Fatal(err)
				}
				req.AddCookie(cookie)
				changed := false
				instance := interleaveBeforeTransaction(t, a, func() {
					changed = true
					var err error
					switch change {
					case "transfer":
						_, err = a.db.Exec("UPDATE mailboxes SET user_id=? WHERE id=?", actor.ID, mb.ID)
					case "logout":
						_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", actor.ID)
					case "ignored":
						_, err = a.db.Exec("CREATE TRIGGER fail_purge BEFORE DELETE ON " + table + " BEGIN SELECT RAISE(IGNORE); END")
					case "rollback":
						_, err = a.db.Exec("CREATE TRIGGER fail_purge BEFORE DELETE ON " + table + " BEGIN SELECT RAISE(ABORT,'synthetic'); END")
					}
					if err != nil {
						t.Fatal(err)
					}
				})
				w := httptest.NewRecorder()
				instance.Router().ServeHTTP(w, req)
				want := http.StatusConflict
				if kind == "user" && change == "transfer" {
					want = http.StatusOK
				}
				if change == "logout" {
					want = http.StatusUnauthorized
				}
				if change == "ignored" || change == "rollback" {
					want = http.StatusInternalServerError
				}
				if !changed || w.Code != want {
					t.Errorf("interleaved=%v returned %d want %d", changed, w.Code, want)
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != "mail" {
					t.Fatal("mail disappeared", err)
				}
				item, err := a.mailboxByID(t.Context(), mb.ID)
				if err != nil || change == "transfer" && item.UserID != actor.ID {
					t.Fatal("mailbox ownership lost", err)
				}
				var n int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM users WHERE id='target'").Scan(&n); err != nil || n != boolInt(want != http.StatusOK) {
					t.Fatalf("target count=%d err=%v", n, err)
				}
			})
		}
	}
}

func TestPurgeUserKeepsSimilarSettingKeys(t *testing.T) {
	a := newTestApp(t)
	const id = "usr_A1"
	if _, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES(?, 'purge@example.test','test','user','unused','','')`, id); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{id, "usrXA1", "usr_a1", "usr_A10"} {
		for _, prefix := range []string{"userPreference:", forwardAddressSettingPrefix} {
			if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,'')", prefix+owner+":purge_test", owner); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := a.purgeUserMailData(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	for owner, want := range map[string]int{id: 0, "usrXA1": 2, "usr_a1": 2, "usr_A10": 2} {
		var got int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM system_settings WHERE value=?", owner).Scan(&got); err != nil || got != want {
			t.Errorf("owner=%s settings=%d want=%d err=%v", owner, got, want, err)
		}
	}
}
