// Package online contains live-source collectors. A database export alone is
// NOT a complete mail backup: Maildir, attachments and keys need coordination.
package online

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

// SnapshotSQLite uses its own read-only connection, not the application's
// connection pool. The online backup API copies small page batches, releasing
// source read locks between steps. WAL writers remain enabled. Heavy concurrent
// WAL read snapshot stays pinned across batches so mail writes and the backup's
// own lease heartbeat cannot perpetually restart copying. Writers continue, but
// the snapshot is released immediately after copying, before standalone
// conversion, integrity validation, fsync, and publication, so those later steps
// do not delay WAL checkpoint truncation. The existing source's journal mode is
// never changed.
//
// destination must be absent, with an existing private parent directory. Only a
// completed, integrity-checked, closed database is published. Callers must still
// collect and validate all referenced files before treating it as a mail backup.
func SnapshotSQLite(ctx context.Context, source, destination string, maxBytes int64) error {
	return snapshotSQLite(ctx, source, destination, maxBytes, nil)
}

// SQLiteURI converts a filesystem path into a SQLite file URI. Keeping this
// conversion in one place preserves its Windows drive, UNC path, and escaping
// handling for every caller.
func SQLiteURI(name, query string) (string, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	name = filepath.ToSlash(abs)
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	u := url.URL{Scheme: "file", Path: name, RawQuery: query}
	return u.String(), nil
}

// sqliteSnapshotTimeout scales with the maximum export size. Each online backup
// step copies 64 pages, so a fixed five-minute deadline rejects legitimate
// multi-gigabyte exports on ordinary disks. Allow 30ms per step for destination
// writes, fsyncs and possible backoff, with five minutes of overhead.
func sqliteSnapshotTimeout(maxBytes, pageSize, pages int64) time.Duration {
	const (
		stepPages     = 64
		stepBudget    = 30 * time.Millisecond
		fixedOverhead = 5 * time.Minute
	)
	if limitPages := maxBytes / pageSize; pages > limitPages {
		pages = limitPages
	}
	steps := (pages + stepPages - 1) / stepPages
	return fixedOverhead + time.Duration(steps)*stepBudget
}

