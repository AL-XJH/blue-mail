package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestContactListFullBookMatchesPagesAcrossBlocks(t *testing.T) {
	a, user, state := timedContactListApp(t)
	seedSparseContactBook(t, a, user.ID, 1057)
	for _, count := range []int{0, 1, 255, 256, 257, 511, 512, 513, 1057} {
		if _, err := a.db.Exec(`UPDATE contacts SET note=CASE WHEN CAST(SUBSTR(id,8) AS INTEGER)<? THEN ? ELSE '' END`, count, "报告\n\"detail\""); err != nil {
			t.Fatal(err)
		}
		for _, revision := range []string{"false", "true"} {
			t.Run(fmt.Sprintf("%d/revision=%s", count, revision), func(t *testing.T) {
				base := "/api/me/contacts?hasNote=true&sortBy=email&sortOrder=desc&includeRevision=" + revision
				read := func(target string) []contactView {
					t.Helper()
					rec := httptest.NewRecorder()
					a.handleListContacts(rec, benchHandlerReq(t, user, target))
					var out struct {
						Items []contactView `json:"items"`
					}
					if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || out.Items == nil {
						t.Fatalf("status=%d err=%v", rec.Code, err)
					}
					return out.Items
				}
				all := read(base)
				pages := []contactView{}
				for offset := 0; offset < count; offset += 200 {
					pages = append(pages, read(fmt.Sprintf("%s&limit=200&offset=%d", base, offset))...)
				}
				if len(all) != count || !reflect.DeepEqual(all, pages) {
					t.Fatalf("full book differs from paged snapshots: full=%d paged=%d want=%d", len(all), len(pages), count)
				}
				for _, item := range all {
					wantRevision := ""
					if revision == "true" {
						wantRevision = contactRevision(item.Contact)
					}
					if item.Revision != wantRevision {
						t.Fatal("contact revision differs from its returned snapshot")
					}
				}
			})
		}
	}
	state.failClose = true
	rec := httptest.NewRecorder()
	a.handleListContacts(rec, benchHandlerReq(t, user, "/api/me/contacts?includeRevision=true"))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "sparse-") {
		t.Fatalf("large result close failure returned partial contacts: status=%d", rec.Code)
	}
}

func BenchmarkContactListFullBook(b *testing.B) {
	for _, count := range []int{10, 2000, 20000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			a := benchNewApp(b)
			stopTestWorkers(a)
			user := benchUser(b, a)
			seedSparseContactBook(b, a, user.ID, count)
			for _, revision := range []string{"false", "true"} {
				b.Run("revision="+revision, func(b *testing.B) {
					req := benchHandlerReq(b, user, "/api/me/contacts?includeRevision="+revision)
					b.ReportAllocs()
					for b.Loop() {
						rec := httptest.NewRecorder()
						a.handleListContacts(rec, req)
						if rec.Code != http.StatusOK {
							b.Fatalf("status=%d", rec.Code)
						}
					}
				})
			}
		})
	}
}
