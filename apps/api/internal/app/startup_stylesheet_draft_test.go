package app

import (
	"fmt"
	"net/http"
	"testing"
)

func TestStartupStyleSheetRepairKeepsDraftBodies(t *testing.T) {
	a, client, draft := draftConsistencyFixture(t)
	const text = "保留草稿中的独立说明。\n@media screen { .sample { color: red; } }\n发布前还要检查文字。"
	if code := client.do(http.MethodPost, "/api/mail/drafts/"+draft.ID, map[string]any{
		"mailboxId": draft.MailboxID, "subject": "Style example draft", "text": text,
		"html": "<p>简短说明</p>",
	}, nil); code != http.StatusOK {
		t.Fatalf("save draft status=%d", code)
	}
	type bodyState struct {
		text, html, snippet, updated string
		role                         string
	}
	read := func(id string) bodyState {
		t.Helper()
		var state bodyState
		if err := a.db.QueryRow("SELECT m.body_text,m.body_html,m.snippet,m.updated_at,f.role FROM messages m JOIN folders f ON f.id=m.folder_id WHERE m.id=?", id).
			Scan(&state.text, &state.html, &state.snippet, &state.updated, &state.role); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := read(draft.ID)
	if before.text != text || before.role != "drafts" {
		t.Fatalf("saved draft=%+v", before)
	}
	inbox := reconcileTestFolder(t, a, draft.MailboxID, "Inbox", "inbox")
	legacy, err := a.insertMessage(t.Context(), storedMessage{
		MailboxID: draft.MailboxID, FolderID: inbox, MessageID: "<legacy-css@example.test>",
		From: "notes@example.test", To: []string{"reader@example.test"}, Subject: "Legacy CSS",
		BodyText: "p {font-family: monospace;} body {color: red !important;}",
		BodyHTML: "<p>Legacy visible body</p>", Snippet: "Old CSS preview",
		SentAt: a.now(), ReceivedAt: a.now(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for round := range 3 {
		if round == 2 {
			// Match the draft-name fallback used by existing folder handling.
			if _, err := a.db.Exec("UPDATE folders SET name='Drafts',role='custom' WHERE id=(SELECT folder_id FROM messages WHERE id=?)", draft.ID); err != nil {
				t.Fatal(err)
			}
			before.role = "custom"
			// A later startup must re-run after the message count changes.
			if _, err := a.insertMessage(t.Context(), storedMessage{
				MailboxID: draft.MailboxID, FolderID: inbox, MessageID: fmt.Sprintf("<later-%d@example.test>", round),
				From: "notes@example.test", To: []string{"reader@example.test"}, Subject: "Later message",
				BodyText: "Ordinary body", BodyHTML: "<p>Ordinary body</p>",
				SentAt: a.now(), ReceivedAt: a.now(),
			}, nil); err != nil {
				t.Fatal(err)
			}
		}
		if err := a.rebuildStyleSheetMessageBodies(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := read(draft.ID); got != before {
			t.Errorf("repair round %d changed draft: got %+v; want %+v", round, got, before)
		}
		if got := read(legacy); got.text != "Legacy visible body" || got.snippet != "Legacy visible body" || got.role != "inbox" {
			t.Errorf("repair round %d did not repair the legacy message: %+v", round, got)
		}
	}
}
