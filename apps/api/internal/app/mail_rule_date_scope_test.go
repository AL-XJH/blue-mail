package app

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// 规则日期只有日期时按服务器本地日历日解释。旧实现 Parse 成 UTC 零点，
// Asia/Shanghai 的 00:00–08:00 邮件会被算到前一天，"on 2026-03-04" 漏掉
// 当天凌晨的信。
func TestRuleDateConditionUsesLocalCalendarDay(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.FixedZone("CST", 8*60*60)
	defer func() { time.Local = oldLocal }()

	on := MailRuleCondition{Field: "date", Operator: "on", Value: "2026-03-04"}
	early := time.Date(2026, time.March, 4, 0, 30, 0, 0, time.Local)
	if !ruleDateConditionMatches(on, early) {
		t.Fatal("00:30 CST on 2026-03-04 should match on 2026-03-04")
	}
	latePrevious := time.Date(2026, time.March, 3, 23, 30, 0, 0, time.Local)
	if ruleDateConditionMatches(on, latePrevious) {
		t.Fatal("23:30 CST on 2026-03-03 should not match on 2026-03-04")
	}
	if ruleDateConditionMatches(MailRuleCondition{Field: "date", Operator: "before", Value: "2026-03-04"}, early) {
		t.Fatal("00:30 CST is not before local midnight 2026-03-04")
	}
	if !ruleDateConditionMatches(MailRuleCondition{Field: "date", Operator: "after", Value: "2026-03-04"}, early) {
		t.Fatal("00:30 CST is after local midnight 2026-03-04")
	}
}

// 显式配置规则时区后，即使进程时区是 UTC，也要按用户所在时区解释日历日：
// UTC 12-01T20:30Z 是 CST 12-02 04:30，属于 12-02。
func TestRuleDateConditionUsesConfiguredRuleTimezone(t *testing.T) {
	useRuleDateZone(t, "Asia/Shanghai")

	on := MailRuleCondition{Field: "date", Operator: "on", Value: "2026-12-02"}
	early := time.Date(2026, time.December, 1, 20, 30, 0, 0, time.UTC)
	if !ruleDateConditionMatches(on, early) {
		t.Fatal("CST 2026-12-02 04:30 should match on 2026-12-02")
	}
	nextDay := time.Date(2026, time.December, 2, 20, 30, 0, 0, time.UTC)
	if ruleDateConditionMatches(on, nextDay) {
		t.Fatal("CST 2026-12-03 04:30 should not match on 2026-12-02")
	}
	if !ruleDateConditionMatches(MailRuleCondition{Field: "date", Operator: "after", Value: "2026-12-02"}, early) {
		t.Fatal("CST 04:30 is after the 2026-12-02 midnight boundary")
	}
	if ruleDateConditionMatches(MailRuleCondition{Field: "date", Operator: "before", Value: "2026-12-02"}, early) {
		t.Fatal("CST 04:30 is not before 2026-12-02")
	}
	// 配置的时区压过进程时区：把 time.Local 换成别的时区，结果不变。
	oldLocal := time.Local
	time.Local = time.FixedZone("UTC-8", -8*60*60)
	defer func() { time.Local = oldLocal }()
	if !ruleDateConditionMatches(on, early) {
		t.Fatal("process time zone must not decide rule date matching")
	}
}

func useRuleDateZone(t *testing.T, name string) {
	t.Helper()
	zone, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	previous := ruleDateZone.Swap(zone)
	t.Cleanup(func() { ruleDateZone.Store(previous) })
}

