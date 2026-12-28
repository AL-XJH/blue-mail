package app

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
)

func TestSnoozeSurvivesOnlineBackupRestore(t *testing.T) {
	a, user, mb := snoozeFixture(t)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "")
	id := insertPaginationTestMessage(t, a, mb, inbox, a.now(), false)
	s, err := a.snoozeMessage(t.Context(), user.ID, id, a.now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_, req, data := restoreJobFixture(t, a)
	job, execution, err := a.admitBackupRestore(t.Context(), "synthetic-admin", req)
	if err != nil || execution == nil {
		t.Fatal("restore admission failed", err)
	}
	a.backupDownloadFile = func(_ context.Context, _ storage.Destination, _, hash, output string, _ storage.Options, _ storage.Credentials) (storage.DownloadReceipt, error) {
		return storage.DownloadReceipt{SHA256: hash, Bytes: int64(len(data))}, os.WriteFile(output, data, 0600)
	}
	a.runBackupRestore(t.Context(), *execution)
	stored, _, err := a.backupReadJob(t.Context(), job.ID)
	if err != nil || stored.Status != "succeeded" || !stored.Restore.Ready {
		t.Fatalf("restore status=%s code=%s err=%v", stored.Status, stored.ErrorCode, err)
	}
	path := filepath.Join(a.config().BackupRestoreDir, stored.Restore.Directory, "recovered", "snapshot", "data", "blue-mail.db")
	db, err := sql.Open("sqlite", path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var wake string
	if err := db.QueryRow("SELECT s.wake_at"+activeSnoozes+" AND s.message_id=?", id).Scan(&wake); err != nil || wake != s.Until {
		t.Fatalf("restored wake=%q err=%v", wake, err)
	}
}
