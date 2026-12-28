package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 热点查询基准：文件夹侧栏与邮件统计面板每次失效都会重跑，随邮件量增长是
// O(邮件数 × 每行子查询)。这里把「旧写法」和「新写法」放在同一份数据上对比，
// 数字才是可复核的。
//
// 跑法（只在显式 -bench 时执行，不拖慢普通 go test）：
//   go test ./internal/app -run '^$' -bench 'BenchmarkFolderCounts|BenchmarkMailStats' -benchtime 20x -count 1

const benchOldFolderCountsSQL = `SELECT f.id,f.name,f.role,
	COALESCE(SUM(CASE WHEN m.is_read=0 AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id) THEN 1 ELSE 0 END),0) AS unread,
	COUNT(CASE WHEN NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id) THEN m.id END) AS total,
	f.sort_order,f.uid_validity,f.uid_next,f.highest_modseq
	FROM folders f LEFT JOIN messages m ON m.folder_id=f.id
	WHERE f.mailbox_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.local_folder_id=f.id)
	GROUP BY f.id,f.name,f.role,f.sort_order,f.uid_validity,f.uid_next,f.highest_modseq
	ORDER BY CASE
		WHEN lower(f.name)='inbox' THEN 1000
		WHEN lower(f.name)='sent' THEN 5000
		WHEN lower(f.name)='drafts' THEN 6000
		WHEN lower(f.name)='archive' THEN 7000
		WHEN lower(f.name)='spam' THEN 8000
		WHEN lower(f.name)='trash' THEN 9000
		ELSE f.sort_order
	END, f.created_at,f.name`

// newTestApp 只接受 *testing.T，基准里需要同样的初始化但用 testing.TB。
func benchNewApp(tb testing.TB) *App {
	tb.Helper()
	dir := tb.TempDir()
	cfg := Config{
		Addr:              ":0",
		DBPath:            filepath.Join(dir, "blue-mail.db"),
		DataDir:           filepath.Join(dir, "data"),
		CookieName:        "blue_mail_test",
		SessionTTLHours:   24,
		AdminEmail:        "admin@blue-mail.local",
		AdminPassword:     "ChangeMe123!",
		PublicHostname:    "mail.example.test",
		PublicBaseURL:     "http://localhost:5173",
		AllowInsecureHTTP: true,
		AuthPolicySecret:  "test-auth-policy-secret",
	}
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = a.Close() })
	return a
}

func benchSeed(tb testing.TB, n int) (*App, context.Context, string) {
	tb.Helper()
	a := benchNewApp(tb)
	ctx := context.Background()
	var mailboxID string
	if err := a.db.QueryRow(`SELECT id FROM mailboxes ORDER BY created_at LIMIT 1`).Scan(&mailboxID); err != nil {
		tb.Fatal(err)
	}

	names := []string{"Inbox", "Sent", "Archive", "Spam", "Trash", "Projects", "Receipts"}
	folderIDs := make([]string, 0, len(names))
	for _, name := range names {
		id, err := a.ensureFolder(ctx, mailboxID, name)
		if err != nil {
			tb.Fatal(err)
		}
		folderIDs = append(folderIDs, id)
	}

	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		tb.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO messages
		(id,mailbox_id,folder_id,message_uid,message_id,thread_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,has_attachments,size_bytes,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		tb.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		stamp := base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano)
		read := 0
		if i%3 == 0 {
			read = 1
		}
		thread := fmt.Sprintf("thr-%d", i/4)
		if _, err := stmt.ExecContext(ctx,
			fmt.Sprintf("bench-msg-%d", i), mailboxID, folderIDs[i%len(folderIDs)],
			fmt.Sprintf("uid-%d", i), fmt.Sprintf("<bench-%d@example.test>", i), thread,
			fmt.Sprintf("subject %d", i), "sender@example.test", `["admin@blue-mail.local"]`,
			stamp, stamp, "snippet text", "body text", "<p>body</p>", read, i%11 == 0, 0, 2048, stamp, stamp,
		); err != nil {
			tb.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		tb.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `ANALYZE`); err != nil {
		tb.Fatal(err)
	}
	return a, ctx, mailboxID
}

