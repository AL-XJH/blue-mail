package app

import (
	"net/http/httptest"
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
