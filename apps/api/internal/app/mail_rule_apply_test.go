package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestApplyRuleToExistingUsesFullHTMLBody(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ctx := t.Context()
	const keyword = "已结清"
	html := "<p>" + strings.Repeat("单", 199) + "已<b>结清</b></p>"
	preview := snippetFrom("", html)
	if strings.Contains(preview, keyword) || !strings.HasSuffix(preview, "…") {
		t.Fatal("fixture needs the keyword beyond the preview")
	}
	seed := func(name, text, markup, snippet string) string {
		t.Helper()
		id, _, _ := insertInboxMessage(t, a, ctx, box.ID, "<"+name+"@example.test>", false)
		if _, err := a.db.Exec(`UPDATE messages SET body_text=?,body_html=?,snippet=? WHERE id=?`, text, markup, snippet, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	legacy := seed("legacy", "", html, "")
	plain := seed("plain", "未付", html, "未付")
	hidden := seed("hidden", "", `<p hidden>已结清</p><a href="/已结清">未付</a>`, "")
	partial := seed("partial", "", "", preview)
	if err := a.rebuildHTMLOnlyMessageSnippets(ctx); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := a.db.QueryRow("SELECT snippet FROM messages WHERE id=?", legacy).Scan(&got); err != nil || got != preview {
		t.Fatalf("rebuilt preview mismatch: %v", err)
	}
	cond := MailRuleCondition{Field: "body", Operator: "contains", Value: keyword}
	msg, ok := a.ruleMessageByID(ctx, legacy, MailRule{Conditions: []MailRuleCondition{cond}})
	wantText, _ := maildirMessageBodies("", html)
	if !ok || msg.BodyText != wantText || !ruleConditionMatches(cond, msg) {
		t.Error("single-message rule missed visible text beyond the preview")
	}
	apply := func(operator, action string, want int64) {
		t.Helper()
		cond.Operator = operator
		var rule MailRule
		code := client.do("POST", "/api/me/rules", map[string]any{
			"mailboxId": box.ID, "name": action, "applyToExisting": true, "matchMode": "all",
			"conditions": []MailRuleCondition{{Field: "subject", Operator: "equals", Value: "invariant"}, cond},
			"actions":    []MailRuleAction{{Type: action}},
		}, &rule)
		if code != http.StatusCreated || rule.AppliedExistingCount != want || rule.AppliedExistingFailed != 0 {
			t.Errorf("%s: status=%d applied=%d want=%d failed=%d", operator, code, rule.AppliedExistingCount, want, rule.AppliedExistingFailed)
		}
	}
	apply("contains", "star", 1)
	apply("not-contains", "trash", 2)
	for _, tc := range []struct {
		id, folder string
		starred    int
	}{{legacy, "Inbox", 1}, {plain, "Trash", 0}, {hidden, "Trash", 0}, {partial, "Inbox", 0}} {
		var folder string
		var starred int
		err := a.db.QueryRow(`SELECT f.name,m.is_starred FROM messages m JOIN folders f ON f.id=m.folder_id WHERE m.id=?`, tc.id).Scan(&folder, &starred)
		if err != nil || folder != tc.folder || starred != tc.starred {
			t.Errorf("got (%s,%d), want (%s,%d): %v", folder, starred, tc.folder, tc.starred, err)
		}
	}
}

func TestRuleBodyWithOnlyTruncatedSnippet(t *testing.T) {
	// Word boundaries can leave one unused character before the ellipsis.
	for _, tail := range []string{" next", "扩展"} {
		var msg ruleMessage
		msg.Snippet = snippetFrom(strings.Repeat("单", messageSnippetLimit-1)+tail, "")
		for _, tc := range []struct {
			operator, value string
			want            bool
		}{
			{"contains", "单", true}, {"starts-with", "单", true}, {"contains", "…", false},
			{"not-contains", "next", false}, {"not-equals", "other", false},
			{"equals", msg.Snippet, false}, {"ends-with", "…", false},
		} {
			cond := MailRuleCondition{Field: "body", Operator: tc.operator, Value: tc.value}
			if got := ruleConditionMatches(cond, msg); got != tc.want {
				t.Errorf("tail %q operator %s: got %v, want %v", tail, tc.operator, got, tc.want)
			}
		}
	}
}

// 「应用到已有邮件」改成按批取详情之后，仍要匹配并作用于所有命中邮件。
func TestApplyRuleToExistingMatchesWholeMailboxInBatches(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 4)
	for _, from := range []string{"bulk@example.test", "bulk@example.test", "bulk@example.test", "other@example.test"} {
		now := a.now().UTC()
		msg := storedMessage{
			MailboxID:  mailboxID,
			FolderID:   inboxID,
			MessageUID: newID("uid"),
			MessageID:  "<rule-apply-" + newID("x") + "@example.test>",
			Subject:    "hello",
			From:       from,
			To:         []string{mb.Address},
			SentAt:     now,
			ReceivedAt: now,
			Snippet:    "body",
			BodyText:   "body",
		}
		id, err := a.insertMessage(ctx, msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.writeStoredMessageToMaildir(ctx, id, msg, nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	var rule MailRule
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"mailboxId":       mailboxID,
		"name":            "star bulk mail",
		"matchMode":       "all",
		"conditions":      []map[string]string{{"field": "from", "operator": "contains", "value": "bulk@example.test"}},
		"actions":         []map[string]string{{"type": "star"}},
		"applyToExisting": true,
	}, &rule); code != http.StatusCreated {
		t.Fatalf("create rule code=%d rule=%+v", code, rule)
	}
	if rule.AppliedExistingCount != 3 {
		t.Fatalf("appliedExistingCount = %d, want 3", rule.AppliedExistingCount)
	}
	for index, id := range ids {
		var starred int
		if err := a.db.QueryRow(`SELECT is_starred FROM messages WHERE id=?`, id).Scan(&starred); err != nil {
			t.Fatal(err)
		}
		want := 0
		if index < 3 {
			want = 1
		}
		if starred != want {
			t.Fatalf("message %d is_starred=%d, want %d", index, starred, want)
		}
	}
}

// 「应用到已有邮件」的批量扫描必须和入站单封路径填同样的地址字段。
//
// 旧实现只把 from_addr 拼进 From 字符串，FromAddress/FromName/ToAddrs/CCAddrs
// 全是零值：from equals 在批量路径上永远 0 命中，而 from not-equals 因为候选为空
// 对每一封都返回 true——「发件人不等于 X → 移入回收站」勾上「应用于现有邮件」
// 会把整个邮箱搬进回收站。
func TestApplyRuleToExistingHonorsAddressOperators(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	var login map[string]any
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, &login); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	ctx := context.Background()
	mailboxID := adminMailboxIDForTest(t, a)
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		t.Fatal(err)
	}
	type seededMessage struct{ id, from string }
	seeded := make([]seededMessage, 0, 3)
	for _, item := range []struct{ from, name string }{
		{"alice@example.test", "Alice"},
		{"bob@example.test", ""},
		{"carol@example.test", "Carol C"},
	} {
		now := a.now().UTC()
		msg := storedMessage{
			MailboxID:  mailboxID,
			FolderID:   inboxID,
			MessageUID: newID("uid"),
			MessageID:  "<rule-address-" + newID("x") + "@example.test>",
			Subject:    "hello",
			From:       item.from,
			FromName:   item.name,
			To:         []string{mb.Address},
			SentAt:     now,
			ReceivedAt: now,
			Snippet:    "body",
			BodyText:   "body",
		}
		id, err := a.insertMessage(ctx, msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.writeStoredMessageToMaildir(ctx, id, msg, nil); err != nil {
			t.Fatal(err)
		}
		seeded = append(seeded, seededMessage{id: id, from: item.from})
	}
	starredOf := func(id string) int {
		var starred int
		if err := a.db.QueryRow(`SELECT is_starred FROM messages WHERE id=?`, id).Scan(&starred); err != nil {
			t.Fatal(err)
		}
		return starred
	}
	readOf := func(id string) int {
		var read int
		if err := a.db.QueryRow(`SELECT is_read FROM messages WHERE id=?`, id).Scan(&read); err != nil {
			t.Fatal(err)
		}
		return read
	}

	// newTestApp 自带一封系统欢迎信（system@blue-mail.local，To 是本邮箱），
	// 计数用总数而不是我们自己插入的 3 封。
	var total int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE mailbox_id=?`, mailboxID).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("baseline messages=%d, want 3 inserted + 1 seeded", total)
	}

	var notEqualsRule MailRule
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"mailboxId":       mailboxID,
		"name":            "not alice",
		"matchMode":       "all",
		"conditions":      []map[string]string{{"field": "from", "operator": "not-equals", "value": "alice@example.test"}},
		"actions":         []map[string]string{{"type": "star"}},
		"applyToExisting": true,
	}, &notEqualsRule); code != http.StatusCreated {
		t.Fatalf("create not-equals rule code=%d", code)
	}
	if notEqualsRule.AppliedExistingCount != int64(total-1) {
		t.Fatalf("not-equals applied existing=%d, want %d", notEqualsRule.AppliedExistingCount, total-1)
	}
	if got := starredOf(seeded[0].id); got != 0 {
		t.Fatalf("alice starred=%d, want 0 (not-equals matched the excluded sender)", got)
	}
	for _, index := range []int{1, 2} {
		if got := starredOf(seeded[index].id); got != 1 {
			t.Fatalf("%s starred=%d, want 1", seeded[index].from, got)
		}
	}

	var equalsRule MailRule
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"mailboxId":       mailboxID,
		"name":            "only bob",
		"matchMode":       "all",
		"conditions":      []map[string]string{{"field": "from", "operator": "equals", "value": "bob@example.test"}},
		"actions":         []map[string]string{{"type": "mark-read"}},
		"applyToExisting": true,
	}, &equalsRule); code != http.StatusCreated {
		t.Fatalf("create equals rule code=%d", code)
	}
	if equalsRule.AppliedExistingCount != 1 {
		t.Fatalf("from equals applied existing=%d, want 1", equalsRule.AppliedExistingCount)
	}
	if got := readOf(seeded[1].id); got != 1 {
		t.Fatalf("bob read=%d, want 1", got)
	}
	if got := readOf(seeded[0].id); got != 0 {
		t.Fatalf("alice read=%d, want 0", got)
	}

	var toEqualsRule MailRule
	if code := client.do("POST", "/api/me/rules", map[string]any{
		"mailboxId":       mailboxID,
		"name":            "to me",
		"matchMode":       "all",
		"conditions":      []map[string]string{{"field": "to", "operator": "equals", "value": mb.Address}},
		"actions":         []map[string]string{{"type": "star"}},
		"applyToExisting": true,
	}, &toEqualsRule); code != http.StatusCreated {
		t.Fatalf("create to-equals rule code=%d", code)
	}
	if toEqualsRule.AppliedExistingCount != int64(total) {
		t.Fatalf("to equals applied existing=%d, want %d", toEqualsRule.AppliedExistingCount, total)
	}
}
