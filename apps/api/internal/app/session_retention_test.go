package app

import (
	"testing"
	"time"
)

func TestCleanupRetentionSameSecond(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, box := defaultAdminUserAndMailbox(t, a)
	account, _, _ := seedMirrorAccount(t, a, user.ID, box.ID)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, ns := range []int{0, 100000000, 110000000} {
		now := time.Date(2026, 8, 1+i, 10, 0, 0, ns, time.UTC)
		a.setNow(func() time.Time { return now })
		for j, delta := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
			id := newID("retention")
			at := now.Add(delta)
			audit := queueTimestamp(at.Add(-sendAuditRetention))
			created := at.Add(-mailboxCreationEventRetention).Format(time.RFC3339Nano)
			run := at.Add(-externalIMAPSyncRunRetention).Format(time.RFC3339Nano)
			pending := at.Add(-externalIMAPPendingRetention).Format(time.RFC3339Nano)
			exec("INSERT INTO send_audit_events(id,source,event,status,created_at) VALUES(?,'webmail','queued','queued',?)", id, audit)
			exec("INSERT INTO mailbox_creation_events(id,user_id,mailbox_id,created_at) VALUES(?,?,?,?)", id, user.ID, box.ID, created)
			exec("INSERT INTO external_imap_sync_runs(id,account_id,folder,status,started_at) VALUES(?,?,'INBOX','ok',?)", id, account, run)
			exec("INSERT INTO external_imap_pending_fetches(account_id,remote_folder,uid_validity,uid,attempts,last_error,next_attempt_at,created_at,updated_at) VALUES(?,?,1,?,1,'',?,?,?)", account, id, j+1, pending, pending, pending)
			a.cleanupExpiredRows(t.Context())
			for _, table := range []string{"send_audit_events", "mailbox_creation_events", "external_imap_sync_runs", "external_imap_pending_fetches"} {
				column := "id"
				if table == "external_imap_pending_fetches" {
					column = "remote_folder"
				}
				var kept int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE "+column+"=?", id).Scan(&kept); err != nil || kept != boolInt(delta >= 0) {
					t.Errorf("%s fraction=%d delta=%s kept=%d err=%v", table, ns, delta, kept, err)
				}
			}
		}
	}
}

func TestCleanupAuditMixedTimestampPrecision(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	cutoff := time.Date(2026, 9, 1, 0, 0, 0, 110000000, time.UTC)
	a.setNow(func() time.Time { return cutoff.Add(sendAuditRetention) })
	// Legacy rows omit trailing zeroes. A whole second and .1Z are both
	// earlier than the cutoff even though they sort after .110000000Z.
	expected := map[string]bool{}
	for _, delta := range []time.Duration{-110 * time.Millisecond, -10 * time.Millisecond, -time.Nanosecond, 0, time.Nanosecond} {
		for _, layout := range []string{time.RFC3339Nano, messageTimestampLayout} {
			id := newID("audit")
			stamp := cutoff.Add(delta).Format(layout)
			if _, err := a.db.Exec("INSERT INTO send_audit_events(id,source,event,status,created_at) VALUES(?,'webmail','queued','queued',?)", id, stamp); err != nil {
				t.Fatal(err)
			}
			expected[id] = delta >= 0
		}
	}
	a.cleanupExpiredRows(t.Context())
	for id, want := range expected {
		var n int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM send_audit_events WHERE id=?", id).Scan(&n); err != nil || n != boolInt(want) {
			t.Errorf("remaining=%d want=%t err=%v", n, want, err)
		}
	}
}
