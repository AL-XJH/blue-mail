package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestExternalSchemaMySQLAlreadyAppliedUsesErrorNumbers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		number uint16
		text   string
		want   bool
	}{
		{"existing table", 1050, "数据表已经存在", true},
		{"existing column", 1060, "字段名重复", true},
		{"existing index", 1061, "索引名重复", true},
		{"duplicate data", 1062, "数据行重复", false},
		{"syntax failure", 1064, "语句格式有误", false},
		{"missing table", 1146, "数据表不存在", false},
		{"connection failure", 2006, "连接已结束", false},
		{"number takes precedence over text", 1064, "syntax failure near 'duplicate key name'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := &mysql.MySQLError{Number: tc.number, Message: tc.text}
			for _, err := range []error{original, fmt.Errorf("apply schema statement: %w", original)} {
				if got := externalSchemaStatementAlreadyApplied(databaseDriverMySQL, err); got != tc.want {
					t.Errorf("number=%d alreadyApplied=%t want=%t", tc.number, got, tc.want)
				}
				for _, other := range []string{databaseDriverPostgres, databaseDriverSQLite, ""} {
					if externalSchemaStatementAlreadyApplied(other, err) {
						t.Errorf("MySQL error accepted for driver %q", other)
					}
				}
			}
		})
	}
}

func TestExternalSchemaMySQLAlreadyAppliedKeepsPlainErrorCompatibility(t *testing.T) {
	for _, text := range []string{"Duplicate column name 'example'", "Duplicate key name 'example'", "Table 'example' already exists"} {
		if !externalSchemaStatementAlreadyApplied(databaseDriverMySQL, errors.New(text)) {
			t.Errorf("plain driver error no longer recognized: %s", text)
		}
	}
	for _, err := range []error{nil, errors.New("schema execution failed")} {
		if externalSchemaStatementAlreadyApplied(databaseDriverMySQL, err) {
			t.Errorf("unrelated error treated as applied: %v", err)
		}
	}
}

type mysqlSchemaReplayErrorConnector struct {
	adminCountingConnector
	err  error
	hits int
}

func (c *mysqlSchemaReplayErrorConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.adminCountingConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &mysqlSchemaReplayErrorConn{Conn: conn, connector: c}, nil
}

type mysqlSchemaReplayErrorConn struct {
	driver.Conn
	connector *mysqlSchemaReplayErrorConnector
}

func (c *mysqlSchemaReplayErrorConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *mysqlSchemaReplayErrorConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.HasPrefix(query, "CREATE INDEX idx_external_imap_sync_runs_started ") {
		c.connector.hits++
		return nil, c.connector.err
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func TestExternalSchemaMySQLV14ResumesWithLocalizedIndexError(t *testing.T) {
	a := benchNewApp(t)
	stopTestWorkers(a)
	if _, err := a.db.Exec(`CREATE INDEX IF NOT EXISTS idx_external_imap_sync_runs_started ON external_imap_sync_runs(started_at)`); err != nil {
		t.Fatal(err)
	}
	connector := &mysqlSchemaReplayErrorConnector{
		adminCountingConnector: adminCountingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), &adminSQLCounts{}},
		err:                    &mysql.MySQLError{Number: 1061, Message: "索引名重复"},
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), `CREATE TEMP TABLE schema_migrations(version INTEGER PRIMARY KEY,name TEXT NOT NULL,applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
		WITH RECURSIVE versions(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM versions WHERE n<13)
		INSERT INTO schema_migrations(version,name) SELECT n,'previous' FROM versions`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateExternalSchemaV14(t.Context(), conn, databaseDriverMySQL); err != nil {
			t.Fatal(err)
		}
		var count, version int
		if err := conn.QueryRowContext(t.Context(), `SELECT COUNT(*),MAX(version) FROM schema_migrations`).Scan(&count, &version); err != nil || count != 14 || version != 14 {
			t.Fatalf("migration history count=%d version=%d err=%v", count, version, err)
		}
	}
	if connector.hits != 1 {
		t.Errorf("index creation attempts=%d want=1", connector.hits)
	}
}
