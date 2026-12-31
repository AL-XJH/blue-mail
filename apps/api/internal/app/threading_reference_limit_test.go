package app

import (
	"fmt"
	"strings"
	"testing"
)

func TestLongReferencesReuseFirstLocalThread(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	insertSearchProbeMessage(t, a, mb.ID, inbox, "<root@example.test>", "root", nil, nil)
	reply := func(header string, refs []string) string {
		t.Helper()
		raw := "From: sender@example.test\r\nMessage-ID: " + header +
			"\r\nIn-Reply-To: " + refs[len(refs)-1] + "\r\nReferences: " + strings.Join(refs, "\r\n ") + "\r\n\r\nreply"
		msg, _, err := a.parseMaildirMessage([]byte(raw), mb.Address)
		if err != nil {
			t.Fatal(err)
		}
		msg.MailboxID, msg.FolderID = mb.ID, inbox
		id, err := a.insertMessage(t.Context(), msg, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := reply("<first@example.test>", []string{"<root@example.test>"})
	refs := []string{"<FIRST@example.test>"}
	for i := 1; i <= maxThreadReferenceIDs; i++ {
		refs = append(refs, fmt.Sprintf("<gap-%d@example.test>", i))
	}
	for _, n := range []int{maxThreadReferenceIDs, maxThreadReferenceIDs + 1} {
		id := reply(fmt.Sprintf("<reply-%d@example.test>", n), refs[:n])
		page := getMailMessagePage(t, client, "/api/mail/messages/"+first+"/thread")
		if !mailPageContains(page.Items, id) {
			t.Errorf("%d references: reply missing from original thread (%d members)", n, len(page.Items))
		}
	}

	// The last of the 32 recent candidates still takes precedence over the first reference.
	insertSearchProbeMessage(t, a, mb.ID, inbox, refs[1], "recent", nil, nil)
	check := func(want string) {
		t.Helper()
		got, err := a.resolveThreadID(t.Context(), mb.ID, "<next@example.test>", refs[len(refs)-1], strings.Join(refs, " "))
		if err != nil || got != want {
			t.Fatalf("thread=%q, want %q, err=%v", got, want, err)
		}
	}
	check("gap-1@example.test")
	// Conflicting copies of the first reference leave only the original fallback ID.
	refs[1] = "<missing@example.test>"
	insertSearchProbeMessage(t, a, mb.ID, inbox, refs[0], "other thread", nil, nil)
	check("first@example.test")
}

// TestThreadLookupOrderKeepsParentAndNewestReferences 锁住长线程的引用查询顺序。
// 旧实现把 References 排在父邮件前面再从尾部截断，长线程（≥32 条引用，Gmail、
// Outlook 常见）会丢掉 In-Reply-To 和最近几层，回复被归成新线程。
func TestThreadLookupOrderKeepsParentAndNewestReferences(t *testing.T) {
	refs := make([]string, 0, 40)
	for i := 0; i < 40; i++ {
		refs = append(refs, fmt.Sprintf("ref-%02d@example.test", i))
	}
	refs = append(refs, "in-reply-to@example.test")
	parents := []string{"parent@example.test"}

	order := threadLookupOrder(refs, parents)
	if len(order) != len(refs)+1 {
		t.Fatalf("order should hold every unique id, got %d", len(order))
	}
	if order[0] != "parent@example.test" {
		t.Fatalf("parent must be queried first, got %q", order[0])
	}
	if order[1] != "in-reply-to@example.test" {
		t.Fatalf("newest reference must follow the parent, got %q", order[1])
	}

	capped := capThreadReferenceIDs(order, maxThreadReferenceIDs)
	if len(capped) != maxThreadReferenceIDs {
		t.Fatalf("cap not applied: %d", len(capped))
	}
	for _, want := range []string{"parent@example.test", "in-reply-to@example.test"} {
		found := false
		for _, id := range capped {
			if id == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s was truncated out of the lookup set", want)
		}
	}
	// 截断必须从最老的祖先开始丢：最早那条引用不该留在集合里。
	for _, id := range capped {
		if id == refs[0] {
			t.Fatalf("oldest ancestor %q should be the first dropped", refs[0])
		}
	}
}

func TestThreadLookupOrderDeduplicatesParent(t *testing.T) {
	order := threadLookupOrder([]string{"a@example.test", "b@example.test"}, []string{"b@example.test"})
	if len(order) != 2 || order[0] != "b@example.test" || order[1] != "a@example.test" {
		t.Fatalf("duplicate parent should collapse and keep newest-first order: %v", order)
	}
}
