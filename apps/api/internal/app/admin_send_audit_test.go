package app

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAdminSendAuditHistoricalQueueFilters(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	now := time.Date(2026, 4, 5, 7, 0, 0, 0, time.UTC)
	for i, row := range []struct{ id, queue, source, event, status, reason string }{
		{"one", "removed", "rule_forward:abcd", "retry", "queued", "interrupted"},
		{"two", "removed", "rule_forward", "retry", "queued", "temporary error"},
		{"three", "removed", "rule_forward:abcd", "retry", "queued", ""},
		{"four", "removed", "rule_forward:abcd", "failed", "failed", "failure"},
		{"five", "removed", "ruleXforward:abc", "retry", "queued", "failure"},
		{"six", "another", "rule_forward:xyz", "retry", "queued", "interrupted"},
		{"seven", "api", "open_api", "delivered", "delivered", ""},
	} {
		if _, err := a.db.Exec("INSERT INTO send_audit_events(id,queue_id,mailbox_id,source,event,status,error,created_at) VALUES(?,?,?,?,?,?,?,?)", row.id, row.queue, box.ID, row.source, row.event, row.status, row.reason, now.Add(time.Duration(i)*time.Nanosecond).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/admin/send-audit?"
	q := "queueId=removed&source=rule_forward&status=queued&hasError=true&event=retry&limit=1&mailboxId=" + url.QueryEscape(box.ID)
	first := getSendAuditPage(t, client, path+q)
	assertSendAuditIDs(t, first.Items, []string{"two"})
	assertStableSendAuditCursor(t, first.NextCursor)
	second := getSendAuditPage(t, client, path+q+"&cursor="+url.QueryEscape(first.NextCursor))
	assertSendAuditIDs(t, second.Items, []string{"one"})
	if second.NextCursor != "" {
		t.Fatal("unexpected third page")
	}
	for filter, want := range map[string][]string{
		"source=rule_forward&hasError=false":           {"three"},
		"source=rule_forward&status=failed":            {"four"},
		"source=open_api&status=delivered":             {"seven"},
		"queueId=another":                              {"six"},
		"source=rule_forward&queueId=removed&cursor=1": {"three", "two", "one"},
	} {
		assertSendAuditIDs(t, getSendAuditPage(t, client, path+filter).Items, want)
	}
	for _, q := range []string{"limit=0", "limit=101", "limit=1&limit=2", "queueId=", "queueId=" + strings.Repeat("a", 65), "queueId=a&queueId=b", "source=bad", "status=bad", "hasError=0", "from=2026-04-06&to=2026-04-05", "event=failed&event=queued", "queueId=bad%00"} {
		if code := client.do("GET", path+q, nil, nil); code != 400 {
			t.Errorf("%s code=%d", q, code)
		}
	}
}
