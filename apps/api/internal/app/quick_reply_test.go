package app

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const quickReplyURL = "/api/me/quick-replies"

func TestQuickReplyLifecycle(t *testing.T) {
	a := newTestApp(t)
	owner, other := searchTestUsers(t, a)
	if items := searchTestList[quickReply](t, owner, quickReplyURL); len(items) != 0 {
		t.Fatal(items)
	}
	const input = `{"name":"  Welcome ","subject":" Re: {{topic}} ","body":"  {{name}}，你好！\n{{topic}}\n"}`
	var first, retry, second, edited quickReply
	owner.check(t, "POST", quickReplyURL, input, 201, &first)
	if first.ID == "" || first.Revision == "" || first.Name != "Welcome" || first.Subject != "Re: {{topic}}" || first.Body != "  {{name}}，你好！\n{{topic}}\n" || first.CreatedAt.IsZero() || first.UpdatedAt != first.CreatedAt || !slices.Equal(first.Variables, []string{"topic", "name"}) {
		t.Fatalf("created: %+v", first)
	}
	path := quickReplyURL + "/" + first.ID
	owner.check(t, "POST", quickReplyURL, input, 200, &retry)
	if !reflect.DeepEqual(retry, first) {
		t.Fatal("retry changed receipt")
	}
	owner.check(t, "POST", quickReplyURL, `{"name":"welcome","body":"different"}`, 409, nil)
	owner.check(t, "POST", quickReplyURL, `{"name":"Thanks","body":"Thank you."}`, 201, &second)
	if second.Variables == nil || len(second.Variables) != 0 || second.Subject != "" {
		t.Fatal(second)
	}
	owner.check(t, "POST", path, `{"name":"THANKS"}`, 409, nil)
	owner.check(t, "POST", path, jsonEncode(map[string]string{"subject": "", "revision": first.Revision}), 200, &edited)
	if edited.Subject != "" || edited.Name != first.Name || edited.Body != first.Body || edited.ID != first.ID || edited.CreatedAt != first.CreatedAt || edited.Revision == first.Revision || !slices.Equal(edited.Variables, []string{"name", "topic"}) {
		t.Fatalf("partial edit: %+v", edited)
	}
	owner.check(t, "POST", path, `{"subject":""}`, 200, &retry)
	if !reflect.DeepEqual(edited, retry) {
		t.Fatal("retry changed revision")
	}
	owner.check(t, "POST", path, jsonEncode(map[string]string{"name": "older", "revision": first.Revision}), 409, nil)
	owner.check(t, "DELETE", path+"?revision="+first.Revision, "", 409, nil)
	owner.check(t, "DELETE", path+"?revision=a&revision=b", "", 400, nil)
	owner.check(t, "GET", path, "", 200, &retry)
	if !reflect.DeepEqual(edited, retry) {
		t.Fatal("stale edit applied")
	}
	if items := searchTestList[quickReply](t, owner, quickReplyURL); !reflect.DeepEqual(items, []quickReply{edited, second}) {
		t.Fatalf("wrong order or contents: %+v", items)
	}
	if items := searchTestList[quickReply](t, other, quickReplyURL); len(items) != 0 {
		t.Fatal("shared private template")
	}
	other.check(t, "GET", path, "", 404, nil)
	other.check(t, "POST", path, `{"body":"replace"}`, 404, nil)
	other.check(t, "DELETE", path, "", 404, nil)
	other.check(t, "POST", quickReplyURL, input, 201, nil)
	owner.check(t, "DELETE", path+"?revision="+edited.Revision, "", 200, nil)
	owner.check(t, "DELETE", path, "", 404, nil)
	owner.check(t, "GET", path, "", 404, nil)
	owner.check(t, "POST", path, input, 404, nil)
	if items := searchTestList[quickReply](t, other, quickReplyURL); len(items) != 1 || items[0].ID == first.ID {
		t.Fatal("unexpected other account content")
	}
	if _, err := a.db.Exec(`DELETE FROM users WHERE id='search_user'`); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := a.db.QueryRow(`SELECT group_concat(id) FROM quick_replies`).Scan(&left); err != nil || left != second.ID {
		t.Fatalf("cascade left %q, %v", left, err)
	}
}

func TestQuickReplyRequestValidation(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	var item quickReply
	owner.check(t, "POST", quickReplyURL, `{"name":"Valid","body":"saved"}`, 201, &item)
	path := quickReplyURL + "/" + item.ID
	for _, body := range []string{`{}`, `null`, `{"name":" "}`, `{"body":""}`, `{"subject":"\n"}`, `{"subject":"x\r\nbcc: test"}`, `{"body":"{{bad key}}"}`, `{"name":"test\u202e"}`, `{"body":"\u0000"}`, `{"body":"ok","userId":"other"}`, `{"name":1}`, `{"name":"x"}{}`,
		jsonEncode(map[string]string{"name": strings.Repeat("字", quickReplyNameLimit+1)}),
		jsonEncode(map[string]string{"subject": strings.Repeat("字", quickReplySubjectLimit+1)}),
		jsonEncode(map[string]string{"body": strings.Repeat("字", quickReplyBodyLimit+1)}),
	} {
		owner.check(t, "POST", path, body, 400, nil)
	}
	for _, body := range []string{`{"name":"x"}`, `{"body":"y"}`, `{"name":"x","body":"ok","revision":"v"}`} {
		owner.check(t, "POST", quickReplyURL, body, 400, nil)
	}
	owner.check(t, "POST", path, `{"name":"x"}`+strings.Repeat(" ", quickReplyRequestBytes), 413, nil)
	if got := searchTestList[quickReply](t, owner, quickReplyURL); !reflect.DeepEqual(got, []quickReply{item}) {
		t.Fatal("failed edit changed storage")
	}
	owner.check(t, "POST", path, jsonEncode(map[string]string{"name": strings.Repeat("字", quickReplyNameLimit), "subject": strings.Repeat("字", quickReplySubjectLimit), "body": strings.Repeat("字", quickReplyBodyLimit)}), 200, nil)
}

func TestQuickReplyQuota(t *testing.T) {
	owner, other := searchTestUsers(t, newTestApp(t))
	var item quickReply
	for i := range maxQuickReplies {
		owner.check(t, "POST", quickReplyURL, fmt.Sprintf(`{"name":"name%d","body":"text"}`, i), 201, &item)
	}
	const extra = `{"name":"extra","body":"extra"}`
	owner.check(t, "POST", quickReplyURL, extra, 409, nil)
	owner.check(t, "POST", quickReplyURL, `{"name":"name0","body":"text"}`, 200, nil)
	other.check(t, "POST", quickReplyURL, extra, 201, nil)
	owner.check(t, "POST", quickReplyURL+"/"+item.ID, `{"body":"new"}`, 200, nil)
	owner.check(t, "DELETE", quickReplyURL+"/"+item.ID, "", 200, nil)
	owner.check(t, "POST", quickReplyURL, extra, 201, nil)
	if got := searchTestList[quickReply](t, owner, quickReplyURL); len(got) != maxQuickReplies {
		t.Fatal(len(got))
	}
}
