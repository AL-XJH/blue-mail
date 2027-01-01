package app

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"testing"
)

func TestMailboxStorageQuotaInputBounds(t *testing.T) {
	a, admin, _, owner, domain := setupQuotaTest(t)
	openAdmin := &testClient{t: t, server: admin.server, bearer: createTestAPIToken(t, admin, "storage-quota-bounds")}
	const largestMB = int64(math.MaxInt64 / (1 << 20))
	for route, path := range []string{"/api/admin/mailboxes", "/api/open/mailboxes", "/api/open/v1/mailboxes"} {
		t.Run(path, func(t *testing.T) {
			client := admin
			if route != 0 {
				client = openAdmin
			}
			payload := func(local string, quota int64) map[string]any {
				return map[string]any{"domainId": domain.ID, "userId": owner.ID, "localPart": local,
					"password": "Password123!", "displayName": "Quota boundary", "quotaMb": quota}
			}
			var mailbox Mailbox
			if code := client.do("POST", path, payload(fmt.Sprintf("maximum%d", route), largestMB), &mailbox); code != http.StatusCreated {
				t.Fatalf("create at maximum status=%d, want 201", code)
			}
			for _, quota := range []int64{1, largestMB} {
				var updated Mailbox
				if code := client.do("POST", path+"/"+mailbox.ID, map[string]any{"quotaMb": quota}, &updated); code != http.StatusOK || int64(updated.QuotaMB) != quota {
					t.Fatalf("update quota=%d status=%d stored=%d", quota, code, updated.QuotaMB)
				}
			}
			type state struct {
				quota         int64
				name, updated string
			}
			load := func() state {
				t.Helper()
				var s state
				if err := a.db.QueryRow("SELECT quota_mb,display_name,updated_at FROM mailboxes WHERE id=?", mailbox.ID).Scan(&s.quota, &s.name, &s.updated); err != nil {
					t.Fatal(err)
				}
				return s
			}
			for i, quota := range []int64{largestMB + 1, math.MaxInt64, -1} {
				local := fmt.Sprintf("invalid%d-%d", route, i)
				if code := client.do("POST", path, payload(local, quota), nil); code != http.StatusBadRequest {
					t.Errorf("create quota=%d status=%d, want 400", quota, code)
				}
				var count int
				if err := a.db.QueryRow("SELECT COUNT(*) FROM mailboxes WHERE domain_id=? AND local_part=?", domain.ID, local).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Errorf("create quota=%d persisted %d mailboxes", quota, count)
				}
				before := load()
				if code := client.do("POST", path+"/"+mailbox.ID, map[string]any{"quotaMb": quota, "displayName": "Rejected change"}, nil); code != http.StatusBadRequest {
					t.Errorf("update quota=%d status=%d, want 400", quota, code)
				}
				if after := load(); after != before {
					t.Errorf("rejected quota=%d changed mailbox: before=%+v after=%+v", quota, before, after)
				}
			}
		})
	}
}

func TestMailboxStorageQuotaLegacyValues(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	clearMailboxMessagesForTest(t, a, mailboxID)
	user, _ := defaultAdminUserAndMailbox(t, a)
	_, message, _ := insertInboxMessage(t, a, ctx, mailboxID, "<quota-initial@example.test>", false)
	queries := countMailQueries(t, a)
	const largestMB = int64(math.MaxInt64 / (1 << 20))
	for i, quota := range []int64{largestMB, largestMB + 1, math.MaxInt64} {
		t.Run(fmt.Sprint(quota), func(t *testing.T) {
			if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=? WHERE id=?", quota, mailboxID); err != nil {
				t.Fatal(err)
			}
			wantBytes := int64(math.MaxInt64)
			if quota == largestMB {
				wantBytes = largestMB * (1 << 20)
			}
			queries.Store(0)
			err := a.ensureMailboxQuotaAvailable(ctx, a.db, mailboxID, 1024)
			if err != nil || queries.Load() != 1 {
				t.Errorf("normal message quota check: err=%v SQL=%d, want nil and 1", err, queries.Load())
			}
			if inUse := a.db.Stats().InUse; inUse != 0 {
				t.Errorf("quota check retained %d database connections", inUse)
			}
			summary, err := a.mailStatsSummary(ctx, user.ID, mailboxID)
			if err != nil || summary.QuotaBytes != wantBytes || summary.QuotaUsedPct <= 0 {
				t.Errorf("summary quota=%d percent=%g err=%v, want quota=%d and positive usage", summary.QuotaBytes, summary.QuotaUsedPct, err, wantBytes)
			}
			full, err := a.mailStats(ctx, a.db, user.ID, mailboxID)
			if err != nil || full.QuotaBytes != wantBytes || full.QuotaUsedPct != summary.QuotaUsedPct {
				t.Errorf("full stats quota=%d percent=%g err=%v, want quota=%d and matching summary", full.QuotaBytes, full.QuotaUsedPct, err, wantBytes)
			}
			message.MessageUID = newID("uid")
			message.MessageID = fmt.Sprintf("<quota-legacy-%d@example.test>", i)
			id, err := a.insertMessage(ctx, message, nil)
			if err != nil {
				t.Errorf("store normal message with legacy quota: %v", err)
			} else {
				var bytes int64
				if err := a.db.QueryRow("SELECT size_bytes FROM messages WHERE id=?", id).Scan(&bytes); err != nil || bytes <= 0 {
					t.Errorf("stored message bytes=%d err=%v", bytes, err)
				}
			}
		})
	}
}

func TestMailboxStorageQuotaByteBoundary(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	clearMailboxMessagesForTest(t, a, mailboxID)
	id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<quota-boundary@example.test>", false)
	for _, quota := range []int64{math.MaxInt64 / (1 << 20), math.MaxInt64} {
		limit := int64(math.MaxInt64)
		if quota == math.MaxInt64/(1<<20) {
			limit = quota * (1 << 20)
		}
		if _, err := a.db.Exec("UPDATE mailboxes SET quota_mb=? WHERE id=?", quota, mailboxID); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			used, add int64
			exceeded  bool
		}{
			{limit - 2, 1, false},
			{limit - 2, 2, false},
			{limit - 2, 3, true},
			{limit - 2, math.MaxInt64, true},
			{limit, 1, true},
			{limit, math.MaxInt64, true},
			{math.MaxInt64, 1, true},
			{math.MaxInt64, math.MaxInt64, true},
		} {
			if _, err := a.db.Exec("UPDATE messages SET size_bytes=? WHERE id=?", tc.used, id); err != nil {
				t.Fatal(err)
			}
			err := a.ensureMailboxQuotaAvailable(ctx, a.db, mailboxID, tc.add)
			if (tc.exceeded && !errors.Is(err, errMailboxQuotaExceeded)) || (!tc.exceeded && err != nil) {
				t.Errorf("quota=%d used=%d add=%d err=%v, want exceeded=%t", quota, tc.used, tc.add, err, tc.exceeded)
			}
		}
	}
}