func TestApplyRuleToExistingAcrossMissingMidnight(t *testing.T) {
	a, client, box := newAdminPaginationTest(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirRoot = t.TempDir() })
	useRuleDateZone(t, "America/Sao_Paulo")
	// 2018-11-03 23:59:59 后直接进入 11-04 01:00:00。
	start := time.Date(2018, 11, 4, 3, 0, 0, 0, time.UTC)
	seed := func(name string, received time.Time) string {
		t.Helper()
		id, _, _ := insertInboxMessage(t, a, t.Context(), box.ID, "<"+name+"@example.test>", false)
		if _, err := a.db.Exec("UPDATE messages SET received_at=? WHERE id=?", messageTimestamp(received), id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	previous := seed("previous", start.Add(-time.Second))
	first := seed("first", start)
	last := seed("last", start.Add(23*time.Hour-time.Second))
	next := seed("next", start.Add(23*time.Hour))
	var rule MailRule
	code := client.do("POST", "/api/me/rules", map[string]any{
		"mailboxId": box.ID, "name": "local day", "applyToExisting": true, "matchMode": "all",
		"conditions": []MailRuleCondition{{Field: "date", Operator: "on", Value: "2018-11-04"}},
		"actions":    []MailRuleAction{{Type: "star"}},
	}, &rule)
	if code != http.StatusCreated || rule.AppliedExistingCount != 2 || rule.AppliedExistingFailed != 0 {
		t.Errorf("status=%d applied=%d want=2 failed=%d", code, rule.AppliedExistingCount, rule.AppliedExistingFailed)
	}
	for _, tc := range []struct {
		name, id string
		want     int
	}{{"previous", previous, 0}, {"first", first, 1}, {"last", last, 1}, {"next", next, 0}} {
		var got int
		if err := a.db.QueryRow("SELECT is_starred FROM messages WHERE id=?", tc.id).Scan(&got); err != nil || got != tc.want {
			t.Errorf("%s starred=%d want=%d err=%v", tc.name, got, tc.want, err)
		}
	}
}

func TestRuleDateConditionAcrossMissingMidnight(t *testing.T) {
	useRuleDateZone(t, "America/Sao_Paulo")
	start := time.Date(2018, 11, 4, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		value, op string
		want      [3]bool
	}{
		{"2018-11-04", "on", [3]bool{false, true, true}},
		{"2018-11-04", "equals", [3]bool{false, true, true}},
		{"2018-11-04", "not-equals", [3]bool{true, false, false}},
		{"2018-11-04", "before", [3]bool{true, false, false}},
		{"2018-11-04", "after", [3]bool{false, false, true}},
		{"2018-11-04T02:59:59Z", "on", [3]bool{true, false, false}},
		{"2018-11-04T01:00:00.000000001-02:00", "lt", [3]bool{true, true, false}},
		{"2018-11-04T03:00:00Z", "gt", [3]bool{false, false, true}},
	} {
		cond := MailRuleCondition{Field: "date", Operator: tc.op, Value: tc.value}
		for i, want := range tc.want {
			at := start.Add(time.Duration(i-1) * time.Nanosecond)
			if got := ruleDateConditionMatches(cond, at); got != want {
				t.Errorf("%v %s %s = %t, want %t", at, tc.op, tc.value, got, want)
			}
		}
	}
}

func TestRuleDateConditionRepeatedMidnightAndSkippedDay(t *testing.T) {
	for _, tc := range []struct {
		zone, date string
		start      time.Time
		exists     bool
	}{
		{"America/Havana", "2020-11-01", time.Date(2020, 11, 1, 4, 0, 0, 0, time.UTC), true},
		{"Pacific/Apia", "2011-12-30", time.Date(2011, 12, 30, 10, 0, 0, 0, time.UTC), false},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			useRuleDateZone(t, tc.zone)
			check := func(op string, delta time.Duration, want bool) {
				t.Helper()
				cond := MailRuleCondition{Field: "date", Operator: op, Value: tc.date}
				at := tc.start.Add(delta)
				if got := ruleDateConditionMatches(cond, at); got != want {
					t.Errorf("%v %s %s = %t, want %t", at, op, tc.date, got, want)
				}
			}
			check("on", -time.Second, false)
			check("on", 0, tc.exists)
			check("on", time.Hour, tc.exists)
			check("lt", -time.Second, true)
			check("lt", 0, false)
			check("gt", 0, false)
			check("gt", time.Hour, true)
		})
	}
}

// 「应用到已有邮件」不应改动回收站/垃圾邮件里的信：这两处是用户已判定
// 待删除/垃圾的内容，规则再打标/已读/移动会把它们拉回正常视图。
func TestApplyRuleToExistingSkipsTrashAndSpam(t *testing.T) {
	a := newTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	ctx := context.Background()
	if _, err := a.db.Exec(`DELETE FROM messages`); err != nil {
		t.Fatal(err)
	}

	folders := map[string]string{}
	for _, name := range []string{"Inbox", "Trash", "Spam"} {
		id, err := a.ensureFolder(ctx, mailbox.ID, name)
		if err != nil {
			t.Fatalf("ensureFolder %s: %v", name, err)
		}
		folders[name] = id
	}
	ids := map[string]string{}
	for name, folderID := range folders {
		id, err := a.insertMessage(ctx, storedMessage{
			MailboxID: mailbox.ID, FolderID: folderID, MessageUID: newID("uid"),
			MessageID: "<rule-skip-" + name + "@example.test>", Subject: "rule skip " + name,
			From: "sender@example.test", To: []string{mailbox.Address},
			SentAt: a.now(), ReceivedAt: a.now(), Snippet: "x", BodyText: "x",
		}, nil)
		if err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
		ids[name] = id
	}

	rule := MailRule{
		ID: "rule-skip-trash-spam", UserID: user.ID, MailboxID: mailbox.ID,
		Conditions: []MailRuleCondition{{Field: "all"}},
		Actions:    []MailRuleAction{{Type: "mark-read"}},
	}
	applied, failed, err := a.applyRuleToExistingMessages(ctx, user.ID, mailbox.ID, rule)
	if err != nil {
		t.Fatalf("applyRuleToExistingMessages: %v", err)
	}
	if applied != 1 || failed != 0 {
		t.Fatalf("applied=%d failed=%d, want 1/0 (only Inbox)", applied, failed)
	}
	for name, id := range ids {
		var read int
		if err := a.db.QueryRow(`SELECT is_read FROM messages WHERE id=?`, id).Scan(&read); err != nil {
			t.Fatal(err)
		}
		want := 0
		if name == "Inbox" {
			want = 1
		}
		if read != want {
			t.Errorf("%s is_read=%d, want %d", name, read, want)
		}
	}
}
