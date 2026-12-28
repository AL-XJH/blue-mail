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

// Put a close but non-matching filename on every message, plus a second
// attachment on a few. A substring match or leaking values between messages
// would turn the sparse label into a mailbox-wide write.
func lane9RuleMailbox(tb testing.TB, n int) (*App, *User, MailRule) {
	tb.Helper()
	a, ctx, mb := benchSeed(tb, n)
	stopTestWorkers(a)
	user := benchUser(tb, a)
	label, err := a.ensureLabel(ctx, mb, "Invoices", "#123456")
	if err != nil {
		tb.Fatal(err)
	}
	for _, sql := range []string{
		`DELETE FROM messages WHERE id NOT LIKE 'bench-msg-%'`,
		`UPDATE messages SET has_attachments=1`,
		`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
    SELECT 'copy-'||id,id,'invoice.pdf.bak','application/octet-stream',5,'',created_at FROM messages`,
		`INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
    SELECT 'bill-'||id,id,'Invoice.pdf','application/pdf',10,'',created_at FROM messages
    WHERE id IN ('bench-msg-0','bench-msg-199','bench-msg-200','bench-msg-201','bench-msg-400')`,
	} {
		if _, err := a.db.Exec(sql); err != nil {
			tb.Fatal(err)
		}
	}
	return a, user, MailRule{MailboxID: mb, MatchMode: "all", Conditions: []MailRuleCondition{{Field: "attachment", Operator: "equals", Value: "invoice.pdf"}}, Actions: []MailRuleAction{{Type: "label", LabelID: label.ID, Value: label.Name}}}
}

func TestLane9RuleAttachmentBatchCost(t *testing.T) {
	// Exercise a full batch and both sides of the next two boundaries. Keep the
	// budget independent of the implementation's batch size to catch regressions.
	for _, n := range []int{200, 201, 400, 401} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			a, user, rule := lane9RuleMailbox(t, n)
			trace, db := lane9TraceReads(t, a)
			// 199 and 200 are in Spam and Trash in benchSeed's seven-folder rotation.
			want := []string{"bench-msg-0"}
			if n > 201 {
				want = append([]string{"bench-msg-201"}, want...)
			}
			if n > 400 {
				want = append([]string{"bench-msg-400"}, want...)
			}
			start := time.Now()
			applied, failed, err := a.applyRuleToExistingMessages(t.Context(), user.ID, rule.MailboxID, rule)
			elapsed := time.Since(start)
			if err != nil || failed != 0 || int(applied) != len(want) {
				t.Fatalf("applied=%d failed=%d err=%v", applied, failed, err)
			}
			// One ID selection, two reads per batch, and at most two eligibility
			// checks per label write (external imports and deleted labels).
			batches := (n + 199) / 200
			budget := 1 + 2*batches + 2*len(want)
			t.Logf("messages=%d labels=%d reads=%d elapsed=%v", n, applied, len(trace.reads), elapsed)
			if len(trace.reads) > budget {
				t.Errorf("reads=%d budget=%d", len(trace.reads), budget)
			}
			var attachmentReads int
			for _, read := range trace.reads {
				plan := read.plan(t, db)
				if strings.Contains(plan, "SCAN attachments") {
					t.Fatalf("attachment scan: %s", plan)
				}
				if strings.Contains(plan, "SEARCH attachments ") {
					attachmentReads++
					if !strings.Contains(plan, "(message_id=?)") || strings.Contains(plan, "TEMP B-TREE") {
						t.Fatalf("unindexed attachment lookup or sort: %s", plan)
					}
				}
			}
			if attachmentReads < 1 || attachmentReads > batches {
				t.Fatalf("attachment reads=%d for %d batches", attachmentReads, batches)
			}
			trace.reads = nil
			id := rule.Actions[0].LabelID
			req := benchHandlerReq(t, user, "/api/mail/messages?mailboxId="+rule.MailboxID+"&labelId="+id)
			rec := httptest.NewRecorder()
			start = time.Now()
			a.handleMailMessages(rec, req)
			t.Logf("label view reads=%d elapsed=%v", len(trace.reads), time.Since(start))
			var page mailMessagePage
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("label status=%d decode=%v", rec.Code, err)
			}
			assertMailMessageIDs(t, page.Items, want)
			if page.TotalCount != len(want) || page.NextCursor != "" || len(trace.reads) > 4 {
				t.Fatalf("label total=%d cursor=%q reads=%d", page.TotalCount, page.NextCursor, len(trace.reads))
			}
			for _, m := range page.Items {
				if len(m.Labels) != 1 || m.Labels[0].ID != id {
					t.Fatalf("wrong labels for %s", m.ID)
				}
			}
		})
	}
}

func BenchmarkLane9RuleAttachmentScan(b *testing.B) {
	for _, n := range []int{200, 201, 2001} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			a, user, rule := lane9RuleMailbox(b, n)
			// Force every batch through matching without timing label writes.
			rule.Conditions[0].Value = "missing.pdf"
			reads := countMailQueries(b, a)
			b.ReportAllocs()
			for b.Loop() {
				applied, failed, err := a.applyRuleToExistingMessages(b.Context(), user.ID, rule.MailboxID, rule)
				if err != nil || applied != 0 || failed != 0 {
					b.Fatalf("applied=%d failed=%d err=%v", applied, failed, err)
				}
			}
			b.ReportMetric(float64(reads.Load())/float64(b.N), "queries/op")
		})
	}
}
