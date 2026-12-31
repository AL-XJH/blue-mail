package app

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"

	"blue-mail-api/internal/backup/online"
)

var errBackupExportRuntime = errors.New("cannot safely exclude runtime backup jobs from export")

func sanitizeBackupExportRuntime(ctx context.Context, copyPath string) (int, error) {
	return prepareSQLiteBackupExport(ctx, copyPath, nil)
}

// prepareSQLiteBackupExport operates ONLY on the private, standalone SQLite
// copy just produced by SnapshotSQLite, never on App.db or a live DB path.
// Backup queue/lease/job-history rows are execution state, not portable work:
// replaying a restored Pending queue could upload data or recursively capture
// another snapshot. Preserve the destination vault and all unrelated settings.
// Mail delivery and scheduled-send state require separate restore activation
// handling; this helper deliberately does not modify those business records.
func prepareSQLiteBackupExport(ctx context.Context, copyPath string, attachments *backupAttachmentPlan) (omittedJobs int, result error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	info, err := os.Lstat(copyPath)
	if err != nil || !info.Mode().IsRegular() {
		return 0, errBackupExportRuntime
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(copyPath + suffix); !errors.Is(err, fs.ErrNotExist) {
			return 0, errBackupExportRuntime
		}
	}
	uri, err := online.SQLiteURI(copyPath, "mode=rw&_pragma=trusted_schema(OFF)&_pragma=busy_timeout(100)")
	if err != nil {
		return 0, errBackupExportRuntime
	}
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return 0, errBackupExportRuntime
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err := db.Close(); err != nil && result == nil {
			omittedJobs, result = 0, errBackupExportRuntime
		}
		if result != nil {
			return
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Lstat(copyPath + suffix); !errors.Is(err, fs.ErrNotExist) {
				omittedJobs, result = 0, errBackupExportRuntime
				return
			}
		}
	}()
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil || journal != "delete" {
		return 0, errBackupExportRuntime // Never change the source journal mode.
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, errBackupExportRuntime
	}
	defer tx.Rollback()
	if attachments != nil {
		if err := attachments.prepare(ctx, tx); err != nil {
			return 0, err
		}
		if err := omitSQLiteBackupAttachments(ctx, tx, attachments.omitted); err != nil {
			return 0, err
		}
	}
	omittedJobs, err = omitSQLiteBackupRuntime(ctx, tx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, errBackupExportRuntime
	}
	return omittedJobs, nil
}

func omitSQLiteBackupRuntime(ctx context.Context, tx *sql.Tx) (int, error) {
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT type FROM sqlite_schema WHERE name='system_settings'`).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil // Minimal supported fixtures have no runtime settings.
	}
	if err != nil || kind != "table" {
		return 0, errBackupExportRuntime
	}
	// The application has no triggers on this table. Do not execute arbitrary
	// imported trigger code while changing what should be an isolated copy.
	var triggers int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type='trigger' AND tbl_name='system_settings'`).Scan(&triggers); err != nil || triggers != 0 {
		return 0, errBackupExportRuntime
	}
	// Literal, case-sensitive GLOB prefixes let SQLite seek the binary key
	// index. Keep job deletion separate so its row count excludes all other
	// execution state without a second pass over the job keys.
	jobs, err := tx.ExecContext(ctx, `DELETE FROM system_settings WHERE "key" GLOB '`+backupJobPrefix+`*'`)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errBackupExportRuntime
	}
	count, err := jobs.RowsAffected()
	if err != nil || count < 0 || int64(int(count)) != count {
		return 0, errBackupExportRuntime
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM system_settings WHERE "key" IN (?,?)
 OR "key" GLOB '`+backupDriveOAuthPrefix+`*'
 OR "key" GLOB '`+backupTransferPrefix+`*'
 OR "key" GLOB '`+backupDiscoveryPrefix+`*'`, backupRegistryKey, backupSchedulesKey); err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errBackupExportRuntime
	}
	return int(count), nil
}

func omitSQLiteBackupAttachments(ctx context.Context, tx *sql.Tx, omitted map[string]bool) error {
	if len(omitted) == 0 {
		return nil
	}
	var triggers int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type='trigger' AND tbl_name='attachments' COLLATE NOCASE`).Scan(&triggers); err != nil || triggers != 0 {
		return errBackupSnapshotInvalid
	}
	ids := make([]any, 0, len(omitted))
	for id := range omitted {
		ids = append(ids, id)
	}
	for batch := range slices.Chunk(ids, 256) {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		res, err := tx.ExecContext(ctx, "DELETE FROM attachments WHERE id IN ("+marks+")", batch...)
		if err != nil {
			return errBackupSnapshotInvalid
		}
		if n, err := res.RowsAffected(); err != nil || n != int64(len(batch)) {
			return errBackupSnapshotInvalid
		}
	}
	return nil
}
