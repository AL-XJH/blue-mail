package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// Finish the user's change after the matching batch closes its cursor and
// before the rule starts writing labels. Use an independent SQLite connection.
type ruleLabelInterleavingConnector struct {
	driver       driver.Driver
	dsn          string
	run          func()
	beforeInsert func() error
}

func (c ruleLabelInterleavingConnector) Driver() driver.Driver { return c.driver }

func (c ruleLabelInterleavingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &ruleLabelInterleavingConn{Conn: conn, run: c.run, beforeInsert: c.beforeInsert}, nil
}

type ruleLabelInterleavingConn struct {
	driver.Conn
	run          func()
	beforeInsert func() error
}

func (c *ruleLabelInterleavingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err == nil && c.run != nil && strings.Contains(query, "FROM messages m LEFT JOIN folders f") {
		return &ruleLabelInterleavingRows{Rows: rows, run: c.run}, nil
	}
	return rows, err
}

func (c *ruleLabelInterleavingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.beforeInsert != nil && strings.Contains(query, "INTO message_labels") {
		if err := c.beforeInsert(); err != nil {
			return nil, err
		}
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

type ruleLabelInterleavingRows struct {
	driver.Rows
	run func()
}

func (r *ruleLabelInterleavingRows) Close() error {
	err := r.Rows.Close()
	if err == nil {
		r.run()
	}
	return err
}

func TestExistingRuleLabelsSkipChangedLocation(t *testing.T) {
	for _, mode := range []string{"batch-id", "mixed-id", "mailbox-name", "account-name"} {
		for _, change := range []string{"trash", "spam", "restored", "flags"} {
			t.Run(mode+"/"+change, func(t *testing.T) {
				a := newTestApp(t)
				stopTestWorkers(a)
				a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
				ctx := t.Context()
				_, box := defaultAdminUserAndMailbox(t, a)
				id, msg, inbox := insertInboxMessage(t, a, ctx, box.ID, "<rule-label-moved@example.test>", false)
				stable, _, _ := insertInboxMessage(t, a, ctx, box.ID, "<rule-label-stable@example.test>", false)
				label, err := a.ensureLabel(ctx, box.ID, "Existing receipts", "")
				if err != nil {
					t.Fatal(err)
				}
				// An existing association still counts as successfully applied.
				if err := a.addMessageLabel(ctx, stable, label.ID); err != nil {
					t.Fatal(err)
				}
				trash, err := a.ensureFolder(ctx, box.ID, "Trash")
				if err != nil {
					t.Fatal(err)
				}
				spam, err := a.ensureFolder(ctx, box.ID, "Spam")
				if err != nil {
					t.Fatal(err)
				}
				changes := make(chan error, 1)
				run := sync.OnceFunc(func() {
					var err error
					switch change {
					case "trash", "restored":
						err = a.moveMessageMaildir(ctx, id, trash)
						if err == nil && change == "restored" {
							err = a.moveMessageMaildir(ctx, id, inbox)
						}
					case "spam":
						err = a.moveMessageMaildir(ctx, id, spam)
					case "flags":
						read, starred := true, true
						err = a.updateMessageMaildirFlags(ctx, id, &read, &starred)
					}
					changes <- err
				})
				instance := cloneTestApp(a)
				instance.db = sql.OpenDB(ruleLabelInterleavingConnector{driver: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath), run: run})
				instance.db.SetMaxOpenConns(1)
				defer instance.db.Close()
				server, admin := loginTelegramTestAdmin(t, instance)
				defer server.Close()
				action := MailRuleAction{Type: "label", LabelID: label.ID}
				scope := box.ID
				if mode == "mailbox-name" || mode == "account-name" {
					action.LabelID, action.Value = "", label.Name
				}
				if mode == "account-name" {
					scope = "all"
				}
				actions := []MailRuleAction{action}
				if mode == "mixed-id" {
					actions = append(actions, MailRuleAction{Type: "star"})
				}
				var rule MailRule
				code := admin.do("POST", "/api/me/rules", map[string]any{
					"mailboxId": scope, "name": "Label existing mail", "applyToExisting": true,
					"conditions": []MailRuleCondition{{Field: "subject", Operator: "equals", Value: msg.Subject}},
					"actions":    actions,
				}, &rule)
				select {
				case err := <-changes:
					if err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("matching batch did not trigger the user's change")
				}
				want := int64(1)
				if change == "flags" {
					want = 2
				}
				if code != http.StatusCreated || rule.AppliedExistingCount != want || rule.AppliedExistingFailed != 0 {
					t.Errorf("status=%d applied=%d failed=%d, want 201/%d/0", code, rule.AppliedExistingCount, rule.AppliedExistingFailed, want)
				}
				var links, movedLinks int64
				if err := a.db.QueryRow(`SELECT COUNT(*),COALESCE(SUM(CASE WHEN message_id=? THEN 1 ELSE 0 END),0)
					FROM message_labels WHERE label_id=?`, id, label.ID).Scan(&links, &movedLinks); err != nil {
					t.Fatal(err)
				}
				if links != want || movedLinks != want-1 {
					t.Errorf("links=%d changed-message links=%d, want %d/%d", links, movedLinks, want, want-1)
				}
				wantFolder := inbox
				if change == "trash" {
					wantFolder = trash
				} else if change == "spam" {
					wantFolder = spam
				}
				if folder := folderIDOfMessage(t, a, id); folder != wantFolder {
					t.Error("rule changed the user's destination folder")
				}
				if inUse := instance.db.Stats().InUse; inUse != 0 {
					t.Errorf("connections still in use: %d", inUse)
				}
			})
		}
	}
}

func TestExistingRuleLabelsRetryChecksLocation(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ctx := t.Context()
	user, box := defaultAdminUserAndMailbox(t, a)
	id, msg, _ := insertInboxMessage(t, a, ctx, box.ID, "<rule-label-retry@example.test>", false)
	stable, _, _ := insertInboxMessage(t, a, ctx, box.ID, "<rule-label-retry-stable@example.test>", false)
	label, err := a.ensureLabel(ctx, box.ID, "Retry receipts", "")
	if err != nil {
		t.Fatal(err)
	}
	trash, err := a.ensureFolder(ctx, box.ID, "Trash")
	if err != nil {
		t.Fatal(err)
	}
	fault := errors.New("temporary label batch failure")
	var once sync.Once
	var moveErr error
	instance := cloneTestApp(a)
	instance.db = sql.OpenDB(ruleLabelInterleavingConnector{
		driver: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath),
		beforeInsert: func() error {
			var err error
			once.Do(func() {
				moveErr = a.moveMessageMaildir(ctx, id, trash)
				err = fault
			})
			return err
		},
	})
	instance.db.SetMaxOpenConns(1)
	defer instance.db.Close()
	rule := MailRule{Conditions: []MailRuleCondition{{Field: "subject", Operator: "equals", Value: msg.Subject}},
		Actions: []MailRuleAction{{Type: "label", LabelID: label.ID}}}
	applied, failed, err := instance.applyRuleToExistingMessages(ctx, user.ID, box.ID, rule)
	if moveErr != nil {
		t.Fatal(moveErr)
	}
	if err != nil || applied != 1 || failed != 0 {
		t.Fatalf("applied=%d failed=%d err=%v, want 1/0/nil", applied, failed, err)
	}
	var labeled string
	if err := a.db.QueryRow("SELECT message_id FROM message_labels WHERE label_id=?", label.ID).Scan(&labeled); err != nil || labeled != stable {
		t.Fatalf("retry labeled the wrong message: %v", err)
	}
	if inUse := instance.db.Stats().InUse; inUse != 0 {
		t.Errorf("connections still in use: %d", inUse)
	}
}

