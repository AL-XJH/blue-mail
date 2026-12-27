package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
)

// Count actual calls at the SQLite driver boundary, including statements inside
// transactions. Keep the production schema, DSN and single-connection limit.
type adminSQLCounts struct {
	reads, writes int
}

type adminCountingConnector struct {
	driver driver.Driver
	dsn    string
	counts *adminSQLCounts
}

func (c adminCountingConnector) Driver() driver.Driver { return c.driver }

func (c adminCountingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &adminCountingConn{conn, c.counts}, nil
}

type adminCountingConn struct {
	driver.Conn
	counts *adminSQLCounts
}

func (c *adminCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.counts.reads++
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *adminCountingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.counts.writes++
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func countedAdminApp(tb testing.TB) (*App, *adminSQLCounts) {
	tb.Helper()
	a := benchNewApp(tb)
	stopTestWorkers(a)
	counts := &adminSQLCounts{}
	connector := adminCountingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), counts}
	if err := a.db.Close(); err != nil {
		tb.Fatal(err)
	}
	a.db = sql.OpenDB(connector)
	a.db.SetMaxOpenConns(1)
	return a, counts
}
