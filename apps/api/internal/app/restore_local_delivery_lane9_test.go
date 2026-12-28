package app

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/install"
	"filippo.io/age"
)

// Capture the real lease between claim and Inbox insertion. The live worker
// completes before encryption, but the recovered copy must stay at the cut.
func TestLane9RestoreDuringLocalDelivery(t *testing.T) {
	ctx := t.Context()
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.MaildirRoot = t.TempDir() })
	if _, _, err := a.backfillSQLiteMessagesToMaildir(ctx); err != nil {
		t.Fatal(err)
	}
	_, box := defaultAdminUserAndMailbox(t, a)
	if _, err := a.ensureFolder(ctx, box.ID, "Inbox"); err != nil {
		t.Fatal(err)
	}
	now := a.now().UTC()
	plan, err := a.resolveLocalDelivery(ctx, []string{box.Address})
	if err != nil {
		t.Fatal(err)
	}
	var jobs []localDeliveryJob
	for _, label := range []string{"running", "pending", "withdrawn"} {
		msg := storedMessage{MessageID: "<" + label + "@example.test>", Subject: label, BodyText: "frozen payload", From: "sender@example.test", To: []string{box.Address}, SentAt: now, ReceivedAt: now}
		batch, err := prepareLocalJobs(newID("msg"), plan, msg, nil)
		if err != nil || len(batch) != 1 {
			t.Fatalf("prepare %s jobs=%d err=%v", label, len(batch), err)
		}
		jobs = append(jobs, batch[0])
	}
	if _, err := a.enqueueDelivery(ctx, nil, jobs); err != nil {
		t.Fatal(err)
	}
	running, withdrawn := jobs[0], jobs[2]
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET status='canceled' WHERE id=?", withdrawn.id); err != nil {
		t.Fatal(err)
	}
	var snapshot *PreparedOnlineBackup
	var lease string
	workspace := privateBackupTestDir(t)
	var captureErr error
	worker := interleaveBeforeTransaction(t, a, func() {
		captureErr = a.db.QueryRow("SELECT lease_token FROM local_delivery_jobs WHERE id=? AND status='sending' AND attempts=1 AND message_id=''", running.id).Scan(&lease)
		if captureErr != nil {
			return
		}
		snapshot, captureErr = PrepareOnlineBackup(ctx, *a.config(), workspace, DefaultOnlineBackupOptions())
	})
	worker.policy = a.policy
	worker.processLocalDelivery(ctx, running.id)
	if snapshot == nil || captureErr != nil || lease == "" {
		t.Fatalf("snapshot during active lease: %v", captureErr)
	}
	defer snapshot.Close()
	checkLive := func() {
		t.Helper()
		var count int
		err := a.db.QueryRow(`SELECT COUNT(*) FROM local_delivery_jobs j JOIN messages m ON m.id=j.message_id
  JOIN delivery_events e ON e.sent_message_id=j.source_id AND e.rfc_message_id=m.message_id
  WHERE j.id=? AND j.status='delivered' AND j.payload='' AND e.provider='local' AND e.status='delivered'`, running.id).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("live delivery count=%d err=%v", count, err)
		}
	}
	checkLive()
	prepared := lane9PrepareLocalArchive(t, snapshot.Path)
	defer prepared.Close()
	var report struct {
		Paused map[string]int `json:"localDeliveryPausedByOriginalStatus"`
	}
	data, err := os.ReadFile(filepath.Join(prepared.Path, "INSTALL-PLAN.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &report); err != nil || !maps.Equal(report.Paused, map[string]int{"sending": 1, "queued": 1}) {
		t.Fatalf("paused counts=%v err=%v", report.Paused, err)
	}

	// Exercise the worker entry points on a disposable database copy only.
	// The prepared tree stays sealed and is never activated.
	dbBytes, err := os.ReadFile(filepath.Join(prepared.Path, "data", "blue-mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	isolated := cloneTestApp(a)
	isolated.policy = a.policy
	isolated.updateConfig(func(c *Config) {
		c.DataDir = t.TempDir()
		c.DBPath = filepath.Join(c.DataDir, "copy.db")
		c.MaildirRoot = t.TempDir()
	})
	if err := os.WriteFile(isolated.config().DBPath, dbBytes, 0600); err != nil {
		t.Fatal(err)
	}
	isolated.db, err = sql.Open("sqlite", sqliteDSN(isolated.config().DBPath))
	if err != nil {
		t.Fatal(err)
	}
	defer isolated.db.Close()
	checkFrozen := func() {
		t.Helper()
		for _, job := range jobs {
			want, tries, token := "restore_paused", 0, ""
			switch job.id {
			case running.id:
				tries, token = 1, lease
			case withdrawn.id:
				want = "canceled"
			}
			var state, body, gotLease string
			var attempts int
			err := isolated.db.QueryRow("SELECT status,payload,attempts,lease_token FROM local_delivery_jobs WHERE id=? AND message_id=''", job.id).Scan(&state, &body, &attempts, &gotLease)
			if err != nil || state != want || body != job.payload || attempts != tries || gotLease != token {
				t.Fatalf("restored status=%s want=%s attempts=%d err=%v", state, want, attempts, err)
			}
		}
		var messages, receipts int
		if err := isolated.db.QueryRow("SELECT (SELECT COUNT(*) FROM messages WHERE message_id IN ('<running@example.test>','<pending@example.test>','<withdrawn@example.test>')), (SELECT COUNT(*) FROM delivery_events WHERE provider='local')").Scan(&messages, &receipts); err != nil || messages != 0 || receipts != 0 {
			t.Fatalf("restored messages=%d receipts=%d err=%v", messages, receipts, err)
		}
	}
	checkFrozen()
	// A stale completion with the original lease cannot publish a receipt.
	tx, err := isolated.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = isolated.finishLocalDelivery(ctx, tx, running.id, lease, running.sourceID, "<running@example.test>", []string{box.Address})
	tx.Rollback()
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale completion: %v", err)
	}
	isolated.setNow(func() time.Time { return now.Add(2 * localDeliveryLeaseDuration) })
	isolated.processLocalJobs(ctx, jobs)
	checkFrozen()
	// Prove the copy can accept writes and claim fresh work at this time.
	control := storedMessage{MessageID: "<control@example.test>", Subject: "control", From: "sender@example.test", To: []string{box.Address}, SentAt: now, ReceivedAt: now}
	if err := isolated.deliverLocalRecipients(ctx, newID("msg"), control.To, control, nil); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := isolated.db.QueryRow("SELECT COUNT(*) FROM messages WHERE message_id=?", control.MessageID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("fresh deliveries=%d err=%v", count, err)
	}
	checkLive()
}

func lane9PrepareLocalArchive(t *testing.T, snapshot string) *install.Prepared {
	t.Helper()
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	limits := backup.DefaultLimits()
	var encrypted bytes.Buffer
	if _, err := backup.WriteOnline(t.Context(), snapshot, &encrypted, identity.Recipient().String(), limits); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(encrypted.Bytes())
	out := filepath.Join(t.TempDir(), "recovered")
	if _, err := backup.Restore(t.Context(), &encrypted, out, identity.String(), hex.EncodeToString(digest[:]), limits); err != nil {
		t.Fatal(err)
	}
	receipt, err := backup.StagedOnlineReportSHA256(t.Context(), out)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := install.Prepare(t.Context(), out, privateBackupTestDir(t), "/runtime/data", "/runtime/mail", limits, receipt)
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}
