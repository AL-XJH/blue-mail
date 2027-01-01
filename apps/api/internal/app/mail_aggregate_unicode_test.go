package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func seedAggregateNamePair(t *testing.T, upper, lower string, perMailbox int) (*App, *User, []string, []string) {
	t.Helper()
	a, ctx, mailboxID := benchSeed(t, 2*perMailbox)
	stopTestWorkers(a)
	user := benchUser(t, a)
	if _, err := a.db.Exec(`INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at)
 SELECT 'unicode_other',user_id,domain_id,'unicode-other','unicode-other@example.test',display_name,password_hash,created_at,updated_at FROM mailboxes WHERE id=?`, mailboxID); err != nil {
		t.Fatal(err)
	}
	mailboxes := []string{mailboxID, "unicode_other"}
	messages := make([]string, 0, 2*perMailbox)
	for i, name := range []string{upper, lower} {
		folder, err := a.ensureFolder(ctx, mailboxes[i], name)
		if err != nil {
			t.Fatal(err)
		}
		label, err := a.ensureLabel(ctx, mailboxes[i], name, "")
		if err != nil {
			t.Fatal(err)
		}
		for j := 0; j < perMailbox; j++ {
			message := fmt.Sprintf("bench-msg-%d", 2*j+i)
			if _, err := a.db.ExecContext(ctx, `UPDATE messages SET mailbox_id=?,folder_id=?,thread_id='',subject='unicode aggregate name' WHERE id=?`, mailboxes[i], folder, message); err != nil {
				t.Fatal(err)
			}
			if err := a.addMessageLabel(ctx, message, label.ID); err != nil {
				t.Fatal(err)
			}
			messages = append(messages, message)
		}
	}
	return a, user, mailboxes, messages
}

func TestAllMailUnicodeNamesMatchSidebar(t *testing.T) {
	for _, pair := range [][2]string{{"École", "école"}, {"ΑΘΉΝΑ", "αθήνα"}, {"РАБОТА", "работа"}, {"Work", "work"}} {
		t.Run(pair[0], func(t *testing.T) {
			a, user, _, messages := seedAggregateNamePair(t, pair[0], pair[1], 11)
			key := "all:" + pair[1]
			w := httptest.NewRecorder()
			a.handleAllMailLabels(w, benchHandlerReq(t, user, "/api/mail/labels-all"))
			var labels struct{ Items []MailLabel }
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &labels) != nil || len(labels.Items) != 1 || labels.Items[0].ID != key || labels.Items[0].MessageCount != len(messages) {
				t.Fatalf("labels HTTP %d: %s", w.Code, w.Body.String())
			}
			w = httptest.NewRecorder()
			a.handleAllMailFolders(w, benchHandlerReq(t, user, "/api/mail/folders-all"))
			var folders struct{ Items []MailFolder }
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &folders) != nil {
				t.Fatalf("folders HTTP %d: %s", w.Code, w.Body.String())
			}
			group := slices.IndexFunc(folders.Items, func(f MailFolder) bool { return f.ID == key })
			if group < 0 || folders.Items[group].TotalCount != len(messages) {
				t.Fatalf("folder group %q: %+v", key, folders.Items)
			}
			for _, field := range []string{"label", "folder"} {
				for _, name := range []string{pair[0], pair[1]} {
					values := url.Values{}
					values.Set(field, name)
					values.Set("limit", "20")
					values.Set("subject", "unicode aggregate name")
					seen := []string{}
					for pageNumber := 0; pageNumber < 2; pageNumber++ {
						w = httptest.NewRecorder()
						a.handleAllMailMessages(w, benchHandlerReq(t, user, "/api/mail/messages-all?"+values.Encode()))
						var page mailMessagePage
						wantItems := min(20, len(messages)-pageNumber*20)
						if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.TotalCount != len(messages) || len(page.Items) != wantItems {
							t.Errorf("%s=%q page %d HTTP %d: total=%d items=%d, want total=%d items=%d", field, name, pageNumber, w.Code, page.TotalCount, len(page.Items), len(messages), wantItems)
							break
						}
						for _, item := range page.Items {
							seen = append(seen, item.ID)
						}
						if (pageNumber == 0) != (page.NextCursor != "") {
							t.Errorf("%s=%q page %d cursor = %q", field, name, pageNumber, page.NextCursor)
						}
						values.Set("cursor", page.NextCursor)
					}
					slices.Sort(seen)
					want := slices.Clone(messages)
					slices.Sort(want)
					if !slices.Equal(seen, want) {
						t.Errorf("%s=%q messages = %v, want %v", field, name, seen, want)
					}
				}
			}
		})
	}
}

