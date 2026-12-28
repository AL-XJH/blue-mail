package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHealthEndpointsReadyAndCompatible(t *testing.T) {
	a := newTestApp(t)
	router := a.Router()

	for _, path := range []string{"/livez", "/readyz", "/healthz"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, res.Code, res.Body.String())
		}
		if cache := res.Header().Get("Cache-Control"); cache != "no-store" {
			t.Fatalf("%s cache policy=%q", path, cache)
		}
		var payload healthCheckResponse
		if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode %s response: %v", path, err)
		}
		if !payload.OK {
			t.Fatalf("%s unexpectedly unhealthy: %+v", path, payload)
		}
		if path != "/livez" {
			for name, status := range payload.Checks {
				if status != "ready" {
					t.Fatalf("%s check %s=%s", path, name, status)
				}
			}
		}
	}
}

func TestReadinessReportsSchemaAndWorkerFailures(t *testing.T) {
	a := newTestApp(t)
	router := a.Router()

	a.health.schemaInitialized.Store(false)
	assertHealthCheckUnavailable(t, router, "/readyz", "schema")
	a.health.schemaInitialized.Store(true)
	if _, err := a.db.Exec(`DROP TABLE telegram_notification_outbox`); err != nil {
		t.Fatal(err)
	}
	assertHealthCheckUnavailable(t, router, "/readyz", "schema")

	stopTestWorkers(a)
	assertHealthCheckUnavailable(t, router, "/readyz", "workers")

	res := httptest.NewRecorder()
	router.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("liveness must not depend on workers: status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestReadinessReportsDatabaseFailureWithoutDetails(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	if err := a.db.Close(); err != nil {
		t.Fatal(err)
	}

	res := httptest.NewRecorder()
	a.Router().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	var payload healthCheckResponse
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Checks["database"] != "unavailable" {
		t.Fatalf("unexpected database check: %+v", payload.Checks)
	}
	if strings.Contains(strings.ToLower(res.Body.String()), "database is closed") {
		t.Fatalf("readiness response leaked database error: %s", res.Body.String())
	}
}

func TestReadinessReportsStorageFailureWithoutLeakingPath(t *testing.T) {
	a := newTestApp(t)
	secretPath := filepath.Join(t.TempDir(), "sensitive-storage-name", "missing")
	a.updateConfig(func(cfg *Config) { cfg.DataDir = secretPath })

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	res := httptest.NewRecorder()
	a.Router().ServeHTTP(res, req)
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	if strings.Contains(res.Body.String(), secretPath) || strings.Contains(res.Body.String(), "sensitive-storage-name") {
		t.Fatalf("readiness response leaked storage path: %s", res.Body.String())
	}
	var payload healthCheckResponse
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Checks["storage"] != "unavailable" {
		t.Fatalf("unexpected storage check: %+v", payload.Checks)
	}
}

func TestReadinessChecksStorageWhileDatabasePoolIsBusy(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	// Hold the only connection through the request deadline to make both
	// database checks fail without disrupting the real storage probes.
	conn, err := a.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	res := httptest.NewRecorder()
	a.Router().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/readyz", nil).WithContext(ctx))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	var payload healthCheckResponse
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Checks["database"] != "unavailable" || payload.Checks["schema"] != "unavailable" || payload.Checks["storage"] != "ready" {
		t.Fatalf("unexpected readiness checks: %+v", payload.Checks)
	}
}

func assertHealthCheckUnavailable(t *testing.T, handler http.Handler, path, check string) {
	t.Helper()
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("%s status=%d body=%s", path, res.Code, res.Body.String())
	}
	var payload healthCheckResponse
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.OK || payload.Status != "not_ready" || payload.Checks[check] != "unavailable" {
		t.Fatalf("unexpected health response: %+v", payload)
	}
}

func TestReadinessSchemaSingleQueryDetectsIncompleteAuthMigration(t *testing.T) {
	a, counts := countedAdminApp(t)
	if err := a.checkSchemaReady(t.Context()); err != nil || counts.reads != 1 || counts.writes != 0 {
		t.Fatalf("schema probe reads=%d writes=%d err=%v", counts.reads, counts.writes, err)
	}
	for _, col := range []struct{ table, column string }{
		{"users", "two_factor_last_counter"}, {"sessions", "expires_at"}, {"api_tokens", "scopes_json"}, {"login_challenges", "attempts"}, {"login_rate_limits", "subject_hash"},
		{"users", "mailbox_quota_bonus"}, {"users", "mailboxes_created_total"}, {"mailboxes", "user_id"},
		{"permission_groups", "limits_json"}, {"permission_groups", "permissions_json"}, {"user_permission_groups", "group_id"},
		{"api_tokens", "last_used_at"}, {"login_rate_limits", "blocked_until"},
		{"send_queue", "lease_token"}, {"send_queue", "lease_until"}, {"local_delivery_jobs", "lease_token"},
		{"local_delivery_jobs", "next_attempt_at"}, {"scheduled_sends", "send_at"},
		{"telegram_notification_outbox", "lease_until"}, {"status_webhook_outbox", "lease_owner"},
	} {
		t.Run(col.table+"/"+col.column, func(t *testing.T) {
			rename := func(from, to string) {
				t.Helper()
				if _, err := a.db.Exec("ALTER TABLE " + col.table + " RENAME COLUMN " + from + " TO " + to); err != nil {
					t.Fatal(err)
				}
			}
			rename(col.column, "previous_column")
			res := httptest.NewRecorder()
			a.Router().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			var body healthCheckResponse
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != 503 || body.Checks["schema"] != "unavailable" || body.Checks["database"] != "ready" || strings.Contains(res.Body.String(), col.column) {
				t.Fatalf("readiness %d %s", res.Code, res.Body.String())
			}
			rename("previous_column", col.column)
			if err := a.checkSchemaReady(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
