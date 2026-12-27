package app

import (
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestSignatureWritesUseCurrentMailboxAndDefaults(t *testing.T) {
	for _, scenario := range []string{"rename", "deleted-default-target", "moved-default-target", "mailbox-disabled"} {
		t.Run(scenario, func(t *testing.T) {
			a := newTestApp(t)
			stopTestWorkers(a)
			owner, box := defaultAdminUserAndMailbox(t, a)
			for _, id := range []string{"first", "second", "global"} {
				scope := box.ID
				if id == "global" {
					scope = ""
				}
				now := messageTimestamp(a.now())
				if _, err := a.db.Exec("INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)", id, owner.ID, scope, id, "old", boolInt(id != "second"), now, now); err != nil {
					t.Fatal(err)
				}
			}
			worker := interleaveBeforeTransaction(t, a, func() {
				var err error
				switch scenario {
				case "rename":
					_, err = a.db.Exec("UPDATE mail_signatures SET content='new',is_default=CASE WHEN id='second' THEN 1 ELSE 0 END WHERE mailbox_id=?", box.ID)
				case "deleted-default-target":
					_, err = a.db.Exec("DELETE FROM mail_signatures WHERE id='second'")
				case "moved-default-target":
					_, err = a.db.Exec("UPDATE mail_signatures SET mailbox_id='' WHERE id='second'")
				case "mailbox-disabled":
					_, err = a.db.Exec("UPDATE mailboxes SET status='disabled' WHERE id=?", box.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			router := chi.NewRouter()
			router.Post("/signatures", worker.handleCreateSignature)
			router.Post("/signatures/{id}", worker.handleUpdateSignature)
			router.Post("/signatures/{id}/default", worker.handleSetDefaultSignature)
			path, body, want := "/signatures/second/default", "", 200
			wantDefault := "first"
			switch scenario {
			case "rename":
				path, body, wantDefault = "/signatures/first", `{"name":"renamed"}`, "second"
			case "deleted-default-target":
				want = 404
			case "mailbox-disabled":
				path, body, want = "/signatures", jsonEncode(map[string]any{"name": "created", "content": "text", "mailboxId": box.ID, "isDefault": true}), 404
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, adminMutationRequest(owner, path, body))
			var local, global int
			var current, content string
			err := a.db.QueryRow("SELECT COUNT(CASE WHEN mailbox_id=? AND is_default=1 THEN 1 END),COUNT(CASE WHEN mailbox_id='' AND is_default=1 THEN 1 END),COALESCE(MAX(CASE WHEN mailbox_id=? AND is_default=1 THEN id END),''),MAX(CASE WHEN id='first' THEN content END) FROM mail_signatures WHERE user_id=?", box.ID, box.ID, owner.ID).Scan(&local, &global, &current, &content)
			if err != nil || local != 1 || global != 1 || current != wantDefault || w.Code != want || scenario == "rename" && content != "new" {
				t.Fatalf("status=%d want=%d defaults=%d/%d current=%s content=%s err=%v", w.Code, want, local, global, current, content, err)
			}
		})
	}
}