func drainFolders(tb testing.TB, a *App, ctx context.Context, query, mailboxID string) {
	tb.Helper()
	rows, err := a.db.QueryContext(ctx, query, mailboxID)
	if err != nil {
		tb.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id, name, role                                         string
			unread, total, sortOrder, uidValidity, uidNext, modSeq int
		)
		if err := rows.Scan(&id, &name, &role, &unread, &total, &sortOrder, &uidValidity, &uidNext, &modSeq); err != nil {
			tb.Fatal(err)
		}
	}
}

func BenchmarkFolderCounts(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		a, ctx, mailboxID := benchSeed(b, n)
		b.Run(fmt.Sprintf("old/%dmessages", n/1000), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				drainFolders(b, a, ctx, benchOldFolderCountsSQL, mailboxID)
			}
		})
		b.Run(fmt.Sprintf("new/%dmessages", n/1000), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := a.loadMailFolderCounts(ctx, mailboxID, "", false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

const benchOldStatsSQL = `SELECT COALESCE(SUM(CASE WHEN NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id) THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN m.is_read=0 AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id) THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN m.is_starred=1 AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id) THEN 1 ELSE 0 END),0),
	COALESCE(SUM(CASE WHEN NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id) THEN m.size_bytes ELSE 0 END),0)
	FROM mailboxes mb LEFT JOIN messages m ON m.mailbox_id=mb.id WHERE mb.id=?`

func BenchmarkMailStats(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		a, ctx, mailboxID := benchSeed(b, n)
		b.Run(fmt.Sprintf("old/%dmessages", n/1000), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var total, unread, starred, bytes int64
				if err := a.db.QueryRowContext(ctx, benchOldStatsSQL, mailboxID).Scan(&total, &unread, &starred, &bytes); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("new/%dmessages", n/1000), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := a.loadMailboxTotals(ctx, mailboxID); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func seedAttachmentTotals(tb testing.TB, messages, stride int) (*App, context.Context, string, int64) {
	tb.Helper()
	a, ctx, mailboxID := benchSeed(tb, messages)
	stopTestWorkers(a)
	// The second mailbox has one attachment, which must never enter these totals.
	// Even-numbered messages have two remote folder mappings each.
	for _, query := range []string{
		`INSERT INTO mailboxes(id, user_id, domain_id, address, local_part, display_name, password_hash, status, created_at, updated_at)
		 SELECT 'other-mb', user_id, domain_id, 'other@example.test', 'other', 'Other', password_hash, 'active', '', '' FROM mailboxes WHERE id=?`,
		`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,enabled,created_at,updated_at)
		 SELECT 'stats-remote',user_id,id,'Import','imap.example.test',993,'tls','remote','',0,'','' FROM mailboxes WHERE id=?`,
		`INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
		 SELECT 'stats-remote',remote.name,1,m.rowid,m.id,'','' FROM messages m
		 CROSS JOIN (SELECT 'INBOX' AS name UNION ALL SELECT 'Archive') remote
		 WHERE m.mailbox_id=? AND m.id LIKE 'bench-msg-%' AND CAST(substr(m.id,11) AS INTEGER)%2=0`,
	} {
		if _, err := a.db.ExecContext(ctx, query, mailboxID); err != nil {
			tb.Fatal(err)
		}
	}
	// Use an odd stride so half of the attachments are local for each density.
	if _, err := a.db.ExecContext(ctx, `INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at)
		 SELECT 'att-'||id,id,'note.txt','text/plain',42,'','' FROM messages
		 WHERE mailbox_id=? AND id LIKE 'bench-msg-%' AND CAST(substr(id,11) AS INTEGER)%?=0`, mailboxID, stride); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET mailbox_id='other-mb',folder_id=NULL WHERE id=?`, fmt.Sprintf("bench-msg-%d", stride)); err != nil {
		tb.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, "ANALYZE"); err != nil {
		tb.Fatal(err)
	}
	// Half the selected message numbers are odd. One of those is in other-mb.
	selected := (messages-1)/stride + 1
	return a, ctx, mailboxID, int64(selected/2 - 1)
}

func TestMailboxAttachmentTotalsExcludeImportsAndOtherMailboxes(t *testing.T) {
	a, ctx, mailboxID, _ := seedAttachmentTotals(t, 12, 1)
	const want = 5
	count, bytes, err := a.loadMailboxAttachmentTotals(ctx, mailboxID)
	if err != nil || count != want || bytes != 42*want {
		t.Fatalf("count=%d bytes=%d err=%v, want %d/%d", count, bytes, err, want, 42*want)
	}
	count, bytes, err = a.loadMailboxAttachmentTotals(ctx, "missing-mailbox")
	if err != nil || count != 0 || bytes != 0 {
		t.Fatalf("empty totals count=%d bytes=%d err=%v", count, bytes, err)
	}
}

func BenchmarkMailboxAttachmentTotals(b *testing.B) {
	for _, tc := range []struct {
		name   string
		stride int
	}{{"sparse", 101}, {"dense", 1}} {
		b.Run(tc.name, func(b *testing.B) {
			a, ctx, mailboxID, want := seedAttachmentTotals(b, 8000, tc.stride)
			queries := countMailQueries(b, a)
			b.ReportAllocs()
			for b.Loop() {
				count, bytes, err := a.loadMailboxAttachmentTotals(ctx, mailboxID)
				if err != nil || count != want || bytes != 42*want {
					b.Fatalf("count=%d bytes=%d err=%v, want %d/%d", count, bytes, err, want, 42*want)
				}
			}
			b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
		})
	}
}

// 列表页每行都会读一段 body_text（用于服务端提取验证码）。这里量一下这段
// 截取本身的成本：8 KB × 30 行 vs 只读 64 字节。
const benchListPageSQL = `SELECT m.id,m.subject,m.snippet,substr(COALESCE(m.body_text,''),1,%s)
	FROM messages m WHERE m.mailbox_id=?
	ORDER BY m.received_at DESC,m.id DESC LIMIT 30`

func benchListPage(b *testing.B, limit string) {
	a, ctx, mailboxID := benchSeed(b, 10000)
	q := fmt.Sprintf(benchListPageSQL, limit)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		rows, err := a.db.QueryContext(ctx, q, mailboxID)
		if err != nil {
			b.Fatal(err)
		}
		for rows.Next() {
			var id, subject, snippet, body string
			if err := rows.Scan(&id, &subject, &snippet, &body); err != nil {
				b.Fatal(err)
			}
		}
		rows.Close()
	}
}

func BenchmarkMessageListPageBody8k(b *testing.B) { benchListPage(b, "8000") }
func BenchmarkMessageListPageBody64(b *testing.B) { benchListPage(b, "64") }

// 翻页时每次都会重跑 COUNT(*)（前端用 total 显示「第 x–y / N」）。量一下这条
// 计数在 1 万封时的成本，决定是否值得让第 2 页以后跳过它。
func BenchmarkMessageListCount(b *testing.B) {
	a, ctx, mailboxID := benchSeed(b, 10000)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		var n int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages m WHERE m.mailbox_id=?`, mailboxID).Scan(&n); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMessageListCountVariants(b *testing.B) {
	a, ctx, mailboxID := benchSeed(b, 10000)
	variants := map[string]string{
		"plain":      `SELECT COUNT(*) FROM messages m WHERE m.mailbox_id=?`,
		"index_hint": `SELECT COUNT(*) FROM messages m INDEXED BY idx_messages_mailbox_received_id WHERE m.mailbox_id=?`,
		"subquery":   `SELECT COUNT(*) FROM (SELECT 1 FROM messages INDEXED BY idx_messages_mailbox_received_id WHERE mailbox_id=?)`,
	}
	names := []string{"plain", "index_hint", "subquery"}
	for _, name := range names {
		q := variants[name]
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var n int
				if err := a.db.QueryRowContext(ctx, q, mailboxID).Scan(&n); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// 端到端热点：四个用户实际会打的接口。用 profile 决定改什么，而不是猜。
//
//	go test ./internal/app -run '^$' -bench BenchmarkHotEndpoints -benchtime 20x -cpuprofile /tmp/hot.prof
//	go tool pprof -top -nodecount=40 /tmp/hot.prof
func benchUser(tb testing.TB, a *App) *User {
	var uid string
	if err := a.db.QueryRow(`SELECT user_id FROM mailboxes ORDER BY created_at LIMIT 1`).Scan(&uid); err != nil {
		tb.Fatal(err)
	}
	return &User{ID: uid, Role: "admin", Email: "admin@blue-mail.local"}
}

func benchHandlerReq(tb testing.TB, user *User, target string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	return r.WithContext(context.WithValue(r.Context(), userContextKey, user))
}

func BenchmarkHotEndpoints(b *testing.B) {
	// BENCH_SEED_N 用来对齐生产规模（当前 173 封）与增长后的规模（5000+）。
	n := 5000
	if v := os.Getenv("BENCH_SEED_N"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			n = parsed
		}
	}
	a, ctx, mailboxID := benchSeed(b, n)
	user := benchUser(b, a)
	folders, err := a.loadMailFolderCounts(ctx, mailboxID, "", false)
	if err != nil {
		b.Fatal(err)
	}
	inboxID := folders[0].ID
	var msgID string
	if err := a.db.QueryRow(`SELECT id FROM messages WHERE mailbox_id=? AND folder_id=? AND is_read=1 ORDER BY received_at DESC LIMIT 1`, mailboxID, inboxID).Scan(&msgID); err != nil {
		b.Fatal(err)
	}

	b.Run("list", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			rec := httptest.NewRecorder()
			req := benchHandlerReq(b, user, "/api/mail/messages?mailboxId="+mailboxID+"&pageSize=30")
			a.handleMailMessages(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String()[:min(200, rec.Body.Len())])
			}
		}
	})
	b.Run("stats_summary", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			rec := httptest.NewRecorder()
			req := benchHandlerReq(b, user, "/api/me/stats/summary?mailboxId="+mailboxID)
			a.handleMailStatsSummary(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status=%d", rec.Code)
			}
		}
	})
	b.Run("folders", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			rec := httptest.NewRecorder()
			req := benchHandlerReq(b, user, "/api/mail/folders?mailboxId="+mailboxID)
			a.handleMailFolders(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status=%d", rec.Code)
			}
		}
	})
	b.Run("stats", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			rec := httptest.NewRecorder()
			req := benchHandlerReq(b, user, "/api/mail/stats?mailboxId="+mailboxID)
			a.handleMailStats(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status=%d", rec.Code)
			}
		}
	})
	b.Run("open", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			rec := httptest.NewRecorder()
			req := withChiParam(benchHandlerReq(b, user, "/api/mail/messages/"+msgID), "id", msgID)
			a.handleMailMessage(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("status=%d", rec.Code)
			}
		}
	})
}

