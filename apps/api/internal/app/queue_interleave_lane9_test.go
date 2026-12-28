package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
)

// 在首条写语句执行前，让独立的队列 worker 完整处理一次投递。
// ErrSkip 交还 database/sql 走正常的 Prepare + Exec，不解析或改写 SQL。
type lane9BeforeWrite struct {
	base driver.Driver
	dsn  string
	run  func()
}

func (c lane9BeforeWrite) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.base.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return lane9WriteConn{conn, c.run}, nil
}

func (c lane9BeforeWrite) Driver() driver.Driver { return c.base }

type lane9WriteConn struct {
	driver.Conn
	run func()
}

func (c lane9WriteConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.run()
	return nil, driver.ErrSkip
}

func TestLane9ManualRetryRacesSMTPCompletion(t *testing.T) {
	for _, tc := range []struct {
		name  string
		open  bool
		final int
	}{
		{"webmail-delivered", false, 250},
		{"open-delivered", true, 250},
		{"open-reply-lost", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			smtp := startQueueFakeSMTP(t)
			a, id := queueFixture(t, smtp)
			user, _ := defaultAdminUserAndMailbox(t, a)
			smtp.setFinal(451)
			a.processSendQueueItem(t.Context(), id)
			if status, n, _, _ := queueRow(t, a, id); status != "failed" || n != 1 {
				t.Fatalf("initial status=%s attempts=%d", status, n)
			}
			if _, err := a.db.Exec("UPDATE send_queue SET next_attempt_at='' WHERE id=?", id); err != nil {
				t.Fatal(err)
			}
			smtp.setFinal(tc.final)
			handler := cloneTestApp(a)
			handler.db = sql.OpenDB(lane9BeforeWrite{
				base: a.db.Driver(), dsn: sqliteDSN(a.config().DBPath),
				run: sync.OnceFunc(func() { a.processSendQueueItem(t.Context(), id) }),
			})
			t.Cleanup(func() { handler.db.Close() })
			router := chi.NewRouter()
			retry := handler.handleRetrySendQueue
			if tc.open {
				retry = handler.handleOpenAPIRetrySend
			}
			router.Post("/queue/{id}/retry", retry)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, adminMutationRequest(user, "/queue/"+id+"/retry", ""))
			status, n, reason, _ := queueRow(t, a, id)
			attempts, accepted := smtp.snapshot()
			if len(attempts) != 2 || attempts[0].Final != 451 || attempts[1].Final != tc.final {
				t.Fatalf("worker attempts=%v", attempts)
			}
			if rec.Code != http.StatusConflict || n != 2 {
				t.Fatalf("stale retry status=%d queue=%s attempts=%d error=%q", rec.Code, status, n, reason)
			}
			if tc.final == 250 {
				if status != "delivered" || accepted != 1 {
					t.Fatalf("status=%s accepted=%d", status, accepted)
				}
			} else if status != "failed" || !attempts[1].Closed || !sendQueueFailureOutcomeUnknown(reason) {
				t.Fatalf("lost outcome: status=%s error=%q", status, reason)
			}
			if err := a.processDueSendQueue(t.Context()); err != nil {
				t.Fatal(err)
			}
			if later, _ := smtp.snapshot(); len(later) != 2 {
				t.Fatal("manual retry caused a third SMTP attempt")
			}
		})
	}
}
