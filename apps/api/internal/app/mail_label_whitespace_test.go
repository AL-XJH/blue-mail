package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestNormalizeLabelNameAfterTruncation(t *testing.T) {
	for _, unit := range []string{"a", "界", "📩"} {
		for _, separator := range []string{" ", "\t", "\n", "\u3000"} {
			name := strings.Repeat(unit, 31)
			got := normalizeLabelName(name + separator + "remainder")
			if got != name || normalizeLabelName(got) != got {
				t.Errorf("unit=%q separator=%q: normalized=%q", unit, separator, got)
			}
		}
	}
}

func TestLabelTruncationKeepsLegacyAssociations(t *testing.T) {
	a, ctx, mailboxID := benchSeed(t, 3)
	stopTestWorkers(a)
	user := benchUser(t, a)
	if _, err := a.db.Exec(`UPDATE messages SET folder_id=(SELECT folder_id FROM messages WHERE id='bench-msg-0'),thread_id=''`); err != nil {
		t.Fatal(err)
	}
	name := strings.Repeat("a", 31)
	created, err := a.ensureLabel(ctx, mailboxID, strings.Repeat("b", 31)+" remainder", "")
	if err != nil || created.Name != strings.Repeat("b", 31) {
		t.Fatalf("new label name=%q err=%v", created.Name, err)
	}
	legacy, err := a.ensureLabel(ctx, mailboxID, "Legacy", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE mail_labels SET name=? WHERE id=?`, name+" ", legacy.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.addMessageLabel(ctx, "bench-msg-0", legacy.ID); err != nil {
		t.Fatal(err)
	}
	// A canonical spelling reuses the old row without moving its associations.
	if got, err := a.ensureLabel(ctx, mailboxID, name, ""); err != nil || got.ID != legacy.ID {
		t.Fatalf("existing label was not reused: id=%q err=%v", got.ID, err)
	}
	rename, err := a.ensureLabel(ctx, mailboxID, "Rename", "")
	if err != nil {
		t.Fatal(err)
	}
	req := benchHandlerReq(t, user, "/api/mail/labels/"+rename.ID+"?mailboxId="+url.QueryEscape(mailboxID))
	req.Method = http.MethodPatch
	req.Body = io.NopCloser(strings.NewReader(jsonEncode(map[string]string{"name": name + " remainder"})))
	route := chi.NewRouteContext()
	route.URLParams.Add("id", rename.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	a.handleUpdateMailLabel(w, req)
	if w.Code != http.StatusConflict {
		t.Errorf("rename should retain the existing name: status=%d body=%s", w.Code, w.Body)
	}
	// Existing snapshots may contain both spellings. Keep both IDs and links.
	second, err := a.ensureLabel(ctx, mailboxID, "Second", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE mail_labels SET name=? WHERE id=?`, name, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.addMessageLabel(ctx, "bench-msg-1", second.ID); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"q=" + url.QueryEscape("label:"+name), "label=" + url.QueryEscape(name)} {
		w = httptest.NewRecorder()
		a.handleAllMailMessages(w, benchHandlerReq(t, user, "/api/mail/messages-all?"+query))
		var page mailMessagePage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("query=%s status=%d body=%s", query, w.Code, w.Body)
		}
		var ids []string
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		if page.TotalCount != 2 || !slices.Equal(ids, []string{"bench-msg-0", "bench-msg-1"}) {
			t.Errorf("query=%s count=%d ids=%v", query, page.TotalCount, ids)
		}
	}
	req = benchHandlerReq(t, user, "/api/mail/messages/bench-msg-0/labels/"+url.PathEscape("all:"+name))
	req.Method = http.MethodDelete
	route = chi.NewRouteContext()
	route.URLParams.Add("id", "bench-msg-0")
	route.URLParams.Add("labelID", "all:"+name)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
	w = httptest.NewRecorder()
	a.handleRemoveMessageLabel(w, req)
	var remaining int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM message_labels WHERE message_id='bench-msg-1' AND label_id=?`, second.ID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	var removed int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM message_labels WHERE message_id='bench-msg-0'`).Scan(&removed); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || removed != 0 || remaining != 1 {
		t.Fatalf("aggregate remove status=%d removed message links=%d other message links=%d", w.Code, removed, remaining)
	}
}
