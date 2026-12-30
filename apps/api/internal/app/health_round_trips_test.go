package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

type healthCountingConnector struct {
	adminCountingConnector
	pings *int
}

func (c healthCountingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.adminCountingConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &healthCountingConn{conn.(*adminCountingConn), c.pings}, nil
}

type healthCountingConn struct {
	*adminCountingConn
	pings *int
}

func (c *healthCountingConn) Ping(ctx context.Context) error {
	(*c.pings)++
	return c.Conn.(driver.Pinger).Ping(ctx)
}

func newHealthCountingApp(tb testing.TB) (*App, *adminSQLCounts, *int) {
	tb.Helper()
	a := benchNewApp(tb)
	stopTestWorkers(a)
	counts, pings := new(adminSQLCounts), new(int)
	connector := healthCountingConnector{
		adminCountingConnector: adminCountingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), counts},
		pings:                  pings,
	}
	if err := a.db.Close(); err != nil {
		tb.Fatal(err)
	}
	a.db = sql.OpenDB(connector)
	a.db.SetMaxOpenConns(1)
	// Keep the HTTP handler's worker check stable without background SQL.
	a.health.workersExpected.Store(1)
	a.health.workersRunning.Store(1)
	return a, counts, pings
}

func TestReadinessDatabaseProbes(t *testing.T) {
	a, counts, pings := newHealthCountingApp(t)
	probe := func(status int, database, schema string, reads, pingCount int) {
		t.Helper()
		*counts, *pings = adminSQLCounts{}, 0
		w := httptest.NewRecorder()
		a.handleReadiness(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		var payload healthCheckResponse
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if w.Code != status || payload.Checks["database"] != database || payload.Checks["schema"] != schema ||
			counts.reads != reads || counts.writes != 0 || *pings != pingCount {
			t.Errorf("HTTP %d, checks=%v, queries=%+v, pings=%d", w.Code, payload.Checks, *counts, *pings)
		}
	}
	probe(http.StatusOK, "ready", "ready", 1, 0)
	a.health.schemaInitialized.Store(false)
	probe(http.StatusServiceUnavailable, "ready", "unavailable", 0, 1)
	a.health.schemaInitialized.Store(true)
	if _, err := a.db.Exec("ALTER TABLE login_challenges RENAME COLUMN attempts TO past_attempts"); err != nil {
		t.Fatal(err)
	}
	probe(http.StatusServiceUnavailable, "ready", "unavailable", 1, 1)
	if err := a.db.Close(); err != nil {
		t.Fatal(err)
	}
	probe(http.StatusServiceUnavailable, "unavailable", "unavailable", 0, 0)
}

func BenchmarkHealthyReadinessDatabaseProbes(b *testing.B) {
	a, counts, pings := newHealthCountingApp(b)
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	for b.Loop() {
		w := httptest.NewRecorder()
		a.handleReadiness(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("readiness status %d", w.Code)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "queries/op")
	b.ReportMetric(float64(*pings)/float64(b.N), "pings/op")
}
