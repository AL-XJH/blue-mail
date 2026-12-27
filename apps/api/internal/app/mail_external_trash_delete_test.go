package app

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

// 「再删一次 = 彻底删除」的判定不能只认字面量 Trash：外部账号的回收站是
// 「外部 · Gmail · 已删除邮件」这种镜像名。裸的「已删除」可能是用户自建文件夹，
// 不能当成回收站（否则删除会跳过 Trash 直接删文件与数据库行）。
func TestIsTrashFolderName(t *testing.T) {
	trash := []string{
		"Trash",
		"trash",
		"外部 · Gmail · 已删除邮件",
		"外部 · QQ邮箱 · Deleted Messages",
		"外部 · Outlook（outi） · Deleted Items",
		"外部 · 163邮箱 · 回收站",
	}
	for _, name := range trash {
		if !isTrashFolderName(name) {
			t.Fatalf("isTrashFolderName(%q)=false want true", name)
		}
	}
	notTrash := []string{
		"",
		"INBOX",
		"收件箱",
		"外部 · Gmail · 收件箱",
		"Spam",
		"垃圾邮件",
		"外部 · Gmail · 垃圾邮件",
		"已删除",
		"已删除邮件",
		"回收站",
		"Deleted",
		"Deleted Messages",
		"已删除的账单",
		"外部 · Gmail · 已删除的账单",
	}
	for _, name := range notTrash {
		if isTrashFolderName(name) {
			t.Fatalf("isTrashFolderName(%q)=true want false", name)
		}
	}
}

// 外部回收站里点删除曾经是无声空操作：镜像文件夹名不是字面量 Trash，代码落到
// 「移进回收站」分支，目标就是当前文件夹，远端 MOVE 与本地 move 都直接 return。
// 这个用例要求真的从远端 EXPUNGE、记墓碑、删本地行。
func TestApplyMessageDeleteInMirrorTrashExpungesRemote(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) {
		cfg.ExternalIMAPAllowPrivateHosts = true
		cfg.ExternalIMAPSecretKey = "test-secret"
	})
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	now := a.now().UTC().Format(time.RFC3339Nano)

	memServer := imapmemserver.New()
	user := imapmemserver.NewUser("tester", "secret")
	for _, name := range []string{"INBOX", "[Gmail]/已删除邮件"} {
		if err := user.Create(name, nil); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	memServer.AddUser(user)
	srv := imapserver.New(&imapserver.Options{
		Caps: imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}},
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return memServer.NewSession(), nil, nil
		},
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	host, portText, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}

	// 往远端回收站放一封邮件，拿到真实 UID。
	client, err := imapclient.DialInsecure(ln.Addr().String(), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := client.Login("tester", "secret").Wait(); err != nil {
		t.Fatalf("login: %v", err)
	}
	raw := []byte("From: sender@example.test\r\nTo: tester@example.test\r\nSubject: delete me\r\nMessage-ID: <mirror-trash@example.test>\r\n\r\nbody\r\n")
	cmd := client.Append("[Gmail]/已删除邮件", int64(len(raw)), nil)
	if _, err := cmd.Write(raw); err != nil {
		t.Fatalf("append write: %v", err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatalf("append close: %v", err)
	}
	appended, err := cmd.Wait()
	if err != nil {
		t.Fatalf("append wait: %v", err)
	}
	uid, uidValidity := uint32(appended.UID), appended.UIDValidity
	if uid == 0 || uidValidity == 0 {
		t.Fatalf("append did not return UID and UIDVALIDITY: %+v", appended)
	}
	_ = client.Close()

	ciphertext, err := a.encryptExternalIMAPPassword("secret")
	if err != nil {
		t.Fatalf("encrypt password: %v", err)
	}
	accountID := "ximap_mirror_trash"
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, accountID, mailbox.UserID, mailbox.ID, "Gmail", host, port, "plain", "tester", ciphertext, externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	trashID, err := a.ensureFolder(ctx, mailbox.ID, "外部 · Gmail · 已删除邮件")
	if err != nil {
		t.Fatalf("ensure mirror trash folder: %v", err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		accountID, "[Gmail]/已删除邮件", trashID, uidValidity, uid, now, now); err != nil {
		t.Fatalf("insert folder state: %v", err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,has_attachments,size_bytes,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "msg_mirror_trash", mailbox.ID, trashID, "", "uid-mirror-trash", "<mirror-trash@example.test>", "delete me", "sender@example.test", "", "[]", "[]", "[]", now, now, "", "", "", 0, 0, 0, int64(len(raw)), now, now); err != nil {
		t.Fatalf("insert message: %v", err)
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, accountID, "[Gmail]/已删除邮件", uidValidity, uid, "<mirror-trash@example.test>", "msg_mirror_trash", 0, now, now); err != nil {
		t.Fatalf("insert mapping: %v", err)
	}

	msg := &MailMessage{ID: "msg_mirror_trash", MailboxID: mailbox.ID, FolderID: trashID, Folder: "外部 · Gmail · 已删除邮件", MessageID: "<mirror-trash@example.test>"}
	if err := a.applyMessageDelete(ctx, msg); err != nil {
		t.Fatalf("delete in mirror trash: %v", err)
	}

	var localRows int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE id=?`, msg.ID).Scan(&localRows); err != nil {
		t.Fatalf("count local rows: %v", err)
	}
	if localRows != 0 {
		t.Fatalf("local message rows=%d after permanent delete, want 0", localRows)
	}
	var tombstones int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_deleted_messages WHERE account_id=? AND uid=?`, accountID, uid).Scan(&tombstones); err != nil {
		t.Fatalf("count tombstones: %v", err)
	}
	if tombstones != 1 {
		t.Fatalf("tombstones=%d, want 1", tombstones)
	}
	var mappings int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id=?`, msg.ID).Scan(&mappings); err != nil {
		t.Fatalf("count mappings: %v", err)
	}
	if mappings != 0 {
		t.Fatalf("mappings=%d after delete, want 0", mappings)
	}

	// 远端必须真的 EXPUNGE 掉，而不是只动了本地。
	verify, err := imapclient.DialInsecure(ln.Addr().String(), nil)
	if err != nil {
		t.Fatalf("verify dial: %v", err)
	}
	defer verify.Close()
	if err := verify.Login("tester", "secret").Wait(); err != nil {
		t.Fatalf("verify login: %v", err)
	}
	status, err := verify.Status("[Gmail]/已删除邮件", &imap.StatusOptions{NumMessages: true}).Wait()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.NumMessages == nil || *status.NumMessages != 0 {
		got := uint32(0)
		if status.NumMessages != nil {
			got = *status.NumMessages
		}
		t.Fatalf("remote trash still has %d messages, want 0", got)
	}
}
