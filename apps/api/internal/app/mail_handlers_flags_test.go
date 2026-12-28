package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMessageFlagRequestsRejectMalformedBodies(t *testing.T) {
	a, ctx, mb := invariantFixture(t)
	id, _, _ := insertInboxMessage(t, a, ctx, mb, "<flag-body@example.test>", false)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"mark-read", "star"} {
		path := "/api/mail/messages/" + id + "/" + action
		field := "read"
		if action == "star" {
			field = "starred"
		}
		for _, body := range []string{`{"x":true}`, `{"` + field + `":"false"}`, `{"` + field + `":true,"extra":1}`, `{"` + field + `":null}`, "null", "{", "{} {}", fmt.Sprintf(`{%q:false,%q:true}`, field, field)} {
			req, err := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(admin.cookie)
			req.Header.Set("Content-Type", "application/json")
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s %s status=%d", action, body, resp.StatusCode)
			}
		}
	}
	if after, err := a.maildirMessageState(ctx, id); err != nil || after != before {
		t.Fatalf("invalid requests changed state: %+v -> %+v, err=%v", before, after, err)
	}
	for _, action := range []string{"mark-read", "star"} {
		if code := admin.do("POST", "/api/mail/messages/"+id+"/"+action, nil, nil); code != http.StatusOK {
			t.Fatal(code)
		}
	}
	if after, err := a.maildirMessageState(ctx, id); err != nil || !after.IsRead || !after.IsStarred {
		t.Fatalf("default flags: %+v err=%v", after, err)
	}
}

// 调用者持有邮件锁，等待请求完成候选选择，确定性地复现锁等待期间的状态变化。
func waitForMaildirLockWaiters(t *testing.T, a *App, id string, count int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		a.maildirMessageLocksMu.Lock()
		waiting := a.maildirMessageLocks[id].refs - 1
		a.maildirMessageLocksMu.Unlock()
		if waiting >= count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d waiters, want %d", waiting, count)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestConcurrentImplicitStarsToggleTwice(t *testing.T) {
	a, ctx, mb := invariantFixture(t)
	stopTestWorkers(a)
	id, _, _ := insertInboxMessage(t, a, ctx, mb, "<toggle@example.test>", true)
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	user := benchUser(t, a)
	unlock := sync.OnceFunc(a.lockMaildirMessage(id))
	defer unlock()
	done := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/api/mail/messages/"+id+"/star", nil)
		req = withChiParam(req.WithContext(context.WithValue(req.Context(), userContextKey, user)), "id", id)
		go func() { rec := httptest.NewRecorder(); a.handleStar(rec, req); done <- rec }()
	}
	waitForMaildirLockWaiters(t, a, id, 2)
	unlock()
	starred := 0
	for range 2 {
		rec := <-done
		var result struct{ Starred *bool }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Starred == nil {
			t.Fatalf("status=%d response=%s", rec.Code, rec.Body)
		}
		if *result.Starred {
			starred++
		}
	}
	after, err := a.maildirMessageState(ctx, id)
	if err != nil || starred != 1 || after.IsStarred || !after.IsRead || after.IMAPUID != before.IMAPUID || after.IMAPModSeq != before.IMAPModSeq+2 || after.RawPath != before.RawPath {
		t.Fatalf("starred responses=%d before=%+v after=%+v err=%v", starred, before, after, err)
	}
	if _, err := os.Stat(before.RawPath); err != nil {
		t.Fatal(err)
	}
}

func TestMessageMoveRejectsAmbiguousTargets(t *testing.T) {
	a, ctx, mb := invariantFixture(t)
	stopTestWorkers(a)
	id, _, _ := insertInboxMessage(t, a, ctx, mb, "<ambiguous-move@example.test>", false)
	before, err := a.maildirMessageState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	user := benchUser(t, a)
	for _, body := range []string{`{"folder":"Archive","Folder":"Trash"}`, `{"folder":"Archive"} {"folder":"Trash"}`, `{"folder":"Archive","externalAccountId":"one","externalAccountId":"two"}`} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req = withChiParam(req.WithContext(context.WithValue(req.Context(), userContextKey, user)), "id", id)
		rec := httptest.NewRecorder()
		a.handleMove(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %s status=%d", body, rec.Code)
		}
	}
	if after, err := a.maildirMessageState(ctx, id); err != nil || after != before {
		t.Fatalf("before=%+v after=%+v err=%v", before, after, err)
	}
}

