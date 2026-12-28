package app

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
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

// 通过真实的 go-imap 客户端读取范围压缩的 ESEARCH 响应。
func flagSearchClient(tb testing.TB, ranges string) *goExternalIMAPClient {
	tb.Helper()
	conn, peer := net.Pipe()
	client := imapclient.New(conn, nil)
	tb.Cleanup(func() { peer.Close(); client.Close() })
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1 ESEARCH] ready\r\n")
		lines := bufio.NewScanner(peer)
		for lines.Scan() {
			tag, cmd, _ := strings.Cut(lines.Text(), " ")
			switch {
			case strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprintf(peer, "* 1000000 EXISTS\r\n* OK [UIDVALIDITY 7] selected\r\n%s OK selected\r\n", tag)
			case strings.HasPrefix(cmd, "UID SEARCH "):
				fmt.Fprintf(peer, "* ESEARCH (TAG %q) UID ALL %s\r\n%s OK searched\r\n", tag, ranges, tag)
			default:
				fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
			}
		}
	}()
	if err := client.WaitGreeting(); err != nil {
		tb.Fatal(err)
	}
	return &goExternalIMAPClient{client: client}
}

func BenchmarkExternalIMAPCompressedFlags(b *testing.B) {
	c := flagSearchClient(b, "1:1000000")
	ctx := withExternalIMAPUIDValidity(b.Context(), 7)
	for b.Loop() {
		unseen, err := c.FetchUnseenUIDs(ctx, "INBOX")
		if err != nil || !unseen.Contains(1000000) {
			b.Fatalf("missing range end: %v", err)
		}
	}
}

func TestExternalIMAPCompressedFlagRanges(t *testing.T) {
	c := flagSearchClient(t, "1:999998,4294967294:4294967295")
	ctx := withExternalIMAPUIDValidity(t.Context(), 7)
	for _, fetch := range []func(context.Context, string) (imap.UIDSet, error){c.FetchUnseenUIDs, c.FetchFlaggedUIDs} {
		set, err := fetch(ctx, "INBOX")
		if err != nil || len(set) != 2 || !set.Contains(1) || !set.Contains(999998) || set.Contains(999999) || !set.Contains(4294967295) {
			t.Fatalf("ranges=%v err=%v", set, err)
		}
	}
}

func TestExternalIMAPSearchWithoutUIDNext(t *testing.T) {
	conn, peer := net.Pipe()
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		lines := bufio.NewScanner(peer)
		for lines.Scan() {
			tag, cmd, _ := strings.Cut(lines.Text(), " ")
			switch {
			case strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprintf(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] selected\r\n%s OK selected\r\n", tag)
			case strings.HasPrefix(cmd, "UID SEARCH "):
				if strings.Contains(cmd, "18:4294967295") {
					fmt.Fprintf(peer, "* SEARCH\r\n%s OK searched\r\n", tag)
				} else {
					fmt.Fprintf(peer, "* SEARCH 17\r\n%s OK searched\r\n", tag)
				}
			case strings.HasPrefix(cmd, "UID FETCH "):
				fmt.Fprintf(peer, "* 1 FETCH (UID 17 RFC822.SIZE 3000000 FLAGS ())\r\n%s OK fetched\r\n", tag)
			default:
				fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
			}
		}
	}()
	if err := client.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	c := &goExternalIMAPClient{client: client}
	ctx := withExternalIMAPUIDValidity(t.Context(), 7)
	batch, err := c.FetchNew(ctx, "INBOX", 16, 1)
	if err != nil || len(batch) != 1 || batch[0].UID != 17 {
		t.Fatalf("pending UID lookup: batch=%v err=%v", batch, err)
	}
	batch, err = c.FetchNew(ctx, "INBOX", 17, 1)
	if err != nil || len(batch) != 0 {
		t.Fatalf("past end: batch=%v err=%v", batch, err)
	}
	list, next, total, err := c.FetchSummaries(ctx, "INBOX", "", "", 20, "")
	if err != nil || len(list) != 1 || list[0].UID != 17 || total != 1 || next != "" {
		t.Fatalf("list=%v next=%q total=%d err=%v", list, next, total, err)
	}
}

