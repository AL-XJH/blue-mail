package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestOutboundWebhookSchemaAndRestore(t *testing.T) {
	a := newTelegramTestApp(t)
	user, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO outbound_webhooks(id,user_id,credentials,event_mask,enabled,updated_at) VALUES ('hook',?,'fixture',1,1,?)`, user.ID, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO outbound_webhook_outbox(id,webhook_id,mailbox_id,event_key,event_type,payload_json,next_attempt_at,created_at,updated_at)
 VALUES('event','hook',?,'message:m','message.received','{}',?,?,?)`, mb.ID, stamp, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ensureOutboundWebhookSchema(ctx, a.db, databaseDriverSQLite); err != nil {
			t.Fatal(err)
		}
	}
	check := func(enabled, count int) {
		t.Helper()
		var active, n int
		if err := a.db.QueryRow(`SELECT COALESCE(MAX(enabled),0),(SELECT COUNT(*) FROM outbound_webhook_outbox) FROM outbound_webhooks`).Scan(&active, &n); err != nil || active != enabled || n != count {
			t.Fatalf("enabled=%d events=%d err=%v", active, n, err)
		}
	}
	check(1, 1)
	if err := os.WriteFile(filepath.Join(a.config().DataDir, "restore-install-plan.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.pauseRestoredOutboundWebhooks(ctx); err != nil {
		t.Fatal(err)
	}
	check(0, 1)
	if _, err := a.db.Exec("UPDATE outbound_webhooks SET enabled=1,restore_id=?", a.outboundWebhookRestoreID); err != nil {
		t.Fatal(err)
	}
	if err := a.pauseRestoredOutboundWebhooks(ctx); err != nil {
		t.Fatal(err)
	}
	check(1, 1)
	if _, err := a.db.Exec("DELETE FROM outbound_webhooks WHERE user_id=?", user.ID); err != nil {
		t.Fatal(err)
	}
	check(0, 0)
}

func TestOutboundWebhookArchiveTableSet(t *testing.T) {
	a, _ := countedAdminApp(t)
	seedExternalSchemaHistory(t, a)
	tables := slices.Clone(externalSchemaTables)
	for _, extra := range [][]string{nil, {outboundSettingsTable, outboundOutboxTable}, {outboundSettingsTable}, {outboundOutboxTable}, {outboundSettingsTable, "unrecognized"}} {
		err := validateExternalSchema(t.Context(), a.db, append(tables, extra...), testMigrationName)
		valid := len(extra) == 0 || slices.Contains(extra, outboundOutboxTable) && slices.Contains(extra, outboundSettingsTable)
		if (err == nil) != valid {
			t.Fatalf("extension %v err=%v", extra, err)
		}
	}
}
