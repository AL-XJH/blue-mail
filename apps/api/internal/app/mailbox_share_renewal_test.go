package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// LQ-030：编辑共享时「不提交有效期」应保持原值，不能把已过期/已撤销的共享
// 静默改成永久；要恢复必须显式给一个新的有效期。
func TestMailboxShareRenewalRequiresNewExpiry(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	admin := loginAs(t, ts, "admin@blue-mail.local", "ChangeMe123!")
	domainID := mustDefaultDomainID(t, a)
	ownerMailbox := createTestMailbox(t, admin, domainID, "renew-owner", "Renew Owner", "Password123!", nil)
	targetMailbox := createTestMailbox(t, admin, domainID, "renew-target", "Renew Target", "Password123!", nil)
	owner := loginAs(t, ts, ownerMailbox.Address, "Password123!")

	var share MailboxShare
	if code := owner.do("POST", "/api/me/mailbox-shares", map[string]any{
		"mailboxId": ownerMailbox.ID, "sharedWithUserId": targetMailbox.UserID, "scope": "all",
		"folderIds": []string{}, "labelIds": []string{}, "includeStarred": false, "expiresInDays": 7,
	}, &share); code != http.StatusCreated {
		t.Fatalf("create share code=%d", code)
	}
	if share.ExpiresAt == nil {
		t.Fatal("share created without expiry")
	}
	version := share.Version

	keepPayload := func() map[string]any {
		return map[string]any{
			"scope": "all", "folderIds": []string{}, "labelIds": []string{},
			"includeStarred": false, "version": version,
		}
	}
	update := func(want int, out *MailboxShare) int {
		// 先收原始响应体再解，失败时能把后端的错误文案带出来。
		var raw json.RawMessage
		code := owner.do("POST", "/api/me/mailbox-shares/"+share.ID, keepPayload(), &raw)
		if code != want {
			t.Fatalf("update share code=%d want=%d body=%s", code, want, string(raw))
		}
		if code == http.StatusOK && out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatalf("decode update share: %v (%s)", err, string(raw))
			}
			version = out.Version
		}
		return code
	}

	// 未过期的共享：不提交有效期 = 保持原 expires_at。
	originalExpiry := share.ExpiresAt.UTC()
	var active MailboxShare
	update(http.StatusOK, &active)
	if active.ExpiresAt == nil || !active.ExpiresAt.UTC().Equal(originalExpiry) {
		t.Fatalf("keep changed expiry: before=%v after=%v", originalExpiry, active.ExpiresAt)
	}
	// 已过期 / 已撤销才是问题；快到期时状态本来就是 expiring。
	if active.Status == "expired" || active.Status == "revoked" {
		t.Fatalf("keep must not expire the share, status=%q", active.Status)
	}

	// 已过期：不提交有效期必须 400，不能落成永久共享。
	// 第二条记录同一次保存成功了才允许继续，否则后面的断言会掩盖真正的失败。
	if _, err := a.db.Exec(`UPDATE mailbox_shares SET expires_at=? WHERE id=?`,
		a.now().UTC().Add(-48*time.Hour).Format(time.RFC3339Nano), share.ID); err != nil {
		t.Fatal(err)
	}
	// 400 时响应体是错误对象，不能用 *MailboxShare 解；给个一次性目标。
	update(http.StatusBadRequest, &MailboxShare{})

	// 「保持原有效期」不能把已过期的共享续上，必须显式给新有效期。
	var renewed MailboxShare
	if code := owner.do("POST", "/api/me/mailbox-shares/"+share.ID, map[string]any{
		"scope": "all", "folderIds": []string{}, "labelIds": []string{}, "includeStarred": false,
		"expiresInDays": 7, "version": version,
	}, &renewed); code != http.StatusOK {
		t.Fatalf("renew after expiry code=%d", code)
	}
	version = renewed.Version
	// 7 天有效期正好落在「即将到期」窗口里，状态是 expiring，只要不再过期即可。
	if renewed.Status == "expired" || renewed.Status == "revoked" || renewed.ExpiresAt == nil || !renewed.ExpiresAt.After(a.now().UTC()) {
		t.Fatalf("renew after expiry: status=%q expiresAt=%v", renewed.Status, renewed.ExpiresAt)
	}

	// 已撤销 + 已过期：同样要求重新选有效期，恢复后 revoked_at 要清掉。
	if _, err := a.db.Exec(`UPDATE mailbox_shares SET revoked_at=?, expires_at=? WHERE id=?`,
		a.now().UTC().Format(time.RFC3339Nano), a.now().UTC().Add(-24*time.Hour).Format(time.RFC3339Nano), share.ID); err != nil {
		t.Fatal(err)
	}
	// 400 时响应体是错误对象，不能用 *MailboxShare 解；给个一次性目标。
	update(http.StatusBadRequest, &MailboxShare{})
	// R2-075：撤销后「不提交有效期」的普通保存也不能把人放回来（老实现两个
	// UPDATE 都无条件清 revoked_at/left_at，撤销形同虚设）。
	var revived MailboxShare
	if code := owner.do("POST", "/api/me/mailbox-shares/"+share.ID, map[string]any{
		"scope": "all", "folderIds": []string{}, "labelIds": []string{}, "includeStarred": false,
		"expiresInDays": 30, "version": version,
	}, &revived); code != http.StatusOK {
		t.Fatalf("renew revoked share code=%d", code)
	}
	if revived.Status != "active" || revived.RevokedAt != nil {
		t.Fatalf("revoked share not revived: status=%q revokedAt=%v", revived.Status, revived.RevokedAt)
	}

	// 显式「永不过期」仍然是合法路径。
	var permanent MailboxShare
	if code := owner.do("POST", "/api/me/mailbox-shares/"+share.ID, map[string]any{
		"scope": "all", "folderIds": []string{}, "labelIds": []string{}, "includeStarred": false,
		"expiresInDays": 0, "version": revived.Version,
	}, &permanent); code != http.StatusOK {
		t.Fatalf("set permanent code=%d", code)
	}
	if permanent.ExpiresAt != nil || permanent.Status != "active" {
		t.Fatalf("permanent share: status=%q expiresAt=%v", permanent.Status, permanent.ExpiresAt)
	}
}
