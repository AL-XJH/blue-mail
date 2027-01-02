package app

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestContactGroupReadSnapshot(t *testing.T) {
	for _, detail := range []bool{false, true} {
		name := "list"
		if detail {
			name = "detail"
		}
		t.Run(name, func(t *testing.T) {
			a := newTestApp(t)
			owner, _ := searchTestUsers(t, a)
			actor, _ := defaultAdminUserAndMailbox(t, a)
			first := createGroupedContactFixture(t, owner, "first@example.test")
			second := createGroupedContactFixture(t, owner, "second@example.test")
			var group contactGroup
			owner.check(t, "POST", contactGroupPath, jsonEncode(map[string]any{
				"name": "Friends", "contactIds": []string{first.ID},
			}), 201, &group)
			groupPath := contactGroupPath + "/" + group.ID
			changed := false
			reader := adminSnapshotReader(t, a, 2, func() {
				owner.check(t, "POST", groupPath, jsonEncode(map[string]any{
					"contactIds": []string{second.ID},
				}), 200, nil)
				if w := owner.request("DELETE", contactPath+"/"+first.ID, ""); w.Code != 200 {
					t.Fatalf("delete contact: %d %s", w.Code, w.Body)
				}
				changed = true
			})
			router := chi.NewRouter()
			router.Get(contactGroupPath, reader.handleContactGroups)
			router.Get(contactGroupPath+"/{id}", reader.handleContactGroups)
			path := groupPath
			if !detail {
				path = contactGroupPath
			}
			for i, want := range []string{first.ID, second.ID} {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, benchHandlerReq(t, actor, path))
				if w.Code != 200 {
					t.Fatalf("read %d: status=%d body=%s", i, w.Code, w.Body)
				}
				var got contactGroup
				if detail {
					if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
				} else {
					var page struct{ Items []contactGroup }
					if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
						t.Fatalf("read %d: page=%+v err=%v", i, page, err)
					}
					got = page.Items[0]
				}
				if !changed || got.ID != group.ID || !slices.Equal(got.ContactIDs, []string{want}) {
					t.Errorf("read %d: group=%+v want member %s; changed=%v", i, got, want, changed)
				}
			}
		})
	}
}
