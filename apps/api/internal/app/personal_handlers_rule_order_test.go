package app

import "testing"

func TestRuleOrderWithinSecond(t *testing.T) {
	a, admin, box := newAdminPaginationTest(t)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	ctx := t.Context()
	inbox, err := a.ensureFolder(ctx, box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id := seedRuleMessage(t, a, box.ID, inbox, "sender@example.test", "Sender")
	// The first match stops processing. Stored UTC timestamps can omit the
	// entire fraction or trailing zeros, and equal instants use the ID.
	for _, tc := range []struct{ id, stamp, action string }{
		{"first", "2026-02-01T00:00:00Z", "star"},
		{"second", "2026-02-01T00:00:00.1Z", "mark-read"},
		{"third", "2026-02-01T00:00:00.100000000Z", "mark-read"},
		{"fourth", "2026-02-01T00:00:00.11Z", "mark-read"},
	} {
		if _, err := a.db.Exec("INSERT INTO mail_rules(id,user_id,mailbox_id,name,action,subject_contains,stop_processing,enabled,created_at,updated_at) VALUES(?,?,?,?,?,'hello',1,1,?,?)", tc.id, box.UserID, box.ID, tc.id, tc.action, tc.stamp, tc.stamp); err != nil {
			t.Fatal(err)
		}
	}
	var list struct{ Items []MailRule }
	if code := admin.do("GET", "/api/me/rules", nil, &list); code != 200 || len(list.Items) != 4 {
		t.Fatal(code, len(list.Items))
	}
	for i, want := range []string{"first", "second", "third", "fourth"} {
		if list.Items[i].ID != want {
			t.Errorf("rule %d=%s want %s", i, list.Items[i].ID, want)
		}
	}
	a.applyInboundControls(ctx, id, box.ID, "sender@example.test", "hello")
	var read, star int
	if err := a.db.QueryRow("SELECT is_read,is_starred FROM messages WHERE id=?", id).Scan(&read, &star); err != nil || read != 0 || star != 1 {
		t.Errorf("read=%d star=%d err=%v", read, star, err)
	}
}
