package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

type notificationRetentionRecheckConnector struct {
	*deliverySQLCounter
	table, update string
	args          []driver.NamedValue
	changed       bool
}

func (c *notificationRetentionRecheckConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.deliverySQLCounter.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &notificationRetentionRecheckConn{Conn: conn, connector: c}, nil
}

type notificationRetentionRecheckConn struct {
	driver.Conn
	connector *notificationRetentionRecheckConnector
}

func (c *notificationRetentionRecheckConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *notificationRetentionRecheckConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	inner := c.Conn.(driver.ExecerContext)
	hook := c.connector
	if !hook.changed && strings.HasPrefix(query, "DELETE FROM "+hook.table+" ") {
		// Apply the other writer's committed change after candidate rows close.
		if _, err := inner.ExecContext(ctx, hook.update, hook.args); err != nil {
			return nil, err
		}
		hook.changed = true
	}
	return inner.ExecContext(ctx, query, args)
}

func TestNotificationRetentionRechecksChangedRows(t *testing.T) {
	for i, tc := range outboxRetentionCases {
		for _, change := range []struct{ name, set string }{
			{"updated", "updated_at=?"},
			{"retryable", "attempt_count=0,delivered_at=NULL"},
		} {
			t.Run(tc.name+"/"+change.name, func(t *testing.T) {
				a := newTestApp(t)
				stopTestWorkers(a)
				now := a.now()
				old := queueTimestamp(now.Add(-31 * 24 * time.Hour))
				insertNotificationRetentionRow(t, a, tc, "changed", old, tc.maxAttempts, old)
				insertNotificationRetentionRow(t, a, tc, "unchanged", old, 1, old)
				original := a.db
				hook := &notificationRetentionRecheckConnector{
					deliverySQLCounter: &deliverySQLCounter{driver: original.Driver(), dsn: sqliteDSN(a.config().DBPath)},
					table:              tc.table,
					update:             "UPDATE " + tc.table + " SET " + change.set + " WHERE id='changed'",
				}
				if change.name == "updated" {
					hook.args = []driver.NamedValue{{Ordinal: 1, Value: queueTimestamp(now)}}
				}
				a.db = sql.OpenDB(hook)
				a.db.SetMaxOpenConns(1)
				t.Cleanup(func() {
					_ = a.db.Close()
					a.db = original
				})
				deleted, err := a.cleanupNotificationOutbox(t.Context(), notificationRetentionTargets(a.config().DBDriver, now)[i])
				if err != nil || deleted != 1 || !hook.changed {
					t.Fatalf("deleted=%d changed=%v err=%v, want only the unchanged row deleted", deleted, hook.changed, err)
				}
				var id string
				if err := a.db.QueryRow("SELECT id FROM " + tc.table).Scan(&id); err != nil || id != "changed" {
					t.Fatalf("remaining row=%q, want changed, err=%v", id, err)
				}
			})
		}
	}
}
