package app

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
)

func TestMessageSearchEscapedPhrasesAcrossAPIs(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folder, err := a.ensureFolder(t.Context(), mailbox.ID, "EscapedPhrases")
	if err != nil {
		t.Fatal(err)
	}
	if !a.messageSearchFTS {
		t.Fatal("bundled SQLite driver did not enable FTS")
	}
	quotedBody := insertSearchTestMessage(t, a, mailbox, folder, `Q3 请点"确认"按钮`)
	quotedSubject := insertSearchProbeMessage(t, a, mailbox.ID, folder, "<quoted-subject@example.test>", `请点"确认"按钮`, nil, nil)
	quotedFile := insertSearchProbeMessage(t, a, mailbox.ID, folder, "<quoted-file@example.test>", "quoted file", nil, []AttachmentInput{{Filename: `请点"确认"按钮.txt`, ContentBase64: "YQ=="}})
	for _, body := range []string{`请点确认按钮`, `请点 确认 按钮`, `请点\"确认\"按钮`} {
		insertSearchTestMessage(t, a, mailbox, folder, body)
	}
	spaced := insertSearchTestMessage(t, a, mailbox, folder, `项目 "甲  乙" 组`)
	insertSearchTestMessage(t, a, mailbox, folder, `项目 "甲 乙" 组`)
	path := insertSearchTestMessage(t, a, mailbox, folder, `C:\Reports\2026`)
	insertSearchTestMessage(t, a, mailbox, folder, `C:\\Reports\\2026`)
	trailing := insertSearchTestMessage(t, a, mailbox, folder, `archive\q\`)
	insertSearchTestMessage(t, a, mailbox, folder, `archiveq`)
	short := insertSearchTestMessage(t, a, mailbox, folder, `首字"确"尾字`)
	insertSearchTestMessage(t, a, mailbox, folder, `首字确尾字`)
	quotesOnly := insertSearchTestMessage(t, a, mailbox, folder, `empty "" field`)
	insertSearchTestMessage(t, a, mailbox, folder, `empty field`)
	fieldLiteral := insertSearchTestMessage(t, a, mailbox, folder, `from:请点"确认"`)
	unknownField := insertSearchTestMessage(t, a, mailbox, folder, `unknown:请点"确认"`)
	var quotedRecipients []string
	for _, column := range []string{"to_addrs", "cc_addrs", "bcc_addrs"} {
		id := insertSearchTestMessage(t, a, mailbox, folder, "recipient phrase")
		if _, err := a.db.Exec("UPDATE messages SET "+column+"=? WHERE id=?", jsonEncode([]string{`"team box"@example.test`}), id); err != nil {
			t.Fatal(err)
		}
		quotedRecipients = append(quotedRecipients, id)
	}
	if _, err := a.db.Exec("UPDATE messages SET thread_id=id WHERE folder_id=?", folder); err != nil {
		t.Fatal(err)
	}
	token := createTestAPITokenWithScopes(t, client, "escaped-phrase-search", []string{"messages:read"})
	openClient := &testClient{t: t, server: client.server, bearer: token}
	for _, fts := range []bool{true, false} {
		t.Run(fmt.Sprintf("fts=%t", fts), func(t *testing.T) {
			a.messageSearchFTS = fts
			for _, endpoint := range []struct {
				name, path string
				client     *testClient
			}{
				{"messages", "/api/mail/messages?mailboxId=" + mailbox.ID + "&folder=EscapedPhrases&q=", client},
				{"threads", "/api/mail/threads?mailboxId=" + mailbox.ID + "&folder=EscapedPhrases&q=", client},
				{"admin", "/api/admin/messages?mailboxId=" + mailbox.ID + "&q=", client},
				{"open-v1", "/api/open/v1/mailboxes/" + mailbox.ID + "/messages?folder=EscapedPhrases&q=", openClient},
				{"open-alias", "/api/open/mailboxes/" + mailbox.ID + "/messages?folder=EscapedPhrases&q=", openClient},
			} {
				t.Run(endpoint.name, func(t *testing.T) {
					type searchCase struct {
						name, query string
						want        []string
					}
					cases := []searchCase{
						{"quoted", `"请点\"确认\"按钮"`, []string{quotedBody, quotedSubject, quotedFile}},
						{"unwrapped", `请点\"确认\"按钮`, []string{quotedBody, quotedSubject, quotedFile}},
						{"spaces", `"项目 \"甲  乙\" 组"`, []string{spaced}},
						{"backslashes", `"C:\\Reports\\2026"`, []string{path}},
						{"unknown-escapes", `"C:\Reports\2026"`, []string{path}},
						{"trailing-backslash", `"archive\q\\"`, []string{trailing}},
						{"short", `\"确\"`, []string{short}},
						{"quotes-only", `"\"\""`, []string{quotesOnly}},
						{"quoted-field-name", `"from:请点\"确认\""`, []string{fieldLiteral}},
						{"unknown-field", `unknown:"请点\"确认\""`, []string{unknownField}},
						{"quoted-recipients", `"\"team box\"@example.test"`, quotedRecipients},
					}
					if endpoint.name == "messages" || endpoint.name == "threads" {
						cases = append(cases,
							searchCase{"mixed-terms", `Q3 "请点\"确认\"按钮"`, []string{quotedBody}},
							searchCase{"body-field", `body:"请点\"确认\"按钮"`, []string{quotedBody}},
						)
					}
					for _, tc := range cases {
						t.Run(tc.name, func(t *testing.T) {
							var page mailMessagePage
							if code := endpoint.client.do(http.MethodGet, endpoint.path+url.QueryEscape(tc.query), nil, &page); code != http.StatusOK {
								t.Fatalf("query=%q status=%d, want 200", tc.query, code)
							}
							var got []string
							for _, item := range page.Items {
								got = append(got, item.ID)
							}
							want := slices.Clone(tc.want)
							slices.Sort(got)
							slices.Sort(want)
							if !slices.Equal(got, want) || (endpoint.name == "messages" && page.TotalCount != len(want)) {
								t.Errorf("query=%q IDs=%v total=%d, want IDs=%v", tc.query, got, page.TotalCount, want)
							}
						})
					}
					t.Run("empty-grouping", func(t *testing.T) {
						for _, query := range []string{`""`, `"""`, `"  "`} {
							if code := endpoint.client.do(http.MethodGet, endpoint.path+url.QueryEscape(query), nil, nil); code != http.StatusBadRequest {
								t.Errorf("query=%q status=%d, want 400", query, code)
							}
						}
						if code := endpoint.client.do(http.MethodGet, endpoint.path, nil, nil); code != http.StatusOK {
							t.Errorf("empty query status=%d, want 200", code)
						}
					})
				})
			}
		})
	}
}