func snapshotSQLite(ctx context.Context, source, destination string, maxBytes int64, afterStep func()) error {
	if maxBytes < 4096 {
		return errors.New("invalid SQLite export size limit")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("SQLite source must be a regular database file")
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		return errors.New("SQLite export destination must be absent")
	}
	// A private directory prevents other local users swapping the destination
	// between the driver's open and the final no-replace publication.
	tmp, err := os.MkdirTemp(filepath.Dir(destination), ".blue-mail-sqlite-*")
	if err != nil {
		return errors.New("cannot create private SQLite export workspace")
	}
	defer os.RemoveAll(tmp) // Only the directory allocated by this call.
	copyPath := filepath.Join(tmp, "snapshot.db")
	f, err := os.OpenFile(copyPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return errors.New("cannot create SQLite export")
	}
	if err := f.Close(); err != nil {
		return err
	}
	srcURI, err := SQLiteURI(source, "mode=ro&_pragma=busy_timeout(100)&_pragma=trusted_schema(OFF)")
	if err != nil {
		return errors.New("cannot resolve SQLite source")
	}
	db, err := sql.Open("sqlite", srcURI)
	if err != nil {
		return errors.New("cannot open live SQLite source")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return errors.New("cannot connect to live SQLite source")
	}
	defer conn.Close()
	var mode string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("cannot inspect SQLite source journal mode: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return errors.New("online SQLite export requires an existing WAL source; no source settings were changed")
	}
	// Pin a read generation BEFORE copying. Without this, a write on another
	// connection (including the lease heartbeat) restarts incremental backup,
	// potentially starving large databases forever under normal mail traffic.
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		return errors.New("cannot begin SQLite read snapshot")
	}
	snapshotPinned := true
	defer func() {
		if snapshotPinned {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	releaseSnapshot := func() error {
		_, err := conn.ExecContext(context.Background(), "ROLLBACK")
		if err == nil {
			snapshotPinned = false
		}
		return err
	}
	var schemas int64
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&schemas); err != nil {
		return errors.New("cannot pin SQLite read snapshot")
	}
	var pages, pageSize int64
	if err := conn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return errors.New("cannot inspect SQLite source size")
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil || pageSize < 512 || pageSize > 65536 || pages > maxBytes/pageSize {
		return errors.New("SQLite export exceeds size limit")
	}
	ctx, cancel := context.WithTimeout(ctx, sqliteSnapshotTimeout(maxBytes, pageSize, pages))
	defer cancel()
	dstURI, err := SQLiteURI(copyPath, "mode=rw")
	if err != nil {
		return errors.New("cannot resolve SQLite export")
	}
	err = conn.Raw(func(raw any) (result error) {
		driver, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite driver does not support online backup")
		}
		copy, err := driver.NewBackup(dstURI)
		if err != nil {
			return errors.New("cannot initialize online SQLite export")
		}
		defer func() {
			if err := copy.Finish(); err != nil && result == nil {
				result = errors.New("cannot finish online SQLite export")
			}
		}()
		const stepPages = 64
		burstStarted := time.Now()
		var burstBytes int64
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			more, err := copy.Step(stepPages)
			if err != nil {
				var se *sqlite.Error
				if !errors.As(err, &se) || (se.Code()&255 != 5 && se.Code()&255 != 6) {
					return errors.New("online SQLite export failed")
				}
				more = true // SQLITE_BUSY / SQLITE_LOCKED: retry, never stop writers.
			}
			if stat, statErr := os.Stat(copyPath); statErr != nil || stat.Size() > maxBytes {
				return errors.New("SQLite export exceeds size limit")
			}
			if afterStep != nil && err == nil {
				afterStep()
			}
			if !more {
				return nil
			}
			if err == nil {
				// Keep cancellation and size checks per step. Successful copies
				// yield after a bounded burst rather than sleeping every 64 pages.
				burstBytes += stepPages * pageSize
				if burstBytes < 4<<20 && time.Since(burstStarted) < 10*time.Millisecond {
					continue
				}
			}
			timer := time.NewTimer(2 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			burstStarted = time.Now()
			burstBytes = 0
		}
	})
	releaseErr := releaseSnapshot()
	if err != nil {
		return err
	}
	if releaseErr != nil {
		return errors.New("cannot release SQLite read snapshot")
	}
	// Convert only the new destination to DELETE mode and close its connection,
	// so consumers receive a standalone file with no required WAL/SHM sidecars.
	check, err := sql.Open("sqlite", dstURI+"&_pragma=trusted_schema(OFF)")
	if err != nil {
		return errors.New("cannot validate SQLite export")
	}
	check.SetMaxOpenConns(1)
	var integrity string
	err = check.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode)
	if err == nil && mode != "delete" {
		err = errors.New("SQLite export is not standalone")
	}
	if err == nil {
		err = check.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity)
	}
	closeErr := check.Close()
	if err != nil || closeErr != nil {
		if err == nil {
			err = closeErr
		}
		return fmt.Errorf("SQLite export failed validation: %w", err)
	}
	if integrity != "ok" {
		return fmt.Errorf("SQLite export failed integrity validation: %s", integrity)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err = os.OpenFile(copyPath, os.O_RDWR, 0)
	if err != nil {
		return errors.New("cannot flush SQLite export")
	}
	stat, statErr := f.Stat()
	err = f.Sync()
	closeErr = f.Close()
	if statErr != nil || stat.Size() > maxBytes || err != nil || closeErr != nil {
		return errors.New("cannot flush SQLite export within size limit")
	}
	if err := os.Link(copyPath, destination); err != nil {
		return errors.New("cannot publish SQLite export without replacement")
	}
	if err := syncSQLiteDirectory(filepath.Dir(destination)); err != nil {
		os.Remove(destination)
		return errors.New("cannot flush SQLite export directory")
	}
	return nil
}
