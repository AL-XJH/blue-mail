package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type maildirDirectoryFaultConnector struct {
	inner            driver.Driver
	dsn              string
	beforeKnownFiles func()
}

func (c *maildirDirectoryFaultConnector) Driver() driver.Driver { return c.inner }
func (c *maildirDirectoryFaultConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.inner.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &maildirDirectoryFaultConn{conn, c}, nil
}

type maildirDirectoryFaultConn struct {
	driver.Conn
	connector *maildirDirectoryFaultConnector
}

func (c *maildirDirectoryFaultConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM messages WHERE raw_path<>'' AND folder_id IN") && c.connector.beforeKnownFiles != nil {
		fn := c.connector.beforeKnownFiles
		c.connector.beforeKnownFiles = nil
		fn()
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *maildirDirectoryFaultConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func TestMaildirUnreadableDirectoryReportsFailureAndContinues(t *testing.T) {
	for _, phase := range []string{"stat", "read directory"} {
		t.Run(phase, func(t *testing.T) {
			a, mb, dir := prepareIncrementalMaildirTest(t)
			stopTestWorkers(a)
			old := writeIncrementalMaildirMessage(t, dir, "old", "<unreadable-old@example.test>")
			if counts, err := a.syncMaildirOnceDetailed(t.Context()); err != nil || counts.Imported != 1 {
				t.Fatalf("initial scan %+v err=%v", counts, err)
			}
			saved := dir + "-saved"
			replaceDirectory := func() {
				if err := os.Rename(dir, saved); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dir, []byte("temporarily not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "stat" {
				replaceDirectory()
			} else {
				original := a.db
				connector := &maildirDirectoryFaultConnector{original.Driver(), sqliteDSN(a.config().DBPath), replaceDirectory}
				a.db = sql.OpenDB(connector)
				a.db.SetMaxOpenConns(1)
				t.Cleanup(func() { a.db.Close(); a.db = original })
			}
			cur := filepath.Join(filepath.Dir(dir), "cur")
			if err := os.MkdirAll(cur, 0o700); err != nil {
				t.Fatal(err)
			}
			writeIncrementalMaildirMessage(t, cur, "healthy", "<unreadable-healthy@example.test>")
			events, unsubscribe := a.subscribeSyncEvents(mb.UserID)
			defer unsubscribe()
			a.maildirRuns = 0
			counts, err := a.syncMaildirOnceTracked(t.Context(), time.Second)
			if err == nil || !strings.Contains(err.Error(), dir) {
				t.Errorf("err=%v, want directory read failure", err)
			}
			if counts.Imported != 1 || counts.Cleaned != 0 || counts.FileErrors != 0 || counts.DirectoriesScanned != counts.DirectoriesChecked-1 {
				t.Errorf("incomplete scan counts=%+v", counts)
			}
			health := a.maildirHealth.snapshot(*a.config())
			if health.LastRun.Status != "error" || !strings.Contains(health.LastError, dir) {
				t.Errorf("scan reported success: %+v", health)
			}
			var existing int
			if err := a.db.QueryRow("SELECT COUNT(*) FROM messages WHERE raw_path=?", old).Scan(&existing); err != nil || existing != 1 {
				t.Fatalf("unreadable source row was removed: count=%d err=%v", existing, err)
			}
			select {
			case <-events:
			default:
				t.Error("successful import did not publish its event")
			}
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(saved, dir); err != nil {
				t.Fatal(err)
			}
			if _, err := a.syncMaildirOnceTracked(t.Context(), time.Second); err != nil {
				t.Fatalf("directory did not recover: %v", err)
			}
			if health := a.maildirHealth.snapshot(*a.config()); health.LastRun.Status != "success" || health.LastError != "" {
				t.Fatalf("health did not recover: %+v", health)
			}
		})
	}
}
