package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func lane9SeedDirectory(t *testing.T, owners, size int) (*App, *User) {
	t.Helper()
	a := benchNewApp(t)
	stopTestWorkers(a)
	owner := benchUser(t, a)

	// All owners share addresses and search terms. With only two owners
	// SQLite can reasonably prefer a table scan after ANALYZE.
	for i := range owners {
		id, prefix := owner.ID, "own"
		if i > 0 {
			id = fmt.Sprintf("background-%d", i)
			prefix = id + "-"
			if _, err := a.db.ExecContext(t.Context(), `INSERT INTO users
				(id,email,display_name,role,password_hash,disabled,created_at,updated_at)
				VALUES(?,?,?,'user','',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
				id, id+"@example.test", id); err != nil {
				t.Fatal(err)
			}
		}
		// Insert in reverse order. Alternating case makes a raw name sort
		// differ from the required case-insensitive directory order.
		_, err := a.db.ExecContext(t.Context(), `WITH RECURSIVE seq(i) AS (
			VALUES(?) UNION ALL SELECT i-1 FROM seq WHERE i>1
		)
		INSERT INTO contacts(id,user_id,name,email,note,created_at,updated_at)
		SELECT ? || i, ?, CASE WHEN i%2=0 THEN 'Desk' ELSE 'desk' END,
			printf('desk%04d@example.test', i),
			CASE WHEN i%64=0 THEN '值班 20%!_' ELSE '值班 200' END,
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM seq`, size, prefix, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.ExecContext(t.Context(), "ANALYZE"); err != nil {
		t.Fatal(err)
	}

	return a, owner
}

func TestLane9ContactDirectoryReadBudget(t *testing.T) {
	for _, owners := range []int{2, 12} {
		t.Run(fmt.Sprintf("%d-owners", owners), func(t *testing.T) {
			const size = 2048
			a, owner := lane9SeedDirectory(t, owners, size)
			trace, db := lane9TraceReads(t, a)
			for _, tc := range []struct {
				name, query                string
				count, step, status, reads int
			}{
				{"directory", "", size, 1, http.StatusOK, 1},
				{"literal-note", "20%!_", size / 64, 64, http.StatusOK, 1},
				{"no-match", "unassigned", 0, 1, http.StatusOK, 1},
				{"too-long", strings.Repeat("班", 201), 0, 0, http.StatusBadRequest, 0},
			} {
				t.Run(tc.name, func(t *testing.T) {
					path := "/api/me/contacts"
					if tc.query != "" {
						path += "?q=" + url.QueryEscape(tc.query)
					}
					req := benchHandlerReq(t, owner, path)
					rec := httptest.NewRecorder()
					trace.reads = nil
					start := time.Now()
					a.handleListContacts(rec, req)
					elapsed := time.Since(start)
					t.Logf("HTTP %d reads=%d elapsed=%v bytes=%d", rec.Code, len(trace.reads), elapsed, rec.Body.Len())
					if rec.Code != tc.status || len(trace.reads) != tc.reads {
						t.Fatalf("want HTTP %d and %d reads, got %d and %d", tc.status, tc.reads, rec.Code, len(trace.reads))
					}
					if tc.status != http.StatusOK {
						return
					}
					var out struct{ Items []Contact }
					if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
						t.Fatal(err)
					}
					if out.Items == nil || len(out.Items) != tc.count {
						t.Fatalf("want array of %d contacts, got %d (nil=%t)", tc.count, len(out.Items), out.Items == nil)
					}
					for i, item := range out.Items {
						n := (i + 1) * tc.step
						if item.ID != fmt.Sprintf("own%d", n) || item.Email != fmt.Sprintf("desk%04d@example.test", n) {
							t.Fatalf("wrong owner or order at row %d: id=%s", i, item.ID)
						}
					}
					// Explain the actual statement outside the request timer. Accept any
					// index with a user equality seek, including a future ordering index.
					plan := trace.reads[0].plan(t, db)
					t.Log(plan)
					if owners > 2 && (!strings.Contains(plan, "SEARCH contacts") || !strings.Contains(plan, "(user_id=?")) {
						t.Fatalf("directory must seek by owner: %s", plan)
					}
				})
			}
		})
	}
}
