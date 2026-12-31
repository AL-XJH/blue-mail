package app

import (
	"os"
	"sync"
	"testing"
)

func TestExistingRuleMoveKeepsNewLocation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		actions []MailRuleAction
		folders []string
		maildir bool
	}{
		{"trash", []MailRuleAction{{Type: "archive"}, {Type: "star"}}, []string{"Trash"}, true},
		{"spam", []MailRuleAction{{Type: "move", Value: "Receipts"}, {Type: "star"}}, []string{"Spam"}, false},
		{"restored", []MailRuleAction{{Type: "trash"}, {Type: "star"}}, []string{"Trash", "Inbox"}, false},
		{"star-first", []MailRuleAction{{Type: "star"}, {Type: "archive"}}, []string{"Trash"}, true},
		{"read-first", []MailRuleAction{{Type: "mark-read"}, {Type: "move", Value: "Receipts"}}, []string{"Spam"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			if tc.maildir {
				a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
			}
			ctx := t.Context()
			user, box := defaultAdminUserAndMailbox(t, a)
			id, msg, _ := insertInboxMessage(t, a, ctx, box.ID, "<rule-wait@example.test>", false)
			rule := MailRule{
				Conditions: []MailRuleCondition{{Field: "subject", Operator: "equals", Value: msg.Subject}},
				Actions:    tc.actions,
			}
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			var applied, failed int64
			var applyErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				applied, failed, applyErr = a.applyRuleToExistingMessages(ctx, user.ID, box.ID, rule)
			}()
			t.Cleanup(func() { <-done })
			waitForMaildirLockWaiters(t, a, id, 1)

			// 在规则选中邮件后、取得锁前完成用户的移动。
			for _, name := range tc.folders {
				folder, err := a.ensureFolder(ctx, box.ID, name)
				if err != nil {
					t.Fatal(err)
				}
				state, err := a.maildirMessageState(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if tc.maildir {
					raw, err := os.ReadFile(state.RawPath)
					if err != nil {
						t.Fatal(err)
					}
					err = a.writeRawMessageToMaildirFolderLocked(ctx, id, folder, raw, true, true)
					if err != nil {
						t.Fatal(err)
					}
				} else if err := a.commitMaildirPath(ctx, id, state, folder, "", true); err != nil {
					t.Fatal(err)
				}
			}
			want, err := a.maildirMessageState(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			unlock()
			<-done
			if applied != 0 || failed != 0 || applyErr != nil {
				t.Errorf("applied=%d failed=%d err=%v, want skipped", applied, failed, applyErr)
			}
			if got, err := a.maildirMessageState(ctx, id); err != nil || got != want {
				t.Errorf("rule changed message after move, folder changed=%t starred=%t err=%v", got.FolderID != want.FolderID, got.IsStarred, err)
			}
			if tc.maildir {
				if _, err := os.Stat(want.RawPath); err != nil {
					t.Errorf("moved file missing: %v", err)
				}
			}
		})
	}
}

func TestExistingRuleMoveFollowsOwnActions(t *testing.T) {
	a, ctx, box := invariantFixture(t)
	stopTestWorkers(a)
	id, msg, _ := insertInboxMessage(t, a, ctx, box, "<rule-moves@example.test>", false)
	rule := MailRule{
		Conditions: []MailRuleCondition{{Field: "subject", Operator: "equals", Value: msg.Subject}},
		Actions:    []MailRuleAction{{Type: "mark-read"}, {Type: "archive"}, {Type: "star"}, {Type: "move", Value: "Receipts"}},
	}
	applied, failed, err := a.applyRuleToExistingMessages(ctx, benchUser(t, a).ID, box, rule)
	if applied != 1 || failed != 0 || err != nil {
		t.Fatalf("applied=%d failed=%d err=%v", applied, failed, err)
	}
	state, err := a.maildirMessageState(ctx, id)
	if err != nil || !state.IsStarred || !state.IsRead {
		t.Fatalf("read=%t starred=%t err=%v", state.IsRead, state.IsStarred, err)
	}
	if _, total := folderCounts(t, a, ctx, box, "Receipts"); total != 1 {
		t.Fatalf("receipts count=%d, want 1", total)
	}
}