func TestSavedSearchEscapedFullTextReplayAndReadAll(t *testing.T) {
	a := newTestApp(t)
	owner, _ := searchTestUsers(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	folder, err := a.ensureFolder(t.Context(), mailbox.ID, "EscapedReplay")
	if err != nil {
		t.Fatal(err)
	}
	want := insertSearchTestMessage(t, a, mailbox, folder, `请点"确认"按钮`)
	for _, body := range []string{`请点确认按钮`, `请点 确认 按钮`, `请点\"确认\"按钮`} {
		insertSearchTestMessage(t, a, mailbox, folder, body)
	}
	for _, fts := range []bool{true, false} {
		t.Run(fmt.Sprintf("fts=%t", fts), func(t *testing.T) {
			a.messageSearchFTS = fts
			if _, err := a.db.Exec("UPDATE messages SET is_read=0,thread_id=id WHERE folder_id=?", folder); err != nil {
				t.Fatal(err)
			}
			const query = `"请点\"确认\"按钮"`
			var saved savedSearch
			owner.check(t, http.MethodPost, savedSearchURL, jsonEncode(map[string]string{
				"name": fmt.Sprintf("escaped-full-text-%t", fts), "query": query, "filter": "unread",
			}), http.StatusCreated, &saved)
			items := searchTestList[savedSearch](t, owner, savedSearchURL)
			if len(items) == 0 || items[0].ID != saved.ID || items[0].Query != query {
				t.Fatal("saved phrase did not round trip")
			}
			saved = items[0]
			params := url.Values{
				"mailboxId": {mailbox.ID}, "folder": {"EscapedReplay"}, "q": {saved.Query}, "filter": {saved.Filter},
			}
			for _, endpoint := range []string{"messages", "threads"} {
				var page mailMessagePage
				owner.check(t, http.MethodGet, "/api/mail/"+endpoint+"?"+params.Encode(), "", http.StatusOK, &page)
				if len(page.Items) != 1 || page.Items[0].ID != want || (endpoint == "messages" && page.TotalCount != 1) {
					t.Fatalf("%s returned %d items, total=%d; want the quoted body", endpoint, len(page.Items), page.TotalCount)
				}
			}
			req := map[string]any{"mailboxId": mailbox.ID, "folder": "EscapedReplay", "q": saved.Query, "filter": saved.Filter, "preview": true}
			var preview struct {
				Preview            bool
				Updated, Remaining int
			}
			owner.check(t, http.MethodPost, "/api/mail/read-all", jsonEncode(req), http.StatusOK, &preview)
			if !preview.Preview || preview.Updated != 0 || preview.Remaining != 1 {
				t.Fatalf("preview=%+v, want one unchanged match", preview)
			}
			req["preview"] = false
			for _, updated := range []int{1, 0} {
				var result struct{ Updated, Remaining int }
				owner.check(t, http.MethodPost, "/api/mail/read-all", jsonEncode(req), http.StatusOK, &result)
				if result.Updated != updated || result.Remaining != 0 {
					t.Fatalf("read-all=%+v, want updated=%d remaining=0", result, updated)
				}
			}
			var changed, matched int
			if err := a.db.QueryRow("SELECT COUNT(*),COALESCE(SUM(CASE WHEN id=? THEN 1 ELSE 0 END),0) FROM messages WHERE folder_id=? AND is_read=1", want, folder).Scan(&changed, &matched); err != nil {
				t.Fatal(err)
			}
			if changed != 1 || matched != 1 {
				t.Fatalf("read-all changed=%d matched=%d, want only the quoted body", changed, matched)
			}
			if inUse := a.db.Stats().InUse; inUse != 0 {
				t.Fatalf("database connections in use=%d, want 0", inUse)
			}
		})
	}
}
