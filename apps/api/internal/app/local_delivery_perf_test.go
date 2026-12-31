package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Count direct queries and writes on the actual SQLite file, without background workers.
type deliverySQLCounter struct {
	driver driver.Driver
	dsn    string
	calls  atomic.Int64
}

func (c *deliverySQLCounter) Driver() driver.Driver { return c.driver }

func (c *deliverySQLCounter) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &deliveryCountingConn{Conn: conn, calls: &c.calls}, nil
}

type deliveryCountingConn struct {
	driver.Conn
	calls *atomic.Int64
}

func (c *deliveryCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.calls.Add(1)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *deliveryCountingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.calls.Add(1)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func countDeliverySQL(tb testing.TB, a *App) *atomic.Int64 {
	tb.Helper()
	stopTestWorkers(a)
	original := a.db
	counter := &deliverySQLCounter{driver: original.Driver(), dsn: sqliteDSN(a.config().DBPath)}
	a.db = sql.OpenDB(counter)
	a.db.SetMaxOpenConns(1)
	tb.Cleanup(func() {
		_ = a.db.Close()
		a.db = original
	})
	return &counter.calls
}

func localDeliveryBatch(n int) []string {
	recipients := make([]string, n)
	for i := range recipients {
		recipients[i] = fmt.Sprintf("missing%d@blue-mail.local", i)
	}
	return recipients
}

func BenchmarkLocalDeliveryPlan(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled = true })
	recipients := localDeliveryBatch(100)
	for b.Loop() {
		plan, err := a.resolveLocalDelivery(b.Context(), recipients)
		if err != nil || len(plan.Unknown) != len(recipients) {
			b.Fatalf("plan=%+v err=%v", plan, err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestLocalDeliveryDomainBatchIsRequestScoped(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	recipients := []string{"ADMIN+tag@BLUE-MAIL.LOCAL", "O'Brien@away.test"}
	for i := range 405 {
		recipients = append(recipients, fmt.Sprintf("user@external%d.test", i))
	}
	calls.Store(0)
	local, external, err := a.splitRecipientsByLocalDomain(t.Context(), recipients)
	if err != nil || len(local) != 1 || local[0] != recipients[0] || len(external) != 406 || external[0] != recipients[1] || calls.Load() != 2 {
		t.Fatalf("local=%v external=%d calls=%d err=%v", local, len(external), calls.Load(), err)
	}
	if _, err := a.db.Exec("INSERT INTO domain_collections(domain_id,target_mailbox_id,updated_at) VALUES(?,?,?)", mailbox.DomainID, mailbox.ID, queueTimestamp(a.now())); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled = false })
	plan, err := a.resolveLocalDelivery(t.Context(), []string{"absent@blue-mail.local"})
	if err != nil || !plan.Targets[mailbox.ID] || len(plan.Missing) != 0 {
		t.Fatalf("active collection: %+v err=%v", plan, err)
	}
	if _, err := a.db.Exec("UPDATE users SET disabled=1 WHERE id=?", mailbox.UserID); err != nil {
		t.Fatal(err)
	}
	plan, err = a.resolveLocalDelivery(t.Context(), []string{"absent@blue-mail.local"})
	if err != nil || len(plan.Targets) != 0 || len(plan.Missing) != 1 {
		t.Fatalf("disabled collection: %+v err=%v", plan, err)
	}
}

func TestLocalDeliveryBatchExactMailboxAndAliasPrecedence(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	stamp := queueTimestamp(a.now())
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
		SELECT 'mb_tag',user_id,domain_id,'admin+tag','admin+tag@blue-mail.local',display_name,password_hash,?,? FROM mailboxes WHERE id=?`, stamp, stamp, mb.ID); err != nil {
		t.Fatal(err)
	}
	for source, dest := range map[string]string{"team": "base@outside.test", "team+tag": "O'Brien@outside.test", "team+empty": ""} {
		if _, err := a.db.Exec("INSERT INTO aliases(id,domain_id,source,destination,enabled,created_at,updated_at) VALUES(?,?,?,?,1,?,?)", newID("als"), mb.DomainID, source+"@blue-mail.local", dest, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled = true })
	calls.Store(0)
	addresses := append(localDeliveryBatch(95), "ADMIN+TAG@blue-mail.local", "team+tag@blue-mail.local", "team+other@blue-mail.local", "team+empty@blue-mail.local")
	plan, err := a.resolveLocalDelivery(t.Context(), addresses)
	if err != nil || len(plan.Targets) != 1 || !plan.Targets["mb_tag"] || len(plan.Unknown) != 95 || len(plan.Missing) != 1 || plan.Missing[0] != "team+empty@blue-mail.local" {
		t.Fatalf("resolved %+v err=%v", plan, err)
	}
	if len(plan.External) != 2 || plan.External[0] != "O'Brien@outside.test" || plan.External[1] != "base@outside.test" || calls.Load() > 4 {
		t.Fatalf("external=%v calls=%d", plan.External, calls.Load())
	}
	plan, err = a.resolveLocalDelivery(t.Context(), []string{"admin+other@blue-mail.local"})
	if err != nil || len(plan.Targets) != 1 || !plan.Targets[mb.ID] {
		t.Fatalf("base fallback %+v err=%v", plan, err)
	}
}

func TestLocalDeliveryReceiptsInsertInBatches(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	recipients := make([]string, 100)
	for i := range recipients {
		recipients[i] = fmt.Sprintf("catchall%d@blue-mail.local", i)
	}
	calls.Store(0)
	a.recordLocalDeliveryEvent(t.Context(), "ldj_batch_receipts", "mail_batch_receipts", "<batch@example.test>", recipients, "delivered", "")
	if got := calls.Load(); got != 2 {
		t.Fatalf("receipt insert SQL calls=%d, want 2 batches for 100 recipients", got)
	}
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM delivery_events WHERE external_id LIKE 'local:ldj_batch_receipts:%'`).Scan(&count); err != nil || count != len(recipients) {
		t.Fatalf("receipt count=%d err=%v", count, err)
	}
	calls.Store(0)
	a.recordLocalDeliveryEvent(t.Context(), "ldj_batch_receipts", "mail_batch_receipts", "<batch@example.test>", recipients, "delivered", "")
	if got := calls.Load(); got != 2 {
		t.Fatalf("idempotent retry SQL calls=%d, want 2 batches", got)
	}
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM delivery_events WHERE external_id LIKE 'local:ldj_batch_receipts:%'`).Scan(&count); err != nil || count != len(recipients) {
		t.Fatalf("retry changed receipt count=%d err=%v", count, err)
	}
}

func BenchmarkLocalDeliveryReceiptInsert(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	recipients := localDeliveryBatch(100)
	b.Run("batched", func(b *testing.B) {
		calls.Store(0)
		b.ResetTimer()
		for b.Loop() {
			a.recordLocalDeliveryEvent(b.Context(), "ldj_bench_receipts", "mail_bench_receipts", "<bench@example.test>", recipients, "delivered", "")
		}
		b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	})
	b.Run("one_insert_per_recipient", func(b *testing.B) {
		calls.Store(0)
		b.ResetTimer()
		for b.Loop() {
			for _, rcpt := range recipients {
				_, err := a.db.ExecContext(b.Context(), `INSERT OR IGNORE INTO delivery_events(id,external_id,provider,queue_id,sent_message_id,rfc_message_id,recipient,status,reason,occurred_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
					newID("dev"), "local:ldj_bench_receipts:delivered:"+rcpt, "local", "", "mail_bench_receipts", "<bench@example.test>", rcpt, "delivered", "", queueTimestamp(a.now()), queueTimestamp(a.now()))
				if err != nil {
					b.Fatal(err)
				}
			}
		}
		b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	})
}

