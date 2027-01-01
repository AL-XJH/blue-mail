package app

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
)

func TestSavedSearchEscapedLabelReplayAndReadAll(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folder, err := a.ensureFolder(t.Context(), mailbox.ID, "QuotedSearch")
	if err != nil {
		t.Fatal(err)
	}
	add := func(name, subject string) string {
		t.Helper()
		label, err := a.ensureLabel(t.Context(), mailbox.ID, name, "#123456")
		if err != nil {
			t.Fatal(err)
		}
		id := insertSearchProbeMessage(t, a, mailbox.ID, folder, "<"+newID("quote")+"@example.test>", subject, nil, nil)
		if _, err := a.db.Exec("INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,'')", id, label.ID); err != nil {
			t.Fatal(err)
		}
		return id
	}
	quoted := add(`项目"甲"`, "quote-pair-one")
	plain := add("项目甲", "quote-pair-one")
	spaced := add(`项目 "甲 乙" 组`, "quote-pair-two")
	add("项目 甲 乙 组", "quote-pair-two")
	backslash := add(`C:\项目"甲"`, "quote-pair-three")
	add(`C:\项目甲`, "quote-pair-three")
	trailing := add(`C:\`, "quote-pair-four")
	add("C:", "quote-pair-four")

	for _, fts := range []bool{true, false} {
		t.Run(fmt.Sprintf("fts=%t", fts), func(t *testing.T) {
			a.messageSearchFTS = fts
			for i, tc := range []struct {
				name, query, want string
			}{
				{"escaped", `label:项目\"甲\"`, quoted},
				{"escaped-quoted", `label:"项目\"甲\""`, quoted},
				{"legacy-grouping", `label:项目"甲"`, plain},
				{"plain", `label:项目甲`, plain},
				{"excluded", `subject:quote-pair-one -label:项目\"甲\"`, plain},
				{"spaces", `label:"项目 \"甲 乙\" 组"`, spaced},
				{"backslash", `label:"C:\\项目\"甲\""`, backslash},
				{"unknown-escape", `label:"C:\项目\"甲\""`, backslash},
				{"trailing-backslash", `label:"C:\\" is:unread`, trailing},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if _, err := a.db.Exec("UPDATE messages SET is_read=0 WHERE folder_id=?", folder); err != nil {
						t.Fatal(err)
					}
					var saved savedSearch
					owner.check(t, http.MethodPost, savedSearchURL, jsonEncode(map[string]string{
						"name": fmt.Sprintf("quotes-%t-%d", fts, i), "query": tc.query, "filter": "unread",
					}), http.StatusCreated, &saved)
					items := searchTestList[savedSearch](t, owner, savedSearchURL)
					if len(items) == 0 || items[0].ID != saved.ID || items[0].Query != tc.query {
						t.Fatal("saved query did not round trip")
					}
					saved = items[0]
					params := url.Values{
						"mailboxId": {mailbox.ID}, "folder": {"QuotedSearch"}, "q": {saved.Query}, "filter": {saved.Filter},
					}
					for _, endpoint := range []string{"messages", "threads"} {
						var page mailMessagePage
						owner.check(t, http.MethodGet, "/api/mail/"+endpoint+"?"+params.Encode(), "", http.StatusOK, &page)
						if len(page.Items) != 1 || page.Items[0].ID != tc.want || (endpoint == "messages" && page.TotalCount != 1) {
							t.Fatalf("%s query=%q matched %d messages (total=%d), want message %s", endpoint, saved.Query, len(page.Items), page.TotalCount, tc.want)
						}
					}
					req := map[string]any{"mailboxId": mailbox.ID, "folder": "QuotedSearch", "q": saved.Query, "filter": saved.Filter, "preview": true}
					var preview struct {
						Preview            bool
						Updated, Remaining int
					}
					owner.check(t, http.MethodPost, "/api/mail/read-all", jsonEncode(req), http.StatusOK, &preview)
					if !preview.Preview || preview.Updated != 0 || preview.Remaining != 1 {
						t.Fatalf("preview=%+v, want one unchanged match", preview)
					}
					req["preview"] = false
					for _, wantUpdated := range []int{1, 0} {
						var result struct{ Updated, Remaining int }
						owner.check(t, http.MethodPost, "/api/mail/read-all", jsonEncode(req), http.StatusOK, &result)
						if result.Updated != wantUpdated || result.Remaining != 0 {
							t.Fatalf("read-all=%+v, want updated=%d remaining=0", result, wantUpdated)
						}
					}
					var changed, expected int
					if err := a.db.QueryRow("SELECT COUNT(*),COALESCE(SUM(CASE WHEN id=? THEN 1 ELSE 0 END),0) FROM messages WHERE folder_id=? AND is_read=1", tc.want, folder).Scan(&changed, &expected); err != nil {
						t.Fatal(err)
					}
					if changed != 1 || expected != 1 {
						t.Fatalf("read-all changed %d messages, intended message changed=%d", changed, expected)
					}
				})
			}
		})
	}
}
