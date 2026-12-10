package app

import (
	"fmt"
	"testing"
)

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
