package app

import (
	"os"
	"path/filepath"
	"testing"
)

// Include a third batch and leave another user's mailbox in the same domain.
func seedPurgeMailboxes(tb testing.TB, a *App) {
	tb.Helper()
	_, err := a.db.Exec(`INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES('purge','purge@test.invalid','','user','','','');
 WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<1001)
 INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT printf('purge%04d',n),'purge',(SELECT id FROM domains LIMIT 1),'p'||n,'p'||n||'@test.invalid','','','','' FROM seq;
 INSERT INTO messages(id,mailbox_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at)
 SELECT CASE WHEN user_id='purge' THEN id ELSE 'other' END,id,id,id,'','','[]','','','','','','','' FROM mailboxes`)
	if err != nil {
		tb.Fatal(err)
	}
}

func TestAdminPurgeMailboxBatches(t *testing.T) {
	a, counts := countedAdminApp(t)
	seedPurgeMailboxes(t, a)
	root := filepath.Join(a.config().DataDir, "attachments")
	ids := []string{"purge0001", "purge0500", "purge0501", "purge1000", "purge1001", "other"}
	for _, id := range ids {
		if err := os.MkdirAll(filepath.Join(root, id), 0700); err != nil {
			t.Fatal(err)
		}
	}
	*counts = adminSQLCounts{}
	cleanup, err := a.purgeUserMailDataRecord(t.Context(), "purge")
	if err != nil {
		t.Fatal(err)
	}
	if counts.reads != 5 || counts.writes != 3 {
		t.Fatalf("purge reads=%d writes=%d", counts.reads, counts.writes)
	}
	cleanup()
	for _, id := range ids {
		_, err := os.Stat(filepath.Join(root, id))
		if id == "other" && err != nil || id != "other" && !os.IsNotExist(err) {
			t.Fatal(id, err)
		}
	}
	var remaining int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE id LIKE 'purge%' OR id='other'").Scan(&remaining); err != nil || remaining != 1 {
		t.Fatal(remaining, err)
	}
}