func TestRemoveAggregateLabelUsesUnicodeNameKey(t *testing.T) {
	a, user, mailboxes, messages := seedAggregateNamePair(t, "École", "école", 1)
	ctx := t.Context()
	duplicate, err := a.ensureLabel(ctx, mailboxes[0], "école", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.ensureLabel(ctx, mailboxes[0], "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{duplicate.ID, other.ID} {
		if err := a.addMessageLabel(ctx, messages[0], id); err != nil {
			t.Fatal(err)
		}
	}
	// Removing a merged label clears every matching local spelling and can be retried.
	for attempt := 0; attempt < 2; attempt++ {
		req := benchHandlerReq(t, user, "/api/mail/messages/"+messages[0]+"/labels/"+url.PathEscape("all:école"))
		req.Method = http.MethodDelete
		route := chi.NewRouteContext()
		route.URLParams.Add("id", messages[0])
		route.URLParams.Add("labelID", "all:école")
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		a.handleRemoveMessageLabel(w, req)
		var response struct{ Labels []MailLabel }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Labels) != 1 || response.Labels[0].ID != other.ID {
			t.Errorf("attempt %d HTTP %d: %s", attempt, w.Code, w.Body.String())
		}
	}
	labels, err := a.labelsForMessage(ctx, messages[1])
	if err != nil || len(labels) != 1 || strings.ToLower(labels[0].Name) != "école" {
		t.Fatalf("other message labels = %+v, err = %v", labels, err)
	}
}

func TestAggregateUnicodeNamesStayDistinct(t *testing.T) {
	for _, pair := range [][2]string{{"École", "Ecole"}, {"Straße", "STRASSE"}, {"Σ", "ς"}} {
		t.Run(pair[0]+"_"+pair[1], func(t *testing.T) {
			a, user, _, messages := seedAggregateNamePair(t, pair[0], pair[1], 1)
			w := httptest.NewRecorder()
			a.handleAllMailLabels(w, benchHandlerReq(t, user, "/api/mail/labels-all"))
			var labels struct{ Items []MailLabel }
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &labels) != nil || len(labels.Items) != 2 {
				t.Fatalf("labels HTTP %d: %s", w.Code, w.Body.String())
			}
			for _, field := range []string{"label", "folder"} {
				for i, name := range pair {
					values := url.Values{}
					values.Set(field, name)
					w = httptest.NewRecorder()
					a.handleAllMailMessages(w, benchHandlerReq(t, user, "/api/mail/messages-all?"+values.Encode()))
					var page mailMessagePage
					if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.TotalCount != 1 || len(page.Items) != 1 || page.Items[0].ID != messages[i] {
						t.Errorf("%s=%q HTTP %d: total=%d items=%d, want only %s", field, name, w.Code, page.TotalCount, len(page.Items), messages[i])
					}
				}
			}
		})
	}
}

func TestAggregateUnicodeNamesAfterReconnect(t *testing.T) {
	a, user, mailboxes, _ := seedAggregateNamePair(t, "École", "école", 1)
	// Existing imported names can contain the whitespace already trimmed by sidebars.
	for _, query := range []string{
		`UPDATE mail_labels SET name='  École  ' WHERE mailbox_id=? AND name='École'`,
		`UPDATE folders SET name='  École  ' WHERE mailbox_id=? AND name='École'`,
	} {
		if _, err := a.db.Exec(query, mailboxes[0]); err != nil {
			t.Fatal(err)
		}
	}
	// Each query must work on a newly opened SQLite connection.
	a.db.SetMaxIdleConns(0)
	for _, field := range []string{"label", "folder"} {
		values := url.Values{}
		values.Set(field, "école")
		w := httptest.NewRecorder()
		a.handleAllMailMessages(w, benchHandlerReq(t, user, "/api/mail/messages-all?"+values.Encode()))
		var page mailMessagePage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.TotalCount != 2 || len(page.Items) != 2 {
			t.Errorf("%s after reconnect HTTP %d: total=%d items=%d", field, w.Code, page.TotalCount, len(page.Items))
		}
	}
}
