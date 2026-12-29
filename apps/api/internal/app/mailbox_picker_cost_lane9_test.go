package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Keep the picker response constant as unrelated mailboxes grow. The sharing
// form requests owned=1 while the mailbox sidebar includes active grants.
func lane9MailboxPicker(tb testing.TB, unrelated int) *App {
	tb.Helper()
	a := lane9ShareMatrix(tb, 8)
	if _, err := a.db.Exec(`UPDATE mailbox_shares SET revoked_at='2025-01-01T00:00:00Z' WHERE id='owner2-reader0';
 UPDATE mailbox_shares SET left_at='2025-01-01T00:00:00Z' WHERE id='owner3-reader0';
 UPDATE mailbox_shares SET expires_at='2025-01-01T00:00:00Z' WHERE id='owner4-reader0';
 UPDATE mailboxes SET status='disabled' WHERE id='box-owner5';
 UPDATE mailboxes SET user_id='owner0' WHERE id='box-owner6';
 UPDATE mailbox_shares SET include_starred=1,allow_attachments=0 WHERE id='owner7-reader0';
 INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'own','reader0',domain_id,'work','work@example.test','Work','unused','','' FROM mailboxes WHERE id='box-owner0'`); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'other'||i,'reader1',(SELECT id FROM domains LIMIT 1),'other'||i,'other'||i||'@example.test','Other','unused','','' FROM seq`, unrelated); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec("ANALYZE"); err != nil {
		tb.Fatal(err)
	}
	return a
}

func lane9PickerRequest(tb testing.TB, owned bool) *http.Request {
	path := "/api/mail/mailboxes"
	if owned {
		path += "?owned=1"
	}
	return benchHandlerReq(tb, &User{ID: "reader0"}, path)
}

func lane9CheckPicker(tb testing.TB, rec *httptest.ResponseRecorder, owned bool) {
	tb.Helper()
	var out struct{ Items []Mailbox }
	ids := []string{"own", "box-owner0", "box-owner1", "box-owner7"}
	if owned {
		ids = ids[:1]
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || len(out.Items) != len(ids) {
		tb.Fatalf("status=%d mailboxes=%d want=%d decode=%v", rec.Code, len(out.Items), len(ids), err)
	}
	for i, m := range out.Items {
		if m.ID != ids[i] || m.Status != "active" {
			tb.Fatalf("index %d: got %s want %s", i, m.ID, ids[i])
		}
		if i == 0 {
			if m.Access != "owner" || m.SharedBy != "" || m.ShareScope != "" {
				tb.Fatal("unexpected grant on owned mailbox")
			}
			continue
		}
		scope := "custom"
		if i == 2 {
			scope = "all"
		}
		if m.Access != "read" || m.ShareScope != scope || m.SharedBy != m.Address || m.ShareIncludesStarred != (i == 3) || m.ShareAllowsAttachments != (i != 3) {
			tb.Fatalf("wrong permissions for %s", m.ID)
		}
	}
}

func TestLane9MailboxPickerQueryBudget(t *testing.T) {
	a := lane9MailboxPicker(t, 4096)
	tr, db := lane9TraceReads(t, a)
	for _, owned := range []bool{true, false} {
		req := lane9PickerRequest(t, owned)
		rec := httptest.NewRecorder()
		tr.reads = nil
		start := time.Now()
		a.handleMyMailboxes(rec, req)
		t.Logf("owned=%t reads=%d elapsed=%v response=%d bytes", owned, len(tr.reads), time.Since(start), rec.Body.Len())
		lane9CheckPicker(t, rec, owned)
		if len(tr.reads) != 1 {
			t.Fatalf("expected one directory read, got %d", len(tr.reads))
		}
		plan := tr.reads[0].plan(t, db)
		t.Log(plan)
		// A bloom filter can mention the key even without a matching index search.
		indexed := false
		for _, step := range strings.Split(plan, " | ") {
			if strings.HasPrefix(step, "SEARCH ") && strings.Contains(step, "shared_with_user_id=?") {
				indexed = true
			}
		}
		if !owned && !indexed {
			t.Fatalf("unindexed recipient lookup: %s", plan)
		}
	}
}

func BenchmarkLane9MailboxPicker(b *testing.B) {
	for _, n := range []int{8, 4096} {
		a := lane9MailboxPicker(b, n)
		reads := countMailQueries(b, a)
		for _, owned := range []bool{true, false} {
			b.Run(fmt.Sprintf("owned=%t/other=%d", owned, n), func(b *testing.B) {
				req := lane9PickerRequest(b, owned)
				reads.Store(0)
				var rec *httptest.ResponseRecorder
				for b.Loop() {
					rec = httptest.NewRecorder()
					a.handleMyMailboxes(rec, req)
					if rec.Code != http.StatusOK {
						b.Fatal(rec.Code)
					}
				}
				b.ReportMetric(float64(reads.Load())/float64(b.N), "reads/op")
				b.ReportMetric(float64(rec.Body.Len()), "response-B/op")
				lane9CheckPicker(b, rec, owned)
			})
		}
	}
}
