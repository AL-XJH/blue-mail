package app

import (
	"reflect"
	"testing"
)

func TestQuickReplyVersionedEditRetry(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	for _, tc := range []struct {
		name, changed, unrelated string
		patch                    map[string]string
	}{
		{"name", "name", "body", map[string]string{"name": "  Renamed reply  "}},
		{"subject", "subject", "body", map[string]string{"subject": "  Changed subject  "}},
		{"body", "body", "subject", map[string]string{"body": "Changed {{person}} body"}},
		{"combined", "body", "", map[string]string{"name": "Combined reply", "subject": "Changed subject", "body": "Changed body"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var original quickReply
			owner.check(t, "POST", quickReplyURL, jsonEncode(map[string]string{
				"name": "Original " + tc.name, "subject": "Original subject", "body": "Original body",
			}), 201, &original)
			path := quickReplyURL + "/" + original.ID
			tc.patch["revision"] = original.Revision
			request := jsonEncode(tc.patch)
			var edited, retry quickReply
			owner.check(t, "POST", path, request, 200, &edited)
			if edited.Revision == original.Revision {
				t.Fatal("edit did not advance revision")
			}
			owner.check(t, "POST", path, request, 200, &retry)
			if !reflect.DeepEqual(retry, edited) {
				t.Fatalf("retry changed receipt: got %+v; want %+v", retry, edited)
			}
			latest := edited
			if tc.unrelated != "" {
				owner.check(t, "POST", path, jsonEncode(map[string]string{
					"revision": edited.Revision, tc.unrelated: "Independent newer content",
				}), 200, &latest)
				owner.check(t, "POST", path, request, 200, &retry)
				if !reflect.DeepEqual(retry, latest) {
					t.Fatalf("retry replaced an omitted field: got %+v; want %+v", retry, latest)
				}
			}
			var newer quickReply
			owner.check(t, "POST", path, jsonEncode(map[string]string{
				"revision": latest.Revision, tc.changed: "Conflicting newer " + tc.name,
			}), 200, &newer)
			owner.check(t, "POST", path, request, 409, nil)
			owner.check(t, "GET", path, "", 200, &retry)
			if !reflect.DeepEqual(retry, newer) {
				t.Fatal("conflicting retry changed the stored reply")
			}
		})
	}
}
