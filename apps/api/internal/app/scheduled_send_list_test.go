package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 待发送列表上限 200，而失败行没有清理任务；只按 send_at 排序时，200 条
// 历史失败会把自己之后才排期的任务整段挤出窗口，用户看不到也取消不了。
func TestScheduledSendFailedRowsDoNotStarvePendingList(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	now := a.now().UTC()
	insert := func(id, status string, sendAt time.Time, payload string) {
		t.Helper()
		if _, err := a.db.Exec(`INSERT INTO scheduled_sends(id,user_id,mailbox_id,payload_json,send_at,status,error,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, id, user.ID, mailbox.ID, payload, sendAt.Format(time.RFC3339Nano), status, "boom", now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	for i := 0; i < 200; i++ {
		insert(fmt.Sprintf("sched-failed-%03d", i), "failed", now.Add(-time.Duration(200-i)*time.Hour), "")
	}
	insert("sched-pending", "pending", now.Add(2*time.Hour), `{"subject":"仍在排期的信","to":["rcpt@example.test"],"text":"body"}`)

	var listed struct {
		Items []ScheduledSend `json:"items"`
	}
	if code := client.do("GET", "/api/mail/scheduled-sends", nil, &listed); code != http.StatusOK {
		t.Fatalf("list code=%d", code)
	}
	if len(listed.Items) != 200 {
		t.Fatalf("items=%d, want the 200-row window", len(listed.Items))
	}
	if listed.Items[0].ID != "sched-pending" {
		t.Fatalf("first item=%q, want the pending schedule to stay visible", listed.Items[0].ID)
	}
	if listed.Items[0].Status != "pending" || listed.Items[0].Subject != "仍在排期的信" {
		t.Fatalf("pending row lost its preview: %+v", listed.Items[0])
	}
}
