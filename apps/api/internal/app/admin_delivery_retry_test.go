package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 管理端「投递队列 → 重试」以前直接 UPDATE，绕过了 webmail/OpenAPI 的
// 两条守卫：结果未知的行重试会重复投递；报文已清理的行重试会发空信。
func TestAdminDeliveryQueueRetryHonorsResendGuards(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := &testClient{t: t, server: ts}
	if code := admin.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
	insert := func(id, lastError, payload string) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO send_queue(id,user_id,mailbox_id,sent_message_id,message_id,source,mail_from,header_from,recipients_json,mime_base64,status,attempt_count,max_attempts,next_attempt_at,created_at,updated_at,last_error)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, user.ID, mailbox.ID, "", "", sendSourceWebmail, mailbox.Address, mailbox.Address,
			`["someone@example.test"]`, payload, sendQueueStatusFailed, 1, 5, now, now, now, lastError); err != nil {
			t.Fatal(err)
		}
	}
	insert("snd_unknown_outcome", "smtp: delivery outcome unknown: EOF", "cmF3")
	insert("snd_pruned_payload", "relay rejected", "")

	for _, tc := range []struct {
		id   string
		want int
	}{
		{"snd_unknown_outcome", http.StatusConflict},
		{"snd_pruned_payload", http.StatusConflict},
	} {
		if code := admin.do("POST", "/api/admin/delivery-queue/send/"+tc.id+"/retry", nil, nil); code != tc.want {
			t.Fatalf("%s retry code=%d, want %d", tc.id, code, tc.want)
		}
		var status, lastError, payload string
		if err := a.db.QueryRow(`SELECT status,last_error,mime_base64 FROM send_queue WHERE id=?`, tc.id).Scan(&status, &lastError, &payload); err != nil {
			t.Fatal(err)
		}
		if status != sendQueueStatusFailed {
			t.Fatalf("%s status=%q after refused retry, want failed", tc.id, status)
		}
		if tc.id == "snd_unknown_outcome" && lastError != "smtp: delivery outcome unknown: EOF" {
			t.Fatalf("unknown-outcome row error changed to %q", lastError)
		}
	}
}
