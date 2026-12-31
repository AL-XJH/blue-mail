package app

import (
	"os"
	"testing"
)

func TestRuleFlagsBumpModSeqOnce(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	_, box := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	inbox, err := a.ensureFolder(ctx, box.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	id := seedRuleMessage(t, a, box.ID, inbox, "sender@example.test", "Sender")
	var initial int64
	if err := a.db.QueryRow("SELECT highest_modseq FROM folders WHERE id=?", inbox).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	for i, action := range []string{"star", "mark-read"} {
		for attempt := range 2 {
			if err := a.applyRuleAction(ctx, box.ID, id, "rule", MailRuleAction{Type: action}, false, nil); err != nil {
				t.Fatal(err)
			}
			var read, star int
			var messageSeq, folderSeq int64
			var path string
			if err := a.db.QueryRow("SELECT m.is_read,m.is_starred,m.imap_modseq,f.highest_modseq,m.raw_path FROM messages m JOIN folders f ON f.id=m.folder_id WHERE m.id=?", id).Scan(&read, &star, &messageSeq, &folderSeq, &path); err != nil {
				t.Fatal(err)
			}
			if read != i || star != 1 || messageSeq != folderSeq || folderSeq != initial+int64(i+1) {
				t.Errorf("%s attempt %d: read=%d star=%d modseq=%d folder delta=%d", action, attempt, read, star, messageSeq, folderSeq-initial)
			}
			if _, err := os.Stat(path); err != nil || maildirPathWithFlags(path, read == 1, true) != path {
				t.Fatal("flags disagreed with Maildir file", err)
			}
		}
	}
}
