package app

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 外部邮箱账户顺序必须能持久化，且只能保存当前用户自己的账户。
func TestExternalIMAPAccountOrderPersists(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPEnabled = true })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format(time.RFC3339Nano)
	for _, account := range []struct{ id, name string }{
		{"ximap_order_a", "Alpha"},
		{"ximap_order_b", "Beta"},
	} {
		if _, err := a.db.Exec(`INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, account.id, mailbox.UserID, mailbox.ID, account.name, "imap.example.test", 993, externalIMAPTLS, account.name+"@example.test", "ciphertext", externalIMAPStorageLocal, 1, 1, "idle", now, now); err != nil {
			t.Fatal(err)
		}
	}
	var ok map[string]any
	if code := admin.do("POST", "/api/me/external-imap-account-order", map[string]any{
		"accountIds": []string{"ximap_order_b", "ximap_order_a"},
	}, &ok); code != 200 {
		t.Fatalf("set order code=%d body=%v", code, ok)
	}
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if code := admin.do("GET", "/api/mail/external-accounts", nil, &list); code != 200 {
		t.Fatalf("list code=%d", code)
	}
	if len(list.Items) != 2 || list.Items[0].ID != "ximap_order_b" || list.Items[1].ID != "ximap_order_a" {
		t.Fatalf("unexpected order: %+v", list.Items)
	}
}

func saveTestIMAPAccountOrder(tb testing.TB, a *App, userID, body string) int {
	tb.Helper()
	ctx := context.WithValue(tb.Context(), userContextKey, &User{ID: userID})
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/me/external-imap-account-order", strings.NewReader(body))
	rec := httptest.NewRecorder()
	a.handleSetExternalIMAPAccountOrder(rec, req)
	return rec.Code
}

func BenchmarkExternalIMAPAccountOrder(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	seedExternalIMAPPoll(b, a, 200)
	var owner string
	if err := a.db.QueryRow("SELECT user_id FROM external_imap_accounts LIMIT 1").Scan(&owner); err != nil {
		b.Fatal(err)
	}
	ids := make([]string, 200)
	for i := range ids {
		ids[i] = fmt.Sprintf("poll-%05d", 200-i)
	}
	body := jsonEncode(map[string]any{"accountIds": ids})
	calls.Store(0)
	for b.Loop() {
		if code := saveTestIMAPAccountOrder(b, a, owner, body); code != 200 {
			b.Fatalf("save order: %d", code)
		}
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_account_order WHERE position=200-CAST(substr(account_id,6) AS INTEGER)").Scan(&n); err != nil || n != 200 {
		b.Fatalf("ordered=%d err=%v", n, err)
	}
}

func TestExternalIMAPAccountOrderBatchAtomic(t *testing.T) {
	a := newTestApp(t)
	calls := countDeliverySQL(t, a)
	seedExternalIMAPPoll(t, a, 3)
	user, _ := defaultAdminUserAndMailbox(t, a)
	save := func(body string, wantCode int, wantSQL int64, want string) {
		t.Helper()
		calls.Store(0)
		if code := saveTestIMAPAccountOrder(t, a, user.ID, body); code != wantCode || calls.Load() != wantSQL {
			t.Fatalf("code=%d SQL=%d", code, calls.Load())
		}
		var order string
		if err := a.db.QueryRow(`SELECT COALESCE(group_concat(account_id,','),'') FROM (SELECT account_id FROM external_imap_account_order WHERE user_id=? ORDER BY position)`, user.ID).Scan(&order); err != nil || order != want {
			t.Fatalf("order=%q want %q err=%v", order, want, err)
		}
	}
	const initial = "poll-00002,poll-00001"
	save(`{"accountIds":[" poll-00002 ","missing","poll-00001","poll-00002"]}`, 200, 3, initial)
	if _, err := a.db.Exec(`CREATE TRIGGER reject_order BEFORE INSERT ON external_imap_account_order WHEN NEW.position=1 BEGIN SELECT RAISE(ABORT,'save failed'); END`); err != nil {
		t.Fatal(err)
	}
	save(`{"accountIds":["poll-00003","poll-00001"]}`, 500, 3, initial)
	save(`{"accountIds":[]}`, 200, 2, "")
}