func localJobBatch(n int) []localDeliveryJob {
	jobs := make([]localDeliveryJob, n)
	for i := range jobs {
		jobs[i] = localDeliveryJob{sourceID: "batch-source", target: fmt.Sprintf("target-%d", i), payload: `{"Message":{"Subject":"batch"}}`}
	}
	return jobs
}

func BenchmarkLocalJobEnqueue(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	jobs := localJobBatch(100)
	for b.Loop() {
		tx, err := a.db.BeginTx(b.Context(), nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := a.enqueueLocalJobs(b.Context(), tx, jobs); err != nil {
			b.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestLocalDeliveryBatchEnqueueReplay(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	jobs := localJobBatch(202)
	jobs[1].sourceID = "other-source"
	jobs[1].target = jobs[0].target
	enqueue := func() {
		t.Helper()
		calls.Store(0)
		if _, err := a.enqueueDelivery(t.Context(), nil, jobs); err != nil || calls.Load() != 3 {
			t.Fatalf("SQL=%d err=%v", calls.Load(), err)
		}
	}
	enqueue()
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET attempts=8,message_id='old-copy',status=CASE WHEN source_id='other-source' THEN 'delivered' ELSE 'failed' END"); err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]localDeliveryJob)
	for i, j := range jobs {
		ids[j.id] = j
		jobs[i].id = ""
		jobs[i].payload = "new"
	}
	enqueue()
	for _, j := range jobs {
		old, ok := ids[j.id]
		if !ok || old.sourceID != j.sourceID || old.target != j.target {
			t.Fatalf("unexpected ID mapping for %+v", j)
		}
	}
	var revived, untouched int
	if err := a.db.QueryRow("SELECT COUNT(*) FILTER (WHERE status='queued' AND attempts=0 AND message_id='' AND payload='new'),COUNT(*) FILTER (WHERE status='delivered' AND attempts=8 AND message_id='old-copy' AND payload<>'new') FROM local_delivery_jobs").Scan(&revived, &untouched); err != nil || revived != 201 || untouched != 1 {
		t.Fatalf("revived=%d untouched=%d err=%v", revived, untouched, err)
	}
}

func TestLocalDeliveryBatchEnqueueRollsBackMissingID(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	if _, err := a.db.Exec("CREATE TRIGGER skip_job BEFORE INSERT ON local_delivery_jobs WHEN NEW.target_mailbox_id='target-101' BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.enqueueDelivery(t.Context(), nil, localJobBatch(103)); err == nil {
		t.Fatal("accepted missing job")
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM local_delivery_jobs").Scan(&count); err != nil || count != 0 {
		t.Fatalf("jobs=%d err=%v", count, err)
	}
}

func BenchmarkLocalDeliveryIdleWorker(b *testing.B) {
	a := benchNewApp(b)
	stopTestWorkers(a)
	now := localDeliveryTimestamp(a.now())
	future := localDeliveryTimestamp(a.now().Add(time.Hour))
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<30000)
 INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,created_at,updated_at,lease_until)
 SELECT 'job-'||i,'source-'||i,'target','',CASE WHEN i<=1000 THEN 'sending' ELSE 'delivered' END,?,?,?,? FROM seq`, now, now, now, future); err != nil {
		b.Fatal(err)
	}
	b.Run("poll", func(b *testing.B) {
		for b.Loop() {
			var id string
			if err := a.db.QueryRow(localDeliveryPollSQL, now, now).Scan(&id); err != sql.ErrNoRows {
				b.Fatalf("id=%q err=%v", id, err)
			}
		}
	})
	b.Run("cleanup", func(b *testing.B) {
		for b.Loop() {
			if _, err := a.db.Exec(localDeliveryCleanupSQL, now); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestLocalDeliveryPollReturnsOldestEligibleJobs(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	checkLocalDeliveryPoll(t, a)
}

func checkLocalDeliveryPoll(t *testing.T, a *App) {
	t.Helper()
	now := a.now().UTC()
	nowStamp := localDeliveryTimestamp(now)
	future := localDeliveryTimestamp(now.Add(time.Hour))
	for _, status := range []string{"queued", "sending"} {
		if _, err := a.db.Exec(`INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,lease_until,created_at,updated_at)
 VALUES(?,?,'target','',?,?,?,'','')`, status, status, status, future, future); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 60; i++ {
		queuedAt := localDeliveryTimestamp(now.Add(time.Duration(i*2) * time.Second))
		sendingAt := localDeliveryTimestamp(now.Add(time.Duration(i*2+1) * time.Second))
		for _, job := range []struct{ id, status, created string }{
			{fmt.Sprintf("queued-%02d", i), "queued", queuedAt},
			{fmt.Sprintf("sending-%02d", i), "sending", sendingAt},
		} {
			if _, err := a.db.Exec(`INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,lease_until,created_at,updated_at) VALUES(?,?,?,'',?,?,?, ?,?)`, job.id, job.id, "target", job.status, nowStamp, nowStamp, job.created, job.created); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := a.db.Query(localDeliveryPollSQL, nowStamp, nowStamp)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 50 {
		t.Fatalf("got %d jobs, want 50", len(got))
	}
	for i, id := range got {
		want := fmt.Sprintf("%s-%02d", []string{"queued", "sending"}[i%2], i/2)
		if id != want {
			t.Fatalf("job %d = %q, want %q", i, id, want)
		}
	}
}

func TestLocalDeliveryWorkerRangeIndexes(t *testing.T) {
	a := newTestApp(t)
	now := localDeliveryTimestamp(a.now())
	for _, tc := range []struct {
		query   string
		args    []any
		indexes []string
	}{
		{localDeliveryPollSQL, []any{now, now}, []string{"idx_local_delivery_ready", "idx_local_delivery_lease"}},
		{localDeliveryCleanupSQL, []any{now}, []string{"idx_local_delivery_cleanup"}},
	} {
		rows, err := a.db.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan += detail + " | "
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, index := range tc.indexes {
			if !strings.Contains(plan, index) {
				t.Errorf("missing %s in %s", index, plan)
			}
		}
	}
}

func BenchmarkLocalDeliverySnapshot(b *testing.B) {
	attachments := []AttachmentInput{{Filename: "photo.jpg", ContentType: "image/jpeg", ContentID: "inline", decodedContent: make([]byte, 3<<20), contentDecoded: true}}
	for _, tc := range []struct {
		name string
		plan localDeliveryPlan
	}{
		{"mailboxes", localDeliveryPlan{Targets: map[string]bool{"a": true, "b": true}}},
		{"catchall", localDeliveryPlan{Unknown: []string{"unknown@blue-mail.local"}}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var jobs []localDeliveryJob
			var err error
			for b.Loop() {
				jobs, err = prepareLocalJobs("source", tc.plan, storedMessage{}, attachments)
				if err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(jobs[0].payload)), "payload-B/job")
		})
	}
}

func TestLocalDeliverySnapshotMatchesStoredPayload(t *testing.T) {
	base := storedMessage{MailboxID: "mailbox", FolderID: "sent", Subject: "<title>&", BCC: []string{"secret@example.test"}, IsRead: true}
	plan := localDeliveryPlan{Targets: map[string]bool{"one": true, "two": true}, Unknown: []string{"missing@blue-mail.local"}}
	raw := []byte{0, 255, 1, 2}
	inputs := []AttachmentInput{{Filename: "<image>", ContentType: "image/png", ContentID: "cid", decodedContent: raw, contentDecoded: true}, {Filename: "empty", contentDecoded: true}, {Filename: "text", ContentBase64: " YQ==\n"}}
	jobs, err := prepareLocalJobs("source", plan, base, inputs)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("jobs=%d err=%v", len(jobs), err)
	}
	raw[0] = 42
	base.BCC = nil
	base.IsRead = false
	legacy := localDeliveryPayload{Message: base, Attachments: []AttachmentInput{{Filename: "<image>", ContentType: "image/png", ContentBase64: "AP8BAg=="}, {Filename: "empty"}, {Filename: "text", ContentBase64: "YQ=="}}, ContentIDs: []string{"cid", "", ""}}
	for _, job := range jobs {
		want := legacy
		if job.target == localCatchAllJobTarget {
			want.Message.MailboxID = ""
			want.Message.FolderID = ""
			want.CatchAll = plan.Unknown
		}
		encoded, err := json.Marshal(want)
		if err != nil || job.payload != string(encoded) {
			t.Fatalf("target=%s got=%s want=%s err=%v", job.target, job.payload, encoded, err)
		}
	}
	if _, err := prepareLocalJobs("source", plan, base, []AttachmentInput{{ContentBase64: "invalid!"}}); err == nil {
		t.Fatal("accepted invalid base64")
	}
}

func seedCatchAllReplay(tb testing.TB, a *App, n int) localDeliveryPayload {
	tb.Helper()
	now := a.now()
	stamp := queueTimestamp(now)
	payload := localDeliveryPayload{Message: storedMessage{MessageID: "<catchall@example.test>", SentAt: now, ReceivedAt: now}, CatchAll: localDeliveryBatch(n)}
	if _, err := a.db.Exec("INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,created_at,updated_at,lease_token,lease_until) VALUES('retry','source','catchall','','sending',?,?,?,'token',?)", stamp, stamp, stamp, localDeliveryTimestamp(now.Add(localDeliveryLeaseDuration))); err != nil {
		tb.Fatal(err)
	}
	return payload
}

func BenchmarkLocalDeliveryCatchAllReplay(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	payload := seedCatchAllReplay(b, a, 100)
	if _, err := a.db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<3000)
 INSERT INTO messages(id,message_uid,message_id,recipient_addr,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at)
 SELECT 'other-'||i,'uid-'||i,'mid-'||i,'other@blue-mail.local','','','[]',?,?,'','','',?,? FROM seq`, "2025", "2025", "2025", "2025"); err != nil {
		b.Fatal(err)
	}
	deliver := func() {
		if err := a.completeCatchAllDelivery(b.Context(), "retry", "token", "source", payload); err != nil {
			b.Fatal(err)
		}
	}
	deliver()
	calls.Store(0)
	for b.Loop() {
		if _, err := a.db.Exec("UPDATE local_delivery_jobs SET status='sending',lease_token='token',lease_until=? WHERE id='retry'", localDeliveryTimestamp(a.now().Add(localDeliveryLeaseDuration))); err != nil {
			b.Fatal(err)
		}
		deliver()
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestLocalDeliveryCatchAllReplayBatchScope(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	payload := seedCatchAllReplay(t, a, 403)
	ctx := t.Context()
	// 只有第一个地址已有同一封兜底副本。第二个是普通邮箱副本，第三个属于另一封信。
	for i := range 3 {
		msg := payload.Message
		msg.MessageUID = newID("uid")
		msg.RecipientAddr = payload.CatchAll[i]
		if i == 1 {
			msg.MailboxID = mb.ID
			folder, err := a.ensureFolder(ctx, mb.ID, "Inbox")
			if err != nil {
				t.Fatal(err)
			}
			msg.FolderID = folder
		}
		if i == 2 {
			msg.MessageID = "<other@example.test>"
		}
		if _, err := a.insertMessage(ctx, msg, nil); err != nil {
			t.Fatal(err)
		}
	}
	payload.CatchAll = append(payload.CatchAll, "MISSING1@BLUE-MAIL.LOCAL", payload.CatchAll[0])
	deliver := func() {
		t.Helper()
		if err := a.completeCatchAllDelivery(ctx, "retry", "token", "source", payload); err != nil {
			t.Fatal(err)
		}
		var total, distinct int
		if err := a.db.QueryRow("SELECT COUNT(*),COUNT(DISTINCT recipient_addr) FROM messages WHERE mailbox_id IS NULL AND message_id=?", payload.Message.MessageID).Scan(&total, &distinct); err != nil || total != 403 || distinct != 403 {
			t.Fatalf("copies=%d distinct=%d err=%v", total, distinct, err)
		}
	}
	deliver()
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET status='sending',lease_token='token',lease_until=? WHERE id='retry'", localDeliveryTimestamp(a.now().Add(localDeliveryLeaseDuration))); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	deliver()
	// 续租、两批查重、完成、六批回执以及上面的校验查询。
	if n := calls.Load(); n != 11 {
		t.Fatalf("replay SQL=%d want 11", n)
	}
}

func seedLocalTerminalFailure(tb testing.TB, a *App, bytes int) {
	tb.Helper()
	var target string
	if err := a.db.QueryRow("SELECT id FROM mailboxes LIMIT 1").Scan(&target); err != nil {
		tb.Fatal(err)
	}
	// Invalid ContentID cardinality fails deterministically before filesystem writes.
	payload := localDeliveryPayload{Message: storedMessage{MessageID: "<failed@example.test>"}, Attachments: []AttachmentInput{{ContentBase64: strings.Repeat("YWJj", bytes/4)}}, ContentIDs: []string{"x", "y"}}
	body, err := json.Marshal(payload)
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.Exec(`INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,attempts,next_attempt_at,created_at,updated_at) VALUES('fail-job','fail-source',?,?,'queued',?,'','','')`, target, string(body), localDeliveryMaxAttempts-1); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkLocalDeliveryTerminalFailure(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedLocalTerminalFailure(b, a, 1<<20)
	calls.Store(0)
	for b.Loop() {
		a.processLocalDelivery(b.Context(), "fail-job")
		b.StopTimer()
		res, err := a.db.Exec(`UPDATE local_delivery_jobs SET status='queued',next_attempt_at='',attempts=? WHERE id='fail-job' AND status='failed'`, localDeliveryMaxAttempts-1)
		if err != nil {
			b.Fatal(err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			b.Fatalf("failed jobs=%d err=%v", n, err)
		}
		calls.Add(-1)
		b.StartTimer()
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestLocalDeliveryTerminalFailureUsesClaimedEnvelope(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	seedLocalTerminalFailure(t, a, 1<<20)
	if _, err := a.db.Exec(`INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,attempts,next_attempt_at,created_at,updated_at)
 SELECT 'catch-job',source_id,'catchall',json_set(payload,'$.CatchAll',json_array('missing@blue-mail.local')),status,attempts,'','','' FROM local_delivery_jobs WHERE id='fail-job'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, recipient string
		sql           int64
	}{{"fail-job", "admin@blue-mail.local", 5}, {"catch-job", "missing@blue-mail.local", 4}} {
		calls.Store(0)
		a.processLocalDelivery(t.Context(), tc.id)
		if calls.Load() != tc.sql {
			t.Fatalf("%s sql=%d want=%d", tc.id, calls.Load(), tc.sql)
		}
		var n int
		if err := a.db.QueryRow(`SELECT COUNT(*) FROM local_delivery_jobs j JOIN delivery_events e ON e.sent_message_id=j.source_id
 WHERE j.id=? AND j.status='failed' AND j.payload<>'' AND j.lease_token='' AND j.attempts=? AND e.status='failed' AND e.reason='local_delivery_failed' AND e.recipient=? AND e.rfc_message_id='<failed@example.test>'`, tc.id, localDeliveryMaxAttempts, tc.recipient).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s receipts=%d err=%v", tc.id, n, err)
		}
	}
}

func TestRenewLocalDeliveryLeaseRequiresCurrentUnexpiredToken(t *testing.T) {
	a := newTestApp(t)
	seedLocalTerminalFailure(t, a, 4)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	a.setNow(func() time.Time { return now })
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET status='sending',lease_token='current',lease_until=? WHERE id='fail-job'", localDeliveryTimestamp(now.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if err := a.renewLocalDeliveryLease(t.Context(), "fail-job", "current"); err != nil {
		t.Fatalf("renew current lease: %v", err)
	}
	var leaseUntil string
	if err := a.db.QueryRow("SELECT lease_until FROM local_delivery_jobs WHERE id='fail-job'").Scan(&leaseUntil); err != nil {
		t.Fatal(err)
	}
	if want := localDeliveryTimestamp(now.Add(localDeliveryLeaseDuration)); leaseUntil != want {
		t.Fatalf("lease_until=%q want %q", leaseUntil, want)
	}
	if err := a.renewLocalDeliveryLease(t.Context(), "fail-job", "stale"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale token renewal error=%v, want sql.ErrNoRows", err)
	}
	if _, err := a.db.Exec("UPDATE local_delivery_jobs SET lease_until=? WHERE id='fail-job'", localDeliveryTimestamp(now)); err != nil {
		t.Fatal(err)
	}
	if err := a.renewLocalDeliveryLease(t.Context(), "fail-job", "current"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired lease renewal error=%v, want sql.ErrNoRows", err)
	}
}

func BenchmarkLocalDeliveryWithAttachment(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	root := b.TempDir()
	a.updateConfig(func(c *Config) { c.MaildirRoot = root })
	var mailbox, address string
	if err := a.db.QueryRow(`UPDATE mailboxes SET quota_mb=4096 WHERE id=(SELECT id FROM mailboxes LIMIT 1) RETURNING id,address`).Scan(&mailbox, &address); err != nil {
		b.Fatal(err)
	}
	now := a.now()
	msg := storedMessage{From: address, To: []string{address}, BodyText: "content", Subject: "attachment", SentAt: now, ReceivedAt: now}
	attachments := []AttachmentInput{{Filename: "doc.bin", ContentType: "application/octet-stream", decodedContent: make([]byte, 1<<20), contentDecoded: true}}
	calls.Store(0)
	for b.Loop() {
		id := newID("mail")
		msg.MessageID = "<" + id + "@example.test>"
		if err := a.deliverLocalRecipients(b.Context(), id, []string{address}, msg, attachments); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM local_delivery_jobs j JOIN messages m ON m.id=j.message_id WHERE j.target_mailbox_id=? AND j.status='delivered' AND m.has_attachments=1 AND m.size_bytes=?`, mailbox, (1<<20)+len(msg.BodyText)).Scan(&n); err != nil || n != b.N {
		b.Fatalf("delivered=%d expected=%d err=%v", n, b.N, err)
	}
}

func TestLocalDeliveryAttachmentQuotaAndRetry(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	setQuota := func(mbLimit int) {
		t.Helper()
		if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=? WHERE id=?", mbLimit, mb.ID); err != nil {
			t.Fatal(err)
		}
	}
	setQuota(1)
	now := a.now()
	msg := storedMessage{From: mb.Address, To: []string{mb.Address}, MessageID: "<quota-attachment@example.test>", BodyText: "x", SentAt: now, ReceivedAt: now}
	inputs := []AttachmentInput{{Filename: "one.bin", decodedContent: make([]byte, (1<<20)-1), contentDecoded: true}, {Filename: "two.bin", ContentBase64: "YQ=="}}
	if err := a.deliverLocalRecipients(t.Context(), "mail_attachment_quota", msg.To, msg, inputs); err != nil {
		t.Fatal(err)
	}
	var job, status, reason string
	var count int
	if err := a.db.QueryRow(`SELECT id,status,last_error,(SELECT COUNT(*) FROM messages WHERE message_id=?) FROM local_delivery_jobs WHERE source_id='mail_attachment_quota'`, msg.MessageID).Scan(&job, &status, &reason, &count); err != nil || status != "queued" || reason != "mailbox_quota_exceeded" || count != 0 {
		t.Fatalf("over quota status=%s reason=%s copies=%d err=%v", status, reason, count, err)
	}
	setQuota(2)
	a.setNow(func() time.Time { return now.Add(time.Hour) })
	a.processLocalDelivery(t.Context(), job)
	var size, attachmentSize int
	if err := a.db.QueryRow(`SELECT m.size_bytes,COUNT(att.id),SUM(att.size_bytes) FROM local_delivery_jobs j JOIN messages m ON m.id=j.message_id JOIN attachments att ON att.message_id=m.id
 WHERE j.id=? AND j.status='delivered' AND j.payload='' AND m.has_attachments=1 GROUP BY m.id`, job).Scan(&size, &count, &attachmentSize); err != nil || size != (1<<20)+1 || count != 2 || attachmentSize != 1<<20 {
		t.Fatalf("size=%d attachments=%d bytes=%d err=%v", size, count, attachmentSize, err)
	}
}

func TestLocalDeliveryReplayPreservesJobState(t *testing.T) {
	checkLocalDeliveryReplay(t, newTestApp(t))
}

func TestLocalDeliveryQueueExternalDatabases(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			t.Run("poll", func(t *testing.T) { checkLocalDeliveryPoll(t, labelFixture(t, driver)) })
			t.Run("enqueue", func(t *testing.T) { checkLocalDeliveryReplay(t, labelFixture(t, driver)) })
		})
	}
}

func checkLocalDeliveryReplay(t *testing.T, a *App) {
	t.Helper()
	var calls *atomic.Int64
	if a.config().DBDriver == databaseDriverSQLite {
		calls = countDeliverySQL(t, a)
	}
	now := a.now().UTC()
	a.setNow(func() time.Time { return now })
	old := localDeliveryTimestamp(now.Add(-31 * 24 * time.Hour))
	current := localDeliveryTimestamp(now)
	later := localDeliveryTimestamp(now.Add(time.Hour))
	var jobs []localDeliveryJob
	for _, status := range []string{"failed", "canceled", "delivered", "queued", "sending"} {
		token, until, reason := "", "", localDeliveryErrorQuota
		if status == "sending" || status == "canceled" {
			token, until = "owner", later
		}
		if status == "delivered" {
			reason = ""
		}
		if _, err := a.db.Exec(`INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,attempts,next_attempt_at,last_error,lease_token,lease_until,created_at,updated_at,message_id)
 VALUES(?,'original',?,'old',?,2,?,?,?,?,?,?,'copy')`, status, status, status, later, reason, token, until, old, old); err != nil {
			t.Fatal(err)
		}
		payload := "replacement"
		switch status {
		case "failed":
			payload = "old " // MySQL 字符串比较可能忽略末尾空格，副本 ID 要按字节判断。
		case "canceled":
			payload = "old"
		}
		jobs = append(jobs, localDeliveryJob{sourceID: "original", target: status, payload: payload})
	}
	jobs = append(jobs, localDeliveryJob{sourceID: "new", target: "failed", payload: "fresh"})
	if calls != nil {
		calls.Store(0)
	}
	if _, err := a.enqueueDelivery(t.Context(), nil, jobs); err != nil {
		t.Fatal(err)
	}
	if calls != nil && calls.Load() != 1 {
		t.Fatalf("enqueue SQL=%d", calls.Load())
	}
	for _, job := range jobs {
		var status, updated, reason, next, token, until, payload, messageID string
		var attempts int
		if err := a.db.QueryRow(`SELECT status,attempts,updated_at,last_error,next_attempt_at,lease_token,lease_until,payload,message_id
 FROM local_delivery_jobs WHERE id=? AND source_id=? AND target_mailbox_id=?`, job.id, job.sourceID, job.target).
			Scan(&status, &attempts, &updated, &reason, &next, &token, &until, &payload, &messageID); err != nil {
			t.Fatal(err)
		}
		if job.sourceID == "original" && job.id != job.target {
			t.Errorf("original ID changed for %s", job.target)
		}
		switch job.target {
		case "failed", "canceled":
			wantID := ""
			if job.target == "canceled" {
				wantID = "copy"
			}
			if payload != job.payload || messageID != wantID {
				t.Errorf("%s payload or message ID mismatch", job.target)
			}
			if status != "queued" || attempts != 0 || updated != current || next != current || reason != "" || token != "" || until != "" {
				t.Errorf("%s revival: status=%s attempts=%d updated=%q next=%q error=%q lease=%q/%q", job.target, status, attempts, updated, next, reason, token, until)
			}
		default:
			if status != job.target || attempts != 2 || updated != old || next != later || payload != "old" || messageID != "copy" {
				t.Errorf("%s conflict: status=%s attempts=%d updated=%q next=%q", job.target, status, attempts, updated, next)
			}
			if status == "sending" && (token != "owner" || until != later) {
				t.Errorf("active lease changed: %q/%q", token, until)
			}
			if status == "queued" && reason != localDeliveryErrorQuota {
				t.Errorf("lost backoff error: %q", reason)
			}
		}
	}
	res, err := a.db.Exec(localDeliveryCleanupSQL, localDeliveryTimestamp(now.Add(-30*24*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("expired delivered jobs removed=%d err=%v", n, err)
	}
}

func TestLocalDeliveryLoadsInboxWithEnvelope(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	ctx := t.Context()
	now := a.now()
	inbox, err := a.ensureFolder(ctx, mb.ID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE folders SET name='INBOX' WHERE id=?", inbox); err != nil {
		t.Fatal(err)
	}
	msg := storedMessage{MessageID: "<preflight@example.test>", From: mb.Address, To: []string{mb.Address}, SentAt: now, ReceivedAt: now}
	jobs, err := prepareLocalJobs("source", localDeliveryPlan{Targets: map[string]bool{mb.ID: true}}, msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.enqueueDelivery(ctx, nil, jobs); err != nil {
		t.Fatal(err)
	}
	// 用已过期的租约停在写入检查处，单独计量预检和续租。
	if _, err = a.db.Exec("UPDATE local_delivery_jobs SET status='sending',lease_token='expired',lease_until='' WHERE id=?", jobs[0].id); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	err = a.completeLocalDelivery(ctx, jobs[0].id, "expired", &localDeliveryAttempt{})
	if !errors.Is(err, sql.ErrNoRows) || calls.Load() != 2 {
		t.Fatalf("expired attempt err=%v SQL=%d want 2", err, calls.Load())
	}
	a.processLocalDelivery(ctx, jobs[0].id)
	var folder string
	if err := a.db.QueryRow("SELECT folder_id FROM messages WHERE message_id=?", msg.MessageID).Scan(&folder); err != nil || folder != inbox {
		t.Fatalf("inbox=%q want %q err=%v", folder, inbox, err)
	}
}

func TestLocalDeliveryDecodeSnapshot(t *testing.T) {
	raw := []byte(`{"Message":{"MessageID":"original"},"Attachments":[{"filename":"demo","contentType":"image/png","contentBase64":" YWJj\n"},{"contentBase64":""}],"contentIDs":["photo",""],"CatchAll":["lost@example.test"]}`)
	payload, err := decodeLocalSnapshot(raw)
	if err != nil || len(payload.Attachments) != 2 || payload.Message.MessageID != "original" || len(payload.CatchAll) != 1 {
		t.Fatalf("decode failed: %v", err)
	}
	att := payload.Attachments[0]
	if att.Filename != "demo" || att.ContentType != "image/png" || att.ContentID != "photo" || att.ContentBase64 != "" || !att.contentDecoded || string(att.decodedContent) != "abc" || len(payload.Attachments[1].decodedContent) != 0 {
		t.Fatal("decoded attachment or metadata changed")
	}
	for _, bad := range []string{`"invalid!"`, `[65,66]`} {
		damaged := []byte(strings.Replace(string(raw), `" YWJj\n"`, bad, 1))
		if _, err := decodeLocalSnapshot(damaged); err == nil {
			t.Fatal("accepted damaged attachment")
		}
		var attempt localDeliveryAttempt
		attempt.readReceiptFields(damaged)
		if attempt.rfcMessageID != "original" || len(attempt.catchAll) != 1 || attempt.catchAll[0] != "lost@example.test" {
			t.Fatal("lost receipt after invalid attachment")
		}
	}
}