// 同一份数据、同一进程里 A/B 一个覆盖索引：先无索引、再建、再删，三段都测，
// 用第 1 段和第 3 段的差值估计预热漂移。VM 噪声大，跨进程比较不可信。
func BenchmarkStatsIndexAB(b *testing.B) {
	a, ctx, mailboxID := benchSeed(b, 5000)
	user := benchUser(b, a)
	call := func() {
		rec := httptest.NewRecorder()
		a.handleMailStats(rec, benchHandlerReq(b, user, "/api/mail/stats?mailboxId="+mailboxID))
		if rec.Code != http.StatusOK {
			b.Fatalf("status=%d", rec.Code)
		}
	}
	phase := func(name string) {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				call()
			}
		})
	}
	if _, err := a.db.ExecContext(ctx, `DROP INDEX idx_messages_mailbox_usage`); err != nil {
		b.Fatal(err)
	}
	phase("1_no_index")
	if _, err := a.db.ExecContext(ctx, mailboxUsageIndex); err != nil {
		b.Fatal(err)
	}
	phase("2_with_index")
	if _, err := a.db.ExecContext(ctx, `DROP INDEX idx_messages_mailbox_usage`); err != nil {
		b.Fatal(err)
	}
	phase("3_no_index_again")
}

// 对照纯本地邮箱与一半邮件各有两条外部映射的邮箱，分别测量三个独立入口。
func BenchmarkMailboxAggregates(b *testing.B) {
	for _, source := range []string{"local", "mixed"} {
		b.Run(source, func(b *testing.B) {
			var a *App
			var ctx context.Context
			var mb string
			if source == "mixed" {
				a, ctx, mb, _ = seedAttachmentTotals(b, 8000, 101)
			} else {
				a, ctx, mb = benchSeed(b, 8000)
			}
			queries := countMailQueries(b, a)
			for _, view := range []string{"totals", "breakdown", "sidebar"} {
				b.Run(view, func(b *testing.B) {
					queries.Store(0)
					for b.Loop() {
						var err error
						switch view {
						case "totals":
							_, err = a.loadMailboxTotals(ctx, mb)
						case "breakdown":
							_, err = a.loadFolderBreakdown(ctx, mb)
						case "sidebar":
							_, err = a.loadMailFolderCounts(ctx, mb, "", false)
						}
						if err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
				})
			}
		})
	}
}

func TestMailboxTotalsMixedSources(t *testing.T) {
	a, ctx, mb, _ := seedAttachmentTotals(t, 12, 1)
	if _, err := a.db.ExecContext(ctx, "DELETE FROM messages WHERE id NOT LIKE 'bench-msg-%'"); err != nil {
		t.Fatal(err)
	}
	// 0、11 有星标，0 是导入件。1 属于另一邮箱。本地剩 3、5、7、9、11。
	queries := countMailQueries(t, a)
	check := func(id string, want mailboxTotals) {
		t.Helper()
		queries.Store(0)
		got, err := a.loadMailboxTotals(ctx, id)
		if err != nil || got != want || queries.Load() != 1 {
			t.Fatalf("mailbox=%s got=%+v want=%+v queries=%d err=%v", id, got, want, queries.Load(), err)
		}
	}
	check(mb, mailboxTotals{TotalMessages: 5, UnreadMessages: 3, StarredMessages: 2, StorageBytes: 5 * 2048})
	check("other-mb", mailboxTotals{TotalMessages: 1, UnreadMessages: 1, StorageBytes: 2048})
	check("missing", mailboxTotals{})
	if _, err := a.db.ExecContext(ctx, "DELETE FROM messages WHERE mailbox_id=? AND CAST(substr(id,11) AS INTEGER)%2=1", mb); err != nil {
		t.Fatal(err)
	}
	check(mb, mailboxTotals{StarredMessages: 1})
}

func TestMailboxStatsFolderSources(t *testing.T) {
	a, ctx, mb, _ := seedAttachmentTotals(t, 12, 1)
	// 本地和重复映射各占一个目录。单独保留空目录，核对两处 UI 数字一致。
	for _, name := range []string{"Local", "Imported", "Empty"} {
		id, err := a.ensureFolder(ctx, mb, name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "Empty" {
			continue
		}
		if _, err := a.db.ExecContext(ctx, "UPDATE messages SET folder_id=? WHERE mailbox_id=? AND id LIKE 'bench-msg-%' AND CAST(substr(id,11) AS INTEGER)%2=?", id, mb, name == "Local"); err != nil {
			t.Fatal(err)
		}
	}
	queries := countMailQueries(t, a)
	folders, err := a.loadMailFolderCounts(ctx, mb, "", false)
	if err != nil {
		t.Fatal(err)
	}
	breakdown, err := a.loadFolderBreakdown(ctx, mb)
	if err != nil {
		t.Fatal(err)
	}
	if queries.Load() != 2 {
		t.Fatalf("got %d queries, want 2", queries.Load())
	}
	for _, tc := range []struct {
		name          string
		total, unread int
	}{{"Local", 5, 3}, {"Imported", 0, 0}, {"Empty", 0, 0}} {
		var sidebar, stats int
		for _, f := range folders {
			if f.Name == tc.name {
				sidebar++
				if f.TotalCount != tc.total || f.UnreadCount != tc.unread {
					t.Errorf("sidebar: %+v", f)
				}
			}
		}
		for _, f := range breakdown {
			if f.Folder == tc.name {
				stats++
				if f.Count != int64(tc.total) || f.Unread != int64(tc.unread) || f.Bytes != int64(tc.total*2048) {
					t.Errorf("breakdown: %+v", f)
				}
			}
		}
		if sidebar != 1 || stats != 1 {
			t.Errorf("folder %s appears %d/%d times", tc.name, sidebar, stats)
		}
	}
}

func BenchmarkLocalFolderPage(b *testing.B) {
	for _, source := range []string{"local", "mixed"} {
		b.Run(source, func(b *testing.B) {
			const size = 8000
			var a *App
			var mb string
			want := size
			if source == "local" {
				a, _, mb = benchSeed(b, size)
			} else {
				a, _, mb, _ = seedAttachmentTotals(b, size, 101)
				want = size/2 - 1
			}
			stopTestWorkers(a)
			folder, err := a.ensureFolder(b.Context(), mb, "large")
			if err != nil {
				b.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET folder_id=? WHERE mailbox_id=? AND id LIKE 'bench-msg-%'", folder, mb); err != nil {
				b.Fatal(err)
			}
			if _, err := a.db.Exec("ANALYZE"); err != nil {
				b.Fatal(err)
			}
			user := benchUser(b, a)
			req := benchHandlerReq(b, user, "/api/mail/messages?mailboxId="+mb+"&folder=large")
			queries := countMailQueries(b, a)
			b.Run("page", func(b *testing.B) {
				queries.Store(0)
				var rec *httptest.ResponseRecorder
				for b.Loop() {
					rec = httptest.NewRecorder()
					a.handleMailMessages(rec, req)
					if rec.Code != 200 {
						b.Fatal(rec.Code)
					}
				}
				var page mailMessagePage
				if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || page.TotalCount != want || len(page.Items) != mailMessagesPageSize || page.NextCursor == "" {
					b.Fatalf("total=%d want=%d size=%d err=%v", page.TotalCount, want, len(page.Items), err)
				}
				b.ReportMetric(float64(queries.Load())/float64(b.N), "queries/op")
			})
			for _, tc := range []struct{ name, pred string }{
				{"exists", "NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)"},
				{"indexed", localListMessageSQLite},
			} {
				b.Run(tc.name, func(b *testing.B) {
					for b.Loop() {
						var n int
						if err := a.db.QueryRow("SELECT COUNT(*) FROM messages m WHERE m.mailbox_id=? AND m.folder_id=? AND "+tc.pred, mb, folder).Scan(&n); err != nil || n != want {
							b.Fatalf("count=%d want=%d err=%v", n, want, err)
						}
					}
				})
			}
		})
	}
}

func TestLocalListSkipsRepeatedImportLookups(t *testing.T) {
	a, ctx, mb, _ := seedAttachmentTotals(t, 80, 1)
	for _, clause := range []string{localListMessageSQLite, a.localStatsMessageSQL()} {
		plan := messageSearchPlan(t, a, mb, " AND "+clause, nil)
		if strings.Contains(plan, "CORRELATED") || !strings.Contains(plan, "FOR IN-OPERATOR") {
			t.Fatal(plan)
		}
	}
	// Repeated mappings, one message belonging to another mailbox, and a remote
	// message without a local copy must not affect this folder's total.
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,local_message_id,created_at,updated_at)
 VALUES ('stats-remote','other',1,1,'','','')`); err != nil {
		t.Fatal(err)
	}
	user := benchUser(t, a)
	for _, tc := range []struct {
		name  string
		total int
	}{{"mixed", 39}, {"local", 79}} {
		if tc.name == "local" {
			if _, err := a.db.Exec("DELETE FROM external_imap_messages"); err != nil {
				t.Fatal(err)
			}
		}
		req := benchHandlerReq(t, user, "/api/mail/messages?limit=20")
		rec := httptest.NewRecorder()
		a.respondMailMessageList(rec, req, nil, "m.mailbox_id=? AND m.id LIKE 'bench-msg-%'", []any{mb})
		var page mailMessagePage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.TotalCount != tc.total || len(page.Items) != 20 || page.NextCursor == "" {
			t.Fatalf("%s code=%d total=%d size=%d err=%v", tc.name, rec.Code, page.TotalCount, len(page.Items), err)
		}
		for i, item := range page.Items {
			step := 1
			if tc.name == "mixed" {
				step = 2
			}
			if item.ID != fmt.Sprintf("bench-msg-%d", 79-step*i) {
				t.Fatalf("%s item %d=%s", tc.name, i, item.ID)
			}
		}
	}
}
