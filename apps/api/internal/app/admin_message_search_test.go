package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestMessageListSearchMatchesLiteralCharacters(t *testing.T) {
	check := func(t *testing.T, a *App) {
		t.Helper()
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := a.db.ExecContext(t.Context(), query, args...); err != nil {
				t.Fatal(err)
			}
		}
		const stamp = "2026-01-01T00:00:00Z"
		domain := newID("search")
		// Admin search spans mailboxes, so isolate search terms on a reused database.
		literal := `Team_100%!\Blue` + domain
		exec("INSERT INTO domains(id,name,dkim_selector,dkim_public_key,dkim_private_key,created_at,updated_at) VALUES (?,?,'','','',?,?)", domain, domain+".test", stamp, stamp)
		t.Cleanup(func() {
			if _, err := a.db.Exec("DELETE FROM domains WHERE id=?", domain); err != nil {
				t.Error(err)
			}
		})
		mailbox := func(local string) (user, box, folder string) {
			t.Helper()
			user, box, folder = newID("user"), newID("box"), newID("folder")
			address := local + "@" + domain + ".test"
			exec("INSERT INTO users(id,email,display_name,role,password_hash,created_at,updated_at) VALUES (?,?,'','user','',?,?)", user, address, stamp, stamp)
			t.Cleanup(func() {
				if _, err := a.db.Exec("DELETE FROM users WHERE id=?", user); err != nil {
					t.Error(err)
				}
			})
			exec("INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,created_at,updated_at) VALUES (?,?,?,?,?,'','',?,?)", box, user, domain, local, address, stamp, stamp)
			exec("INSERT INTO folders(id,mailbox_id,name,role,created_at) VALUES (?,?,'Inbox','inbox',?)", folder, box, stamp)
			return
		}
		addMessage := func(box, folder, subject, filename string) string {
			t.Helper()
			id := newID("message")
			exec(`INSERT INTO messages(id,mailbox_id,folder_id,message_uid,message_id,subject,from_addr,to_addrs,sent_at,received_at,snippet,body_text,body_html,created_at,updated_at)
				VALUES (?,?,?,?,?,?,'sender@example.test','[]',?,?,'','','',?,?)`, id, box, folder, id, id, subject, stamp, stamp, stamp, stamp)
			if filename != "" {
				exec("INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,created_at) VALUES (?,?,?,'text/plain',0,'',?)", newID("attachment"), id, filename, stamp)
			}
			return id
		}
		owner, box, folder := mailbox("owner")
		_, otherBox, otherFolder := mailbox("other")
		_, addressBox, addressFolder := mailbox(literal)
		subject := addMessage(box, folder, "Report "+literal, "")
		attachment := addMessage(box, folder, "Attachment", literal+".txt")
		other := addMessage(otherBox, otherFolder, literal, "")
		byAddress := addMessage(addressBox, addressFolder, "Ordinary subject", "")
		for _, near := range []string{`Team_100x!\Blue`, `Teamx100%!\Blue`, `Team_100%!Blue`, `Team_100%\Blue`} {
			addMessage(box, folder, near+domain, near+domain+".txt")
		}
		address := "sales&support@" + domain + ".test"
		var byRecipient []string
		for _, column := range []string{"to_addrs", "cc_addrs", "bcc_addrs"} {
			id := addMessage(box, folder, "Recipient", "")
			exec("UPDATE messages SET "+column+"=? WHERE id=?", jsonEncode([]string{address}), id)
			byRecipient = append(byRecipient, id)
		}
		bodyMatch := addMessage(box, folder, "Body", "")
		exec("UPDATE messages SET body_text=? WHERE id=?", "Contact "+address, bodyMatch)
		byRecipient = append(byRecipient, bodyMatch)
		encodedBody := addMessage(box, folder, "JSON example", "")
		exec("UPDATE messages SET body_text=? WHERE id=?", jsonEncode([]string{address}), encodedBody)
		assertSearch := func(t *testing.T, handler http.HandlerFunc, req *http.Request, status int, want ...string) {
			t.Helper()
			w := httptest.NewRecorder()
			handler(w, req)
			if w.Code != status {
				t.Fatalf("status=%d, want %d, body=%s", w.Code, status, w.Body)
			}
			if status != http.StatusOK {
				return
			}
			var result struct{ Items []MailMessage }
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(result.Items))
			for _, item := range result.Items {
				got = append(got, item.ID)
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("search %q returned messages %v, want %v", req.URL.Query().Get("q"), got, want)
			}
		}
		q := url.QueryEscape(strings.ToUpper(literal))
		admin := func(q string) *http.Request {
			return benchHandlerReq(t, &User{Role: "admin"}, "/api/admin/messages?q="+q)
		}
		open := func(id, q string) *http.Request {
			return withChiParam(benchHandlerReq(t, &User{ID: owner}, "/api/open/v1/mailboxes/"+id+"/messages?q="+q), "id", id)
		}
		verify := func(t *testing.T) {
			t.Helper()
			t.Run("admin", func(t *testing.T) {
				assertSearch(t, a.handleAdminMessages, admin(q), http.StatusOK, subject, attachment, other, byAddress)
				assertSearch(t, a.handleAdminMessages, admin(url.QueryEscape(address)), http.StatusOK, byRecipient...)
			})
			t.Run("open-api", func(t *testing.T) {
				assertSearch(t, a.handleOpenAPIMailboxMessages, open(box, q), http.StatusOK, subject, attachment)
				assertSearch(t, a.handleOpenAPIMailboxMessages, open(box, url.QueryEscape(address)), http.StatusOK, byRecipient...)
				assertSearch(t, a.handleOpenAPIMailboxMessages, open(otherBox, q), http.StatusNotFound)
			})
		}
		if a.messageSearchFTS {
			t.Run("fts", verify)
			a.messageSearchFTS = false
		}
		t.Run("like", verify)
		tooLong := url.QueryEscape(strings.Repeat("!", 25000))
		assertSearch(t, a.handleAdminMessages, admin(tooLong), http.StatusBadRequest)
		assertSearch(t, a.handleOpenAPIMailboxMessages, open(box, tooLong), http.StatusBadRequest)
	}
	t.Run("sqlite", func(t *testing.T) {
		a, _ := countedAdminApp(t)
		check(t, a)
	})
	forEachExternalShareDatabase(t, func(t *testing.T, a *App) {
		if err := initializeExternalSchema(t.Context(), a.db, a.config().DBDriver); err != nil {
			t.Fatal(err)
		}
		check(t, a)
	})
}
