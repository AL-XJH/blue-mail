package app

import (
	"net/http"
	"testing"
)

// 「+」是投递别名分隔符，Postfix/Dovecot 会先截掉它再匹配邮箱与 home。
// 允许把 + 写进邮箱前缀时，这个邮箱收不到发给自己的信；IMAP 登录却会落到
// 去掉后缀那个邮箱的 maildir（同域跨账号读信），没有基邮箱且开了 catch-all
// 时直接落到整个域的未注册信箱。所有创建入口都必须拒绝。
func TestMailboxLocalPartRejectsRecipientDelimiter(t *testing.T) {
	a, admin, user, owner, domain := setupQuotaTest(t)

	for _, local := range []string{"victim+tag", "victim+", "+tag"} {
		var body map[string]any
		code := admin.do("POST", "/api/admin/mailboxes", map[string]any{
			"domainId":    domain.ID,
			"localPart":   local,
			"userId":      owner.ID,
			"displayName": "Synthetic mailbox",
		}, &body)
		if code != http.StatusBadRequest {
			t.Fatalf("admin create %q code=%d body=%v, want 400", local, code, body)
		}
	}

	if code := applyMailbox(t, user, domain.ID, "victim+tag"); code != http.StatusBadRequest {
		t.Fatalf("self-service apply with '+' code=%d, want 400", code)
	}

	var count int
	if err := a.db.QueryRow(`SELECT COUNT(1) FROM mailboxes WHERE instr(local_part,'+')>0`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("mailboxes with '+' in local part = %d, want 0", count)
	}

	// 正常前缀仍能创建，守卫不能顺手把整个建号路径关掉。
	var created Mailbox
	if code := admin.do("POST", "/api/admin/mailboxes", map[string]any{
		"domainId":    domain.ID,
		"localPart":   "ordinary",
		"userId":      owner.ID,
		"displayName": "Synthetic mailbox",
	}, &created); code != http.StatusCreated {
		t.Fatalf("ordinary mailbox code=%d, want 201", code)
	}
}
