package app

import (
	"testing"

	"github.com/emersion/go-imap/v2"
)

// ESEARCH 服务端零命中时只回 `* ESEARCH (TAG "…") UID`，All 为 nil。
// 那不是错误，是空集合——否则 Gmail 上没有星标/没有未读的文件夹每轮同步都会报错。
func TestStaticSearchUIDSetHandlesEmptyESearchResult(t *testing.T) {
	set, err := staticSearchUIDSet(&imap.SearchData{}, "flagged")
	if err != nil {
		t.Fatalf("empty ESEARCH result should not be an error, got %v", err)
	}
	if len(set) != 0 {
		t.Fatalf("expected empty set, got %v", set)
	}

	uidSet := imap.UIDSet{}
	uidSet.AddRange(imap.UID(3), imap.UID(5))
	set, err = staticSearchUIDSet(&imap.SearchData{All: uidSet}, "flagged")
	if err != nil {
		t.Fatalf("static uid set rejected: %v", err)
	}
	if len(set) != 1 || set[0].Start != 3 || set[0].Stop != 5 {
		t.Fatalf("unexpected set %v", set)
	}
}

func TestStaticSearchUIDSetRejectsWrongKinds(t *testing.T) {
	if _, err := staticSearchUIDSet(nil, "unseen"); err == nil {
		t.Fatal("nil search data should be an error")
	}
	if _, err := staticSearchUIDSet(&imap.SearchData{All: imap.SearchRes()}, "unseen"); err == nil {
		t.Fatal("dynamic (SEARCHRES) set should be an error")
	}
	seqSet := imap.SeqSet{}
	seqSet.AddRange(1, 4)
	if _, err := staticSearchUIDSet(&imap.SearchData{All: seqSet}, "unseen"); err == nil {
		t.Fatal("sequence-number set should be an error")
	}
}
