package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// Keep the real SQLite query path and count driver Pings separately. A Ping
// doesn't go through QueryContext, including on the remote database drivers.
type readinessConnector struct {
	adminCountingConnector
	pings *int
}

func (c readinessConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.adminCountingConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &readinessConn{conn.(*adminCountingConn), c.pings}, nil
}

type readinessConn struct {
	*adminCountingConn
	pings *int
}

func (c *readinessConn) Ping(ctx context.Context) error {
	(*c.pings)++
	return c.Conn.(driver.Pinger).Ping(ctx)
}

func TestReadinessDatabaseRoundTrips(t *testing.T) {
	source := benchNewApp(t)
	a := cloneTestApp(source)
	a.health = source.health
	var pings int
	var counts adminSQLCounts
	a.db = sql.OpenDB(readinessConnector{adminCountingConnector{source.db.Driver(), sqliteDSN(a.config().DBPath), &counts}, &pings})
	defer a.db.Close()
	a.db.SetMaxOpenConns(1)
	probe := func(status, reads, pingCount int) {
		t.Helper()
		pings, counts = 0, adminSQLCounts{}
		w := httptest.NewRecorder()
		a.handleReadiness(w, httptest.NewRequest("GET", "/readyz", nil))
		if w.Code != status || counts.reads != reads || counts.writes != 0 || pings != pingCount {
			t.Errorf("status=%d SQL=%+v pings=%d", w.Code, counts, pings)
		}
	}
	probe(200, 1, 0)
	a.health.schemaInitialized.Store(false)
	probe(503, 0, 1)
	a.health.schemaInitialized.Store(true)
	if _, err := a.db.Exec("CREATE TEMP TABLE login_challenges(id TEXT)"); err != nil {
		t.Fatal(err)
	}
	probe(503, 1, 1)
}

func BenchmarkNativeReadiness(b *testing.B) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		b.Run(driver, func(b *testing.B) {
			cfg := Config{DBDriver: driver, DBDSN: os.Getenv("BLUE_MAIL_TEST_SNAPSHOT_" + strings.ToUpper(driver) + "_DSN")}
			if cfg.DBDSN == "" {
				b.Skip("isolated source not configured")
			}
			source := benchNewApp(b)
			a := cloneTestApp(source)
			a.health = source.health
			db, err := openDatabase(b.Context(), cfg)
			if err != nil {
				b.Fatal("cannot open isolated source")
			}
			defer db.Close()
			a.db = db
			req := httptest.NewRequest("GET", "/readyz", nil)
			for b.Loop() {
				w := httptest.NewRecorder()
				a.handleReadiness(w, req)
				if w.Code != 200 {
					b.Fatal(w.Body.String())
				}
			}
		})
	}
}
