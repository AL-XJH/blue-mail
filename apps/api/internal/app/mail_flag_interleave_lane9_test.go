package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func TestLane9OverlappingFlagsSurviveMaildirSync(t *testing.T) {
	a, ctx, mb := invariantFixture(t)
	stopTestWorkers(a)
	server, client := testServerClient(t, a)
	first, _, folder := insertInboxMessage(t, a, ctx, mb, "<first@example.test>", false)
	retry, _, _ := insertInboxMessage(t, a, ctx, mb, "<retry@example.test>", false)
	inbox := func() MailFolder {
		t.Helper()
		var page struct{ Items []MailFolder }
		if code := client.do("GET", "/api/mail/folders?mailboxId="+mb, nil, &page); code != http.StatusOK {
			t.Fatal(code)
		}
		for _, f := range page.Items {
			if f.ID == folder {
				return f
			}
		}
		t.Fatal("inbox missing")
		return MailFolder{}
	}
	state := func(id string) maildirMessageState {
		t.Helper()
		s, err := a.maildirMessageState(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// 先回填测试库预置的无文件邮件，使后续版本变化只来自被测请求。
	if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
		t.Fatal(err)
	}
	before := inbox()
	original := map[string]maildirMessageState{first: state(first), retry: state(retry)}
	// 只跳过第二封的星标落库。文件已改名，回滚不能丢失另一个请求写入的已读标志。
	if _, err := a.db.Exec(`CREATE TRIGGER skip_one_star BEFORE UPDATE OF is_starred ON messages
 WHEN OLD.message_id='<retry@example.test>' AND NEW.is_starred=1 BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	// 两个批次反向选取相同的邮件，详情页也在等同一把锁。三者都完成选取后才放行。
	gate := min(first, retry)
	unlock := sync.OnceFunc(a.lockMaildirMessage(gate))
	defer unlock()
	send := func(method, path string, body any) <-chan *httptest.ResponseRecorder {
		t.Helper()
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(data))
		req.AddCookie(client.cookie)
		req.Header.Set("Content-Type", "application/json")
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { w := httptest.NewRecorder(); server.Config.Handler.ServeHTTP(w, req); done <- w }()
		return done
	}
	const bulk = "/api/mail/messages/bulk"
	read := send("POST", bulk, map[string]any{"action": "read", "ids": []string{retry, first}})
	star := send("POST", bulk, map[string]any{"action": "star", "ids": []string{first, retry}})
	open := send("GET", "/api/mail/messages/"+gate, nil)
	waitForMaildirLockWaiters(t, a, gate, 3)
	unlock()
	type result struct {
		OK              bool
		Updated         int
		Failed, Missing []string
		FailureDetails  []bulkFailureDetail
	}
	var reads, stars result
	var detail MailMessage
	decode := func(w *httptest.ResponseRecorder, dst any) {
		t.Helper()
		if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil || w.Code != http.StatusOK {
			t.Fatalf("status=%d err=%v", w.Code, err)
		}
	}
	decode(<-read, &reads)
	decode(<-star, &stars)
	decode(<-open, &detail)
	if !reads.OK || reads.Updated != 2 || len(reads.Failed)+len(reads.Missing) != 0 || detail.ID != gate || !detail.IsRead {
		t.Fatalf("bulk read=%+v detail read=%t", reads, detail.IsRead)
	}
	if stars.OK || stars.Updated != 1 || len(stars.Missing) != 0 || !slices.Equal(stars.Failed, []string{retry}) || len(stars.FailureDetails) != 1 || stars.FailureDetails[0].ID != retry || stars.FailureDetails[0].Code != "local_update_failed" {
		t.Fatalf("bulk star=%+v", stars)
	}
	check := func(retried bool, delta int64) {
		t.Helper()
		aState, bState := state(first), state(retry)
		if _, err := a.syncMaildirOnceDetailed(ctx); err != nil {
			t.Fatal(err)
		}
		if state(first) != aState || state(retry) != bState {
			t.Fatal("sync changed committed flags, version or path")
		}
		after := inbox()
		if after.UnreadCount != before.UnreadCount-2 || after.TotalCount != before.TotalCount || after.UIDNext != before.UIDNext || after.HighestModSeq != before.HighestModSeq+delta || aState.IMAPModSeq == bState.IMAPModSeq {
			t.Fatalf("inbox before=%+v after=%+v seq=%d,%d", before, after, aState.IMAPModSeq, bState.IMAPModSeq)
		}
		for id, old := range original {
			s := state(id)
			wantStar := id == first || retried
			_, _, flags, _ := splitMaildirName(filepath.Base(s.RawPath))
			wantFlags := "S"
			if wantStar {
				wantFlags = "FS"
			}
			if !s.IsRead || s.IsStarred != wantStar || flags != wantFlags || s.IMAPUID != old.IMAPUID || s.IMAPModSeq <= before.HighestModSeq || s.IMAPModSeq > after.HighestModSeq {
				t.Fatalf("%s read=%t star=%t flags=%q uid=%d seq=%d", id, s.IsRead, s.IsStarred, flags, s.IMAPUID, s.IMAPModSeq)
			}
			if _, err := os.Stat(s.RawPath); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(old.RawPath); !os.IsNotExist(err) {
				t.Fatalf("original path still present: %v", err)
			}
		}
	}
	check(false, 3)
	if _, err := a.db.Exec("DROP TRIGGER skip_one_star"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if code := client.do("POST", "/api/mail/messages/"+retry+"/star", map[string]bool{"starred": true}, nil); code != http.StatusOK {
			t.Fatal(code)
		}
	}
	check(true, 4)
}
