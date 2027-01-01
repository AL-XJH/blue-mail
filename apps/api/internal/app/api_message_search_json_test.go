package app

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
)

func TestAPIMessageSearchDoesNotMatchRecipientJSONEncoding(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	clearMailboxMessagesForTest(t, a, mailbox.ID)
	inbox := reconcileTestFolder(t, a, mailbox.ID, "Inbox", "inbox")
	if !a.messageSearchFTS {
		t.Fatal("bundled SQLite driver did not enable FTS")
	}
	var escaped, literal []string
	insert := func() string {
		t.Helper()
		return insertSearchProbeMessage(t, a, mailbox.ID, inbox, "<"+newID("probe")+"@example.test>", "Project", nil, nil)
	}
	update := func(id, column string, value any) {
		t.Helper()
		if _, err := a.db.ExecContext(t.Context(), "UPDATE messages SET "+column+"=? WHERE id=?", value, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, column := range []string{"to_addrs", "cc_addrs", "bcc_addrs"} {
		id := insert()
		update(id, column, jsonEncode([]string{"r&d@example.test"}))
		escaped = append(escaped, id)
		id = insert()
		update(id, column, jsonEncode([]string{"u0026d@example.test"}))
		literal = append(literal, id)
	}
	for _, column := range []string{"subject", "from_addr", "from_name", "recipient_addr", "snippet", "body_text"} {
		id := insert()
		update(id, column, "u0026d@example.test")
		literal = append(literal, id)
	}
	attachment := insertSearchProbeMessage(t, a, mailbox.ID, inbox, "<attachment@example.test>", "Document", nil, []AttachmentInput{{
		Filename: "u0026d.txt", ContentType: "text/plain", ContentBase64: base64.StdEncoding.EncodeToString([]byte("example")),
	}})
	literal = append(literal, attachment)
	encodedBody := insert()
	update(encodedBody, "body_text", `r\u0026d@example.test`)
	literal = append(literal, encodedBody)
	plainBody := insert()
	update(plainBody, "body_text", "r&d@example.test")
	punctuation := insert()
	update(punctuation, "subject", "Project [A], file")
	for _, data := range []string{`[invalid`, jsonEncode("u0026d@example.test"), `["",""]`, `null`} {
		update(insert(), "cc_addrs", data)
	}
	insert()

	token := createTestAPITokenWithScopes(t, client, "recipient-json-search", []string{"messages:read"})
	openClient := &testClient{t: t, server: client.server, bearer: token}
	for _, fts := range []bool{true, false} {
		t.Run(fmt.Sprintf("fts=%t", fts), func(t *testing.T) {
			a.messageSearchFTS = fts
			var multiword []string
			if fts {
				// Existing API FTS ignores short terms and searches attachment
				// filenames using the complete original query.
				multiword = slices.DeleteFunc(slices.Clone(literal), func(id string) bool { return id == attachment })
			}
			for _, endpoint := range []struct {
				name, path string
				client     *testClient
			}{
				{"admin", "/api/admin/messages?mailboxId=" + mailbox.ID + "&q=", client},
				{"open-v1", "/api/open/v1/mailboxes/" + mailbox.ID + "/messages?folder=Inbox&q=", openClient},
				{"open-alias", "/api/open/mailboxes/" + mailbox.ID + "/messages?folder=Inbox&q=", openClient},
			} {
				t.Run(endpoint.name, func(t *testing.T) {
					for _, tc := range []struct {
						query string
						want  []string
					}{
						{"26", literal}, {"26d", literal}, {"U0026", literal},
						{"r&d", append(slices.Clone(escaped), plainBody)},
						{",", []string{punctuation}}, {"[", []string{punctuation}}, {"[\"]", nil},
						{"[A]", []string{punctuation}}, {"Q3 26d", multiword},
						{`" 26d "`, multiword}, {"26d 26d", multiword}, {"26d missing", nil},
					} {
						t.Run(tc.query, func(t *testing.T) {
							var page mailMessagePage
							if code := endpoint.client.do(http.MethodGet, endpoint.path+url.QueryEscape(tc.query), nil, &page); code != http.StatusOK {
								t.Fatalf("status=%d, want 200", code)
							}
							var got []string
							for _, item := range page.Items {
								got = append(got, item.ID)
							}
							slices.Sort(got)
							want := slices.Clone(tc.want)
							slices.Sort(want)
							if !slices.Equal(got, want) {
								t.Errorf("message IDs=%v, want %v", got, want)
							}
						})
					}
				})
			}
		})
	}
}
