package app

import (
	"net/http"
	"net/url"
	"testing"
)

func TestReadAllLegacyFolders(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mailbox.ID)
	trashID, err := a.ensureFolder(t.Context(), mailbox.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	trashMessage := insertRawMessageForTest(t, a, mailbox.ID, trashID, "", "<trash-control@example.test>", "control")

	for _, tc := range []struct{ name, lookup string }{
		{"已删除", " 已删除 "},
		{"Deleted", "dElEtEd"},
		{"Deleted Items", "  Deleted\tItems  "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			folderID := newID("fld")
			if _, err := a.db.Exec(`INSERT INTO folders(id,mailbox_id,name,role,created_at) VALUES(?,?,?,?,'')`, folderID, mailbox.ID, tc.name, tc.name); err != nil {
				t.Fatal(err)
			}
			ids := make([]string, 3)
			for i := range ids {
				ids[i] = insertRawMessageForTest(t, a, mailbox.ID, folderID, "", "<"+newID("legacy")+"@example.test>", "body")
			}
			if _, err := a.db.Exec("UPDATE messages SET is_read=1 WHERE id=?", ids[0]); err != nil {
				t.Fatal(err)
			}
			page := getMailMessagePage(t, client, "/api/mail/messages?mailboxId="+mailbox.ID+"&folder="+url.QueryEscape(tc.lookup))
			if page.TotalCount != 3 {
				t.Fatalf("listed messages=%d, want 3", page.TotalCount)
			}
			req := map[string]any{"mailboxId": mailbox.ID, "folder": tc.lookup, "preview": true, "limit": 1}
			check := func(updated, remaining, unread int) {
				t.Helper()
				var res struct {
					Updated, Remaining int
					Preview            bool
				}
				if code := client.do("POST", "/api/mail/read-all", req, &res); code != http.StatusOK || res.Updated != updated || res.Remaining != remaining || res.Preview != req["preview"] {
					t.Fatalf("request=%v status=%d result=%+v, want updated=%d remaining=%d", req, code, res, updated, remaining)
				}
				var count, actualUnread int
				if err := a.db.QueryRow("SELECT COUNT(*),SUM(CASE WHEN is_read=0 THEN 1 ELSE 0 END) FROM messages WHERE folder_id=?", folderID).Scan(&count, &actualUnread); err != nil {
					t.Fatal(err)
				}
				if count != 3 || actualUnread != unread {
					t.Fatalf("folder messages=%d unread=%d, want 3/%d", count, actualUnread, unread)
				}
				var controlFolder string
				var controlRead int
				if err := a.db.QueryRow("SELECT folder_id,is_read FROM messages WHERE id=?", trashMessage).Scan(&controlFolder, &controlRead); err != nil || controlFolder != trashID || controlRead != 0 {
					t.Fatalf("Trash control: folder=%q read=%d err=%v", controlFolder, controlRead, err)
				}
			}
			check(0, 2, 2)
			req["preview"] = false
			check(1, 1, 1)
			check(1, 0, 0)
			check(0, 0, 0)
			req["read"] = false
			req["preview"] = true
			req["limit"] = 2
			check(0, 3, 0)
			req["preview"] = false
			check(2, 1, 2)
			check(1, 0, 3)
			check(0, 0, 3)
		})
	}
}

func TestReadAllMissingLegacyFolderDoesNotCreateIt(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, client := testServerClient(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	for _, preview := range []bool{true, false} {
		req := map[string]any{"mailboxId": mailbox.ID, "folder": "Deleted Items", "preview": preview}
		if code := client.do("POST", "/api/mail/read-all", req, nil); code != http.StatusNotFound {
			t.Errorf("missing folder preview=%v: status=%d, want 404", preview, code)
		}
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND name='Deleted Items'", mailbox.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("missing folder created: count=%d err=%v", count, err)
	}
}