func TestSingleMessageFlagsRecheckMailboxAfterLockWait(t *testing.T) {
	a, ctx, mb := invariantFixture(t)
	stopTestWorkers(a)
	user := benchUser(t, a)
	for _, tc := range []struct {
		name, body string
		handler    http.HandlerFunc
	}{
		{"read", `{"read":true}`, a.handleMarkRead},
		{"star", `{"starred":true}`, a.handleStar},
		{"toggle", "", a.handleStar},
		{"detail", "", a.handleMailMessage},
		{"import", "", a.handleMailMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := a.db.Exec("UPDATE mailboxes SET status='active' WHERE id=?", mb); err != nil {
				t.Fatal(err)
			}
			id, _, _ := insertInboxMessage(t, a, ctx, mb, "<"+tc.name+"@example.test>", false)
			before, err := a.maildirMessageState(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			req = withChiParam(req.WithContext(context.WithValue(ctx, userContextKey, user)), "id", id)
			unlock := sync.OnceFunc(a.lockMaildirMessage(id))
			defer unlock()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { rec := httptest.NewRecorder(); tc.handler(rec, req); done <- rec }()
			waitForMaildirLockWaiters(t, a, id, 1)
			if tc.name == "import" {
				insertExternalIMAPPendingTestAccount(t, a, "late_import", user.ID, mb)
				reconcileTestMapping(t, a, "late_import", "INBOX", 1, 1, strings.TrimPrefix(id, "mail_"))
			} else if _, err := a.db.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", mb); err != nil {
				t.Fatal(err)
			}
			unlock()
			rec := <-done
			if rec.Code != http.StatusNotFound {
				t.Errorf("status=%d want 404", rec.Code)
			}
			if after, err := a.maildirMessageState(ctx, id); err != nil || after != before {
				t.Errorf("state changed: %+v -> %+v, err=%v", before, after, err)
			}
			if _, err := os.Stat(before.RawPath); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestSingleMessageFlagsKeepSelectedAccount(t *testing.T) {
	a, first, second, mb := seedMixedThread(t)
	stopTestWorkers(a)
	user := &User{ID: mb.UserID}
	factory := &externalReadSyncFactory{client: &externalReadSyncClient{}}
	a.externalIMAP = factory
	for _, tc := range []struct {
		id      string
		handler http.HandlerFunc
		change  func(*testing.T)
	}{
		{"mail_local", a.handleStar, func(t *testing.T) { reconcileTestMapping(t, a, first, "INBOX", 1, 10, "local") }},
		{"mail_one", a.handleMarkRead, func(t *testing.T) { reconcileTestMapping(t, a, second, "INBOX", 1, 11, "one") }},
		{"mail_two", a.handleStar, func(t *testing.T) {
			if _, err := a.db.Exec("UPDATE external_imap_messages SET account_id=?,uid=13 WHERE local_message_id='mail_two'", first); err != nil {
				t.Fatal(err)
			}
		}},
		{"mail_three", a.handleMarkRead, func(t *testing.T) {
			if _, err := a.db.Exec("DELETE FROM external_imap_messages WHERE local_message_id='mail_three'"); err != nil {
				t.Fatal(err)
			}
		}},
		{"mail_joint", a.handleStar, nil},
	} {
		t.Run(tc.id, func(t *testing.T) {
			before, err := a.maildirMessageState(t.Context(), tc.id)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req = withChiParam(req.WithContext(context.WithValue(req.Context(), userContextKey, user)), "id", tc.id)
			want := http.StatusConflict
			rec := httptest.NewRecorder()
			if tc.change != nil {
				want = http.StatusNotFound
				unlock := sync.OnceFunc(a.lockMaildirMessage(tc.id))
				defer unlock()
				done := make(chan struct{})
				go func() { defer close(done); tc.handler(rec, req) }()
				waitForMaildirLockWaiters(t, a, tc.id, 1)
				tc.change(t)
				unlock()
				<-done
			} else {
				tc.handler(rec, req)
			}
			if rec.Code != want {
				t.Errorf("status=%d want %d: %s", rec.Code, want, rec.Body)
			}
			if after, err := a.maildirMessageState(t.Context(), tc.id); err != nil || after != before {
				t.Errorf("state changed: %+v -> %+v err=%v", before, after, err)
			}
		})
	}
	if factory.opens != 0 {
		t.Errorf("unexpected remote connections: %d", factory.opens)
	}
}
