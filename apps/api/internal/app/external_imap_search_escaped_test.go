package app

import (
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func appendExternalIMAPSearchMessage(t *testing.T, client *imapclient.Client, body string, flags ...imap.Flag) uint32 {
	t.Helper()
	raw := "From: sender@example.test\r\nTo: reader@example.test\r\nSubject: Search fixture\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\n" + body + "\r\n"
	cmd := client.Append("INBOX", int64(len(raw)), &imap.AppendOptions{Flags: flags})
	if _, err := cmd.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := cmd.Wait()
	if err != nil {
		t.Fatal(err)
	}
	return uint32(data.UID)
}

func TestExternalIMAPPhraseSearchEscapedText(t *testing.T) {
	for _, tc := range []struct {
		name, query, body string
		decoy             string
	}{
		{"quoted-phrase", `"Please click \"Confirm\""`, `Please click "Confirm"`, `Please click \"Confirm\"`},
		{"ungrouped-quotes", `say\"yes\"`, `say"yes"`, `sayyes`},
		{"backslashes", `"C:\\Reports\\2027"`, `C:\Reports\2027`, `C:\\Reports\\2027`},
		{"trailing-backslash", `"C:\\Reports\\"`, `C:\Reports\`, `C:Reports`},
		{"mixed-escapes", `"C:\\\"Team\""`, `C:\"Team"`, `C:"Team"`},
		{"unknown-escapes", `"C:\Reports\2027"`, `C:\Reports\2027`, `C:Reports2027`},
		{"phrase-whitespace", `"Review  \"Team Alpha\""`, `Review  "Team Alpha"`, `Review "Team Alpha"`},
		{"quoted-field-name", `"from:\"Team\""`, `from:"Team"`, `from:Team`},
		{"unicode-phrase", `"请点\"确认\"按钮"`, `请点"确认"按钮`, `请点确认按钮`},
		{"legacy-whole-phrase", `quarterly report`, `quarterly report`, `quarterly detailed report`},
		{"legacy-whitespace", `quarterly  report`, `quarterly  report`, `quarterly report`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newDeliveryIMAPClient(t, nil)
			wantUID := appendExternalIMAPSearchMessage(t, client, tc.body, imap.FlagFlagged)
			appendExternalIMAPSearchMessage(t, client, tc.decoy, imap.FlagFlagged)
			remote := &goExternalIMAPClient{client: client}
			items, next, total, err := remote.FetchSummaries(t.Context(), "INBOX", tc.query, "", 20, "starred")
			if err != nil {
				t.Fatal(err)
			}
			if total != 1 || len(items) != 1 || next != "" {
				t.Fatalf("query=%q: items=%v next=%q total=%d; want one phrase match", tc.query, items, next, total)
			}
			if items[0].UID != wantUID {
				t.Fatalf("query=%q: UID=%d, want %d", tc.query, items[0].UID, wantUID)
			}
		})
	}
}

func TestExternalIMAPPhraseSearchEscapedTextPagination(t *testing.T) {
	client := newDeliveryIMAPClient(t, nil)
	const body = `Please click "Confirm" in C:\Reports\`
	var wantUIDs []uint32
	for range 23 {
		wantUIDs = append(wantUIDs, appendExternalIMAPSearchMessage(t, client, body, imap.FlagFlagged))
	}
	appendExternalIMAPSearchMessage(t, client, `Please click Confirm in C:\Reports\`, imap.FlagFlagged)
	appendExternalIMAPSearchMessage(t, client, body)
	remote := &goExternalIMAPClient{client: client}
	const query = `"Please click \"Confirm\" in C:\\Reports\\"`
	cursor, seen := "", 0
	for _, wantSize := range []int{20, 3} {
		items, next, total, err := remote.FetchSummaries(t.Context(), "INBOX", query, cursor, 20, "starred")
		if err != nil {
			t.Fatal(err)
		}
		if total != len(wantUIDs) || len(items) != wantSize {
			t.Fatalf("cursor=%q: items=%d total=%d; want %d/%d", cursor, len(items), total, wantSize, len(wantUIDs))
		}
		for _, item := range items {
			if want := wantUIDs[len(wantUIDs)-1-seen]; item.UID != want || !item.IsStarred {
				t.Fatalf("item %d=%+v, want UID %d, starred", seen, item, want)
			}
			seen++
		}
		if (seen < len(wantUIDs)) != (next != "") {
			t.Fatalf("seen=%d next=%q", seen, next)
		}
		cursor = next
	}
}

func TestExternalIMAPStructuredSearchEscapedText(t *testing.T) {
	for _, tc := range []struct {
		name, term, body string
		decoys           []string
	}{
		{
			name: "quoted-phrase", term: `"Please click \"Confirm\""`, body: `Please click "Confirm"`,
			decoys: []string{`Please click Confirm`, `Please click \"Confirm\"`},
		},
		{
			name: "ungrouped-quotes", term: `say\"yes\"`, body: `say"yes"`,
			decoys: []string{`sayyes`, `say\"yes\"`},
		},
		{
			name: "backslashes", term: `"C:\\Reports\\2027"`, body: `C:\Reports\2027`,
			decoys: []string{`C:\\Reports\\2027`, `C:Reports2027`},
		},
		{
			name: "backslash-before-closing-quote", term: `"C:\\Reports\\"`, body: `C:\Reports\`,
			decoys: []string{`C:\Reports`, `C:Reports`},
		},
		{
			name: "mixed-escapes", term: `"C:\\\"Team\""`, body: `C:\"Team"`,
			decoys: []string{`C:"Team"`, `C:\Team`, `C:Team`},
		},
		{
			name: "unknown-escapes", term: `"C:\Reports\2027"`, body: `C:\Reports\2027`,
			decoys: []string{`C:Reports2027`, `C:\\Reports\\2027`},
		},
		{
			name: "trailing-backslash", term: `report\`, body: `report\`,
			decoys: []string{`report`, `report/`},
		},
		{
			name: "phrase-whitespace", term: `"Review  \"Team Alpha\""`, body: `Review  "Team Alpha"`,
			decoys: []string{`Review "Team Alpha"`, `Review  Team Alpha`, `Review  \"Team Alpha\"`},
		},
		{
			name: "quoted-field-name", term: `"from:\"Team\""`, body: `from:"Team"`,
			decoys: []string{`from:Team`, `from:\"Team\"`},
		},
		{
			name: "unicode-phrase", term: `"请点\"确认\"按钮"`, body: `请点"确认"按钮`,
			decoys: []string{`请点确认按钮`, `请点\"确认\"按钮`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newDeliveryIMAPClient(t, nil)
			wantUID := appendExternalIMAPSearchMessage(t, client, tc.body, imap.FlagFlagged)
			appendExternalIMAPSearchMessage(t, client, tc.body, imap.FlagFlagged, imap.FlagSeen)
			appendExternalIMAPSearchMessage(t, client, tc.body)
			for _, body := range tc.decoys {
				appendExternalIMAPSearchMessage(t, client, body, imap.FlagFlagged)
			}
			remote := &goExternalIMAPClient{client: client}
			for _, field := range []string{"", "body:"} {
				t.Run("field="+field, func(t *testing.T) {
					query := "is:unread " + field + tc.term
					items, next, total, err := remote.FetchSummaries(t.Context(), "INBOX", query, "", 20, "starred")
					if err != nil {
						t.Fatal(err)
					}
					if total != 1 || len(items) != 1 || next != "" {
						t.Fatalf("query=%q: items=%v next=%q total=%d; want one unread starred match", query, items, next, total)
					}
					if items[0].UID != wantUID || items[0].IsRead || !items[0].IsStarred {
						t.Fatalf("query=%q: item=%+v, want UID %d, unread and starred", query, items[0], wantUID)
					}
				})
			}
		})
	}
}

func TestExternalIMAPStructuredSearchEscapedTextPagination(t *testing.T) {
	client := newDeliveryIMAPClient(t, nil)
	const body = `Please click "Confirm" in C:\Reports\`
	var wantUIDs []uint32
	for range 23 {
		wantUIDs = append(wantUIDs, appendExternalIMAPSearchMessage(t, client, body, imap.FlagFlagged))
	}
	appendExternalIMAPSearchMessage(t, client, body, imap.FlagFlagged, imap.FlagSeen)
	appendExternalIMAPSearchMessage(t, client, body)
	appendExternalIMAPSearchMessage(t, client, `Please click Confirm in C:\Reports\`, imap.FlagFlagged)
	appendExternalIMAPSearchMessage(t, client, `Please click "Confirm" in C:\\Reports\\`, imap.FlagFlagged)
	remote := &goExternalIMAPClient{client: client}
	const query = `is:unread "Please click \"Confirm\"" "C:\\Reports\\"`
	cursor := ""
	seen := 0
	for _, wantSize := range []int{20, 3} {
		items, next, total, err := remote.FetchSummaries(t.Context(), "INBOX", query, cursor, 20, "starred")
		if err != nil {
			t.Fatal(err)
		}
		if total != len(wantUIDs) || len(items) != wantSize {
			t.Fatalf("cursor=%q: items=%d total=%d; want %d/%d", cursor, len(items), total, wantSize, len(wantUIDs))
		}
		for _, item := range items {
			wantUID := wantUIDs[len(wantUIDs)-1-seen]
			if item.UID != wantUID || item.IsRead || !item.IsStarred {
				t.Fatalf("item %d=%+v, want UID %d, unread and starred", seen, item, wantUID)
			}
			seen++
		}
		if (seen < len(wantUIDs)) != (next != "") {
			t.Fatalf("seen=%d next=%q", seen, next)
		}
		cursor = next
	}
}