func TestExternalIMAPFilteredPagesUseSingleSearch(t *testing.T) {
	for _, tc := range []struct {
		name, caps, result, cursor, fetch, next string
		total                                   int
	}{
		{"compressed", " ESEARCH", "1:1000000,2000000:2000001", "uid:77", "58:77", "uid:57", 1000002},
		{"gap", " ESEARCH", "1:21,50:100", "37", "2:21", "uid:1", 72},
		{"legacy", "", "1 5 9 13 17", "9", "1,5,9", "", 5},
		{"before first", " ESEARCH", "10:20", "uid:5", "", "", 11},
		{"empty", " ESEARCH", "", "", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, peer := net.Pipe()
			client := imapclient.New(conn, nil)
			defer client.Close()
			defer peer.Close()
			go func() {
				defer peer.Close()
				fmt.Fprintf(peer, "* PREAUTH [CAPABILITY IMAP4rev1%s] ready\r\n", tc.caps)
				lines := bufio.NewScanner(peer)
				searched := false
				for lines.Scan() {
					tag, cmd, _ := strings.Cut(lines.Text(), " ")
					switch {
					case strings.HasPrefix(cmd, "SELECT "):
						fmt.Fprintf(peer, "* 2000001 EXISTS\r\n* OK [UIDVALIDITY 7] selected\r\n%s OK selected\r\n", tag)
					case strings.HasPrefix(cmd, "UID SEARCH ") && !searched && strings.Contains(cmd, "invoice") && strings.Contains(cmd, "FLAGGED") && !strings.Contains(cmd, " UID "):
						searched = true
						if tc.caps == "" {
							fmt.Fprintf(peer, "* SEARCH %s\r\n", tc.result)
						} else {
							all := ""
							if tc.result != "" {
								all = " ALL " + tc.result
							}
							fmt.Fprintf(peer, "* ESEARCH (TAG %q) UID%s\r\n", tag, all)
						}
						fmt.Fprintf(peer, "%s OK searched\r\n", tag)
					case tc.fetch != "" && strings.HasPrefix(cmd, "UID FETCH "+tc.fetch+" "):
						fmt.Fprintf(peer, "* 1 FETCH (UID %s FLAGS (\\Flagged))\r\n%s OK fetched\r\n", strings.FieldsFunc(tc.fetch, func(r rune) bool { return r == ':' || r == ',' })[0], tag)
					default:
						fmt.Fprintf(peer, "%s BAD unexpected command %s\r\n", tag, cmd)
					}
				}
			}()
			if err := client.WaitGreeting(); err != nil {
				t.Fatal(err)
			}
			c := &goExternalIMAPClient{client: client}
			got, next, total, err := c.FetchSummaries(t.Context(), "INBOX", "invoice", tc.cursor, 20, "starred")
			if err != nil || next != tc.next || total != tc.total || (len(got) > 0) != (tc.fetch != "") {
				t.Fatalf("items=%v next=%q total=%d err=%v", got, next, total, err)
			}
		})
	}
}

func TestExternalIMAPStructuredSearchPage(t *testing.T) {
	conn, peer := net.Pipe()
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()
	commands := make(chan string, 3)
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1 ESEARCH] ready\r\n")
		lines := bufio.NewScanner(peer)
		for lines.Scan() {
			tag, cmd, _ := strings.Cut(lines.Text(), " ")
			switch {
			case strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprintf(peer, "* 100 EXISTS\r\n* OK [UIDVALIDITY 7] selected\r\n%s OK selected\r\n", tag)
			case strings.HasPrefix(cmd, "UID SEARCH "):
				commands <- cmd
				fmt.Fprintf(peer, "* ESEARCH (TAG %q) UID ALL 2:26,80:81\r\n%s OK searched\r\n", tag, tag)
			case strings.HasPrefix(cmd, "UID FETCH 7:26 "):
				fmt.Fprintf(peer, "* 26 FETCH (UID 26 FLAGS (\\Seen \\Flagged))\r\n%s OK fetched\r\n", tag)
			default:
				fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
			}
		}
	}()
	if err := client.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	c := &goExternalIMAPClient{client: client}
	query := `FROM:"Jane Doe" subject:"Q4 forecast" body:meeting -cc:archive is:starred notes`
	items, next, total, err := c.FetchSummaries(t.Context(), "INBOX", query, "uid:31", 20, "read")
	if err != nil || len(items) != 1 || items[0].UID != 26 || !items[0].IsRead || !items[0].IsStarred || next != "uid:6" || total != 27 || len(commands) != 1 {
		t.Fatalf("items=%v next=%q total=%d searches=%d err=%v", items, next, total, len(commands), err)
	}
	cmd := <-commands
	for _, key := range []string{`FROM "Jane Doe"`, `SUBJECT "Q4 forecast"`, `BODY "meeting"`, `NOT (CC "archive")`, " FLAGGED", " SEEN", `TEXT "notes"`} {
		if !strings.Contains(cmd, key) {
			t.Fatalf("missing %q in %q", key, cmd)
		}
	}
}

func TestExternalIMAPStructuredSearchLiteralsAndRecipients(t *testing.T) {
	for _, raw := range []string{"two   words", "https://example.test/path", "from:", "-42", "is:pending", "before:bad", "has:attachment"} {
		got := externalIMAPSummarySearchCriteria(raw, "")
		if len(got.Text) != 1 || got.Text[0] != raw {
			t.Fatalf("literal %q lost: %+v", raw, got)
		}
	}
	got := externalIMAPSummarySearchCriteria(`"from:Jane Doe" is:unread is:unstarred -unknown:abc`, "")
	if len(got.Header) != 0 || len(got.NotFlag) != 2 || got.NotFlag[0] != imap.FlagSeen || got.NotFlag[1] != imap.FlagFlagged || strings.Join(got.Text, "|") != "from:Jane Doe|-unknown:abc" {
		t.Fatalf("quoted literal/flags: %+v", got)
	}
	for _, tc := range []struct{ query, headers string }{
		{"to:team", "to cc bcc"}, {"participant:team", "from to cc bcc"}, {"header-to:team", "to"}, {"reply-to:team", "reply-to"},
	} {
		got := externalIMAPSummarySearchCriteria("-"+tc.query, "")
		if len(got.Not) != 1 {
			t.Fatalf("missing exclusion for %s", tc.query)
		}
		var headers []string
		var visit func(imap.SearchCriteria)
		visit = func(c imap.SearchCriteria) {
			for _, h := range c.Header {
				if h.Value != "team" {
					t.Fatal(h)
				}
				headers = append(headers, strings.ToLower(h.Key))
			}
			for _, pair := range c.Or {
				visit(pair[0])
				visit(pair[1])
			}
		}
		visit(got.Not[0])
		if strings.Join(headers, " ") != tc.headers {
			t.Fatalf("%s headers=%v", tc.query, headers)
		}
	}
}