func TestExistingRuleLabelsFollowOwnMoves(t *testing.T) {
	a, ctx, box := invariantFixture(t)
	stopTestWorkers(a)
	id, msg, _ := insertInboxMessage(t, a, ctx, box, "<rule-label-own-moves@example.test>", false)
	label, err := a.ensureLabel(ctx, box, "First receipts", "")
	if err != nil {
		t.Fatal(err)
	}
	rule := MailRule{
		Conditions: []MailRuleCondition{{Field: "subject", Operator: "equals", Value: msg.Subject}},
		Actions: []MailRuleAction{
			{Type: "archive"}, {Type: "label", LabelID: label.ID}, {Type: "star"},
			{Type: "move", Value: "Receipts"}, {Type: "label", Value: "Second receipts"}, {Type: "mark-read"},
		},
	}
	applied, failed, err := a.applyRuleToExistingMessages(ctx, benchUser(t, a).ID, box, rule)
	if err != nil || applied != 1 || failed != 0 {
		t.Fatalf("applied=%d failed=%d err=%v, want 1/0/nil", applied, failed, err)
	}
	state, err := a.maildirMessageState(ctx, id)
	if err != nil || !state.IsRead || !state.IsStarred {
		t.Fatalf("read=%t starred=%t err=%v", state.IsRead, state.IsStarred, err)
	}
	if _, count := folderCounts(t, a, ctx, box, "Receipts"); count != 1 {
		t.Errorf("Receipts count=%d, want 1", count)
	}
	labels, err := a.labelsForMessage(ctx, id)
	if err != nil || len(labels) != 2 || labels[0].Name != "First receipts" || labels[1].Name != "Second receipts" {
		t.Fatalf("labels=%v err=%v", labels, err)
	}
}
