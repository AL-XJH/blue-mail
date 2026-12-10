package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// after/before 是字符串比较：received_at 用 RFC3339Nano，带小数秒时 "….250Z"
// 在字典序上小于 "…00Z"（'.' < 'Z'），整点后的第一秒会被 after 漏掉、被 before
// 误收。边界必须写成带小数位的同一形态。
func TestMessageListDateFiltersIncludeFractionalMidnight(t *testing.T) {
	a := newTestApp(t)
	mailboxID := adminMailboxIDForTest(t, a)
	ctx := context.Background()
	makeMessage := func(uid, received string) string {
		t.Helper()
		id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<"+uid+"@example.test>", true)
		if _, err := a.db.ExecContext(ctx, `UPDATE messages SET received_at=? WHERE id=?`, received, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	previousDay := makeMessage("date-previous", "2026-11-28T23:59:59.999Z")
	exactMidnight := makeMessage("date-midnight", "2026-11-29T00:00:00Z")
	fractionalMidnight := makeMessage("date-fractional", "2026-11-29T00:00:00.250Z")

	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	list := func(query string) map[string]struct{} {
		t.Helper()
		var response struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if code := client.do("GET", "/api/mail/messages?mailboxId="+mailboxID+"&pageSize=50&"+query, nil, &response); code != http.StatusOK {
			t.Fatalf("list %s code=%d", query, code)
		}
		ids := map[string]struct{}{}
		for _, item := range response.Items {
			ids[item.ID] = struct{}{}
		}
		return ids
	}

	after := list("after=2026-11-29")
	if _, ok := after[exactMidnight]; !ok {
		t.Fatalf("after=2026-11-29 漏掉整点邮件（命中 %v）", after)
	}
	if _, ok := after[fractionalMidnight]; !ok {
		t.Fatalf("after=2026-11-29 漏掉 00:00:00.250Z 的邮件（命中 %v）", after)
	}
	if _, ok := after[previousDay]; ok {
		t.Fatalf("after=2026-11-29 包含了前一天 23:59:59.999Z 的邮件")
	}

	before := list("before=2026-11-29")
	if _, ok := before[previousDay]; !ok {
		t.Fatalf("before=2026-11-29 漏掉前一天邮件（命中 %v）", before)
	}
	if _, ok := before[exactMidnight]; ok {
		t.Fatalf("before=2026-11-29 包含了当天 00:00:00Z 的邮件")
	}
	if _, ok := before[fractionalMidnight]; ok {
		t.Fatalf("before=2026-11-29 包含了当天 00:00:00.250Z 的邮件")
	}
}
