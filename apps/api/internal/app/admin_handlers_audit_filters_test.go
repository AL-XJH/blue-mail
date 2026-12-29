package app

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAdminSendAuditTraceQueueAndAddresses(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const path = "/api/admin/send-audit?"
	const target = "O'Brien!%_&Team@example.org"
	const queue = "queue-archived"
	insert := func(id, queueID, source, event, status, recipient, detail string) {
		t.Helper()
		_, err := a.db.Exec("INSERT INTO send_audit_events(id,queue_id,user_id,mailbox_id,sent_message_id,source,event,status,mail_from,header_from,recipients_json,error,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)", id, queueID, box.UserID, box.ID, "copy-"+queueID, source, event, status, "bounce@example.org", "sender@example.org", jsonEncode([]string{"first@example.org", recipient}), detail, "2026-02-01T10:11:12Z")
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("a", queue, sendSourceRuleForward, sendAuditQueued, sendQueueStatusQueued, target, "")
	insert("b", queue, ruleForwardSource("example"), sendAuditRetry, sendQueueStatusFailed, target, "temporary")
	insert("c", queue, ruleForwardSource("example"), sendAuditDelivered, sendQueueStatusDelivered, target, "")
	insert("d", "other", sendSourceOpenAPI, sendAuditFailed, sendQueueStatusFailed, "different"+target, "error")
	insert("e", "other", sendSourceSubmission, sendAuditQueued, sendQueueStatusQueued, "o'brien!XX&team@example.org", "")
	for _, tc := range []struct{ query, ids string }{
		{"queueId=" + queue, "cba"}, {"queueId=" + queue + "&source=rule_forward&event=retry&status=failed&hasError=true", "b"},
		{"status=failed", "db"}, {"source=rule_forward&hasError=false", "ca"}, {"source=open_api", "d"}, {"source=submission", "e"},
		{"recipient=" + url.QueryEscape(strings.ToUpper(target)), "cba"}, {"recipient=first@example.org&source=all", "edcba"}, {"recipient=team@example.org", ""},
		{"sender=SENDER@example.org&messageId=copy-other", "ed"}, {"sender=bounce@example.org&status=queued", "ea"}, {"sender=other@example.org", ""},
	} {
		out := getSendAuditPage(t, client, path+tc.query)
		got := ""
		for _, event := range out.Items {
			got += event.ID
		}
		if got != tc.ids {
			t.Fatalf("query=%q ids=%q want=%q", tc.query, got, tc.ids)
		}
	}
	for _, query := range []string{"queueId=" + queue, "recipient=" + url.QueryEscape(target), "messageId=copy-" + queue + "&sender=sender@example.org"} {
		first := getSendAuditPage(t, client, path+query+"&limit=2")
		assertSendAuditIDs(t, first.Items, []string{"c", "b"})
		assertStableSendAuditCursor(t, first.NextCursor)
		last := getSendAuditPage(t, client, path+query+"&limit=2&cursor="+url.QueryEscape(first.NextCursor))
		assertSendAuditIDs(t, last.Items, []string{"a"})
		if last.NextCursor != "" {
			t.Fatal("unexpected next cursor")
		}
	}
}

func TestAdminSendAuditFilterValidation(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const path = "/api/admin/send-audit?"
	insertAuditPaginationEvents(t, a, box.ID, sendAuditFailed, time.Now().UTC(), 1)
	for _, q := range []string{"source=other", "source=webmail&source=open_api", "status=waiting", "queueId=%00", "queueId=" + strings.Repeat("x", 65), "hasError=1", "sender=bad", "recipient=bad", "recipient=a@example.org%2Cb@example.org", "limit=0", "limit=101", "from=2026-02-03&to=2026-02-02", "event=failed&event=queued", "limit=1&limit=2", "limit=1;source=webmail"} {
		if status := client.do("GET", path+q, nil, nil); status != 400 {
			t.Fatalf("%s status=%d", q, status)
		}
	}
}

func TestAdminSendAuditDomainsAndErrorText(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const path = "/api/admin/send-audit?"
	const detail = "451 Rate limit 50%_! retry"
	// Deliberately keep no corresponding queue entries. Domain searches must
	// continue to work across queue retention and multiple recipients.
	for _, row := range []struct{ id, from, header, recipient, detail, stamp string }{
		{"a", "bounce@sender.test", "from@brand.test", "person@DEST.TEST", detail, "2026-01-01T00:00:00Z"},
		{"b", "bounce@brand.test", "from@sender.test", "person@dest.test", detail, "2026-01-01T00:00:00.02Z"},
		{"c", "bounce@sub.sender.test", "from@sender.test.other", "person@sub.dest.test", detail, "2026-01-01T00:00:00.1Z"},
		{"d", "bounce@notsender.test", "from@other.test", "person@dest.test.other", "451 Rate limit 500X! retry", "2026-01-01T00:00:00.12Z"},
		{"e", "bounce@sender.test", "from@sender.test", "person@notdest.test", "配额不足", "2026-01-01T00:00:01Z"},
	} {
		recipients := jsonEncode([]string{"first@another.test", row.recipient, "third@another.test"})
		if _, err := a.db.Exec("INSERT INTO send_audit_events(id,queue_id,mailbox_id,source,event,status,mail_from,header_from,recipients_json,error,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", row.id, "gone", box.ID, sendSourceWebmail, sendAuditFailed, sendQueueStatusFailed, row.from, row.header, recipients, row.detail, row.stamp); err != nil {
			t.Fatal(err)
		}
	}
	const combined = "senderDomain=SENDER.TEST.&recipientDomain=DEST.TEST&status=failed&errorContains=rate+LIMIT+50%25_!"
	for _, tc := range []struct{ query, want string }{
		{"senderDomain=sender.test", "eba"}, {"senderDomain=brand.test", "ba"}, {"recipientDomain=dest.test", "ba"},
		{"recipientDomain=another.test", "edcba"}, {"recipientDomain=sub.dest.test", "c"}, {"errorContains=50%25_!", "cba"},
		{"errorContains=" + url.QueryEscape("配额"), "e"}, {"errorContains=451&hasError=false", ""}, {combined, "ba"}, {combined + "&queueId=gone", "ba"},
	} {
		out := getSendAuditPage(t, client, path+tc.query)
		got := ""
		for _, event := range out.Items {
			got += event.ID
		}
		if got != tc.want {
			t.Fatalf("%q got %q want %q", tc.query, got, tc.want)
		}
	}
	first := getSendAuditPage(t, client, path+combined+"&limit=1")
	assertSendAuditIDs(t, first.Items, []string{"b"})
	assertStableSendAuditCursor(t, first.NextCursor)
	last := getSendAuditPage(t, client, path+combined+"&limit=1&cursor="+url.QueryEscape(first.NextCursor))
	assertSendAuditIDs(t, last.Items, []string{"a"})
	if last.NextCursor != "" {
		t.Fatal("unexpected third page")
	}
	for _, query := range []string{"recipientDomain=*.test", "senderDomain=user@sender.test", "senderDomain=-bad.test", "recipientDomain=a..b", "recipientDomain=%0Adest.test", "senderDomain=a&senderDomain=b", "recipientDomain=a&recipientDomain=b", "errorContains=foo&errorContains=bar", "errorContains=%0A", "errorContains=%00", "errorContains=" + strings.Repeat("x", 201)} {
		if code := client.do("GET", path+query, nil, nil); code != 400 {
			t.Fatalf("%s status=%d", query, code)
		}
	}
}

func TestAdminSendAuditRejectsUnrepresentableUTCBounds(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	const path = "/api/admin/send-audit?"
	insertAuditPaginationEvents(t, a, box.ID, sendAuditQueued, time.Now().UTC(), 1)
	for _, query := range []string{
		"from=9999-12-31T23:59:59-01:00",
		"to=0000-01-01T00:00:00%2B01:00",
		"cursor=" + base64.RawURLEncoding.EncodeToString([]byte(jsonEncode(sendQueueCursor{CreatedAt: "9999-12-31T23:59:59-01:00", ID: "row"}))),
	} {
		if code := client.do("GET", path+query+"&includeSummary=true", nil, nil); code != 400 {
			t.Errorf("invalid time query returned %d for %s", code, query)
		}
	}
	page := getSendAuditPage(t, client, path+"from=0000-01-01&to=9999-12-31T23:59:59%2B01:00")
	if len(page.Items) != 1 {
		t.Fatalf("valid range returned %d events", len(page.Items))
	}
}
