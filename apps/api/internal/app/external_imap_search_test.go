package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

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
	set, err = staticSearchUIDSet(&imap.SearchData{All: uidSet, Count: 3, Min: 3, Max: 5}, "flagged")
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
func externalESearchClient(tb testing.TB, result string) *goExternalIMAPClient {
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
				fmt.Fprintf(peer, "* ESEARCH (TAG %q) %s\r\n%s OK searched\r\n", tag, result, tag)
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

func TestExternalIMAPIncompleteESearchPreservesFlags(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	user, mb := defaultAdminUserAndMailbox(t, a)
	id, local, ids := seedExternalReadSyncAccount(t, a, mb.ID, user.ID, true, []uint32{42})
	account := externalIMAPAccountRecord{ExternalIMAPAccount: ExternalIMAPAccount{ID: id, MailboxID: mb.ID, StorageMode: externalIMAPStorageLocal, SyncReadState: true}}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7}
	for _, result := range []string{"UID COUNT 1", "UID MIN 42 MAX 42", "UID COUNT 2 ALL 41", "UID MAX 42 ALL 41"} {
		t.Run(result, func(t *testing.T) {
			if _, err := a.db.Exec("UPDATE messages SET updated_at=?,is_read=0,is_starred=1 WHERE id=?", queueTimestamp(a.now().Add(-time.Hour)), ids[0]); err != nil {
				t.Fatal(err)
			}
			client := externalESearchClient(t, result)
			n, err := a.reconcileExternalIMAPFlags(t.Context(), account, client, folder, local)
			if err == nil || n != 0 {
				t.Errorf("incomplete search changed %d messages, err=%v", n, err)
			}
			var read, star int
			if err := a.db.QueryRow("SELECT is_read,is_starred FROM messages WHERE id=?", ids[0]).Scan(&read, &star); err != nil || read != 0 || star != 1 {
				t.Fatalf("read=%d star=%d err=%v", read, star, err)
			}
		})
	}
}

func TestExternalIMAPIncrementalESearchRequiresUIDs(t *testing.T) {
	for _, result := range []string{"ALL 1:3", "UID COUNT 2"} {
		client := externalESearchClient(t, result)
		if _, err := client.FetchNew(t.Context(), "INBOX", 0, 10); err == nil {
			t.Errorf("treated %q as a completed scan", result)
		}
	}
}

func BenchmarkExternalIMAPCompressedFlags(b *testing.B) {
	c := externalESearchClient(b, "UID ALL 1:1000000")
	ctx := withExternalIMAPUIDValidity(b.Context(), 7)
	for b.Loop() {
		unseen, err := c.FetchUnseenUIDs(ctx, "INBOX")
		if err != nil || !unseen.Contains(1000000) {
			b.Fatalf("missing range end: %v", err)
		}
	}
}

func TestExternalIMAPCompressedFlagRanges(t *testing.T) {
	c := externalESearchClient(t, "UID ALL 1:999998,4294967294:4294967295")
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
	for _, raw := range []string{"two   words", "https://example.test/path", "from:", "-42", "is:pending", "before:bad", "after:2024", "on:2023-02-29", "larger:-1", "smaller:9223372036854775807GB", "has:attachment"} {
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

func TestExternalIMAPCalendarAndSizeSearch(t *testing.T) {
	client := newDeliveryIMAPClient(t, nil)
	remote := &goExternalIMAPClient{client: client}
	for i, size := range []int{1023, 1024, 1025, 2048, 2049} {
		day := time.Date(2024, 2, 27+i, 12, 0, 0, 0, time.UTC)
		const header = "Subject: invoice\r\nDate: Thu, 01 Jan 1970 00:00:00 +0000\r\n\r\n"
		raw := header + strings.Repeat("x", size-len(header)-2) + "\r\n"
		cmd := client.Append("INBOX", int64(len(raw)), &imap.AppendOptions{Time: day})
		if _, err := io.WriteString(cmd, raw); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		query, cursor, want string
		total               int
	}{
		{"on:2024-02-29", "", "[3]", 1},
		{"on:2024-02 after:2024-02-28", "", "[3 2]", 2},
		{"on:2024 before:2024-03-02 -on:2024-02", "", "[4]", 1},
		{"larger:1KB smaller:2k", "", "[3]", 1},
		{"subject:invoice -larger:1024", "", "[2 1]", 2},
		{"larger:1 larger:1k smaller:1MB smaller:2049", "uid:3", "[3]", 2},
		{"smaller:0", "", "[]", 0},
		{"larger:0 -smaller:0", "", "[5 4 3 2 1]", 5},
		{"after:2024-03-01 before:2024-03-01", "", "[]", 0},
	} {
		t.Run(tc.query, func(t *testing.T) {
			items, next, total, err := remote.FetchSummaries(t.Context(), "INBOX", tc.query, tc.cursor, 20, "")
			var ids []uint32
			for _, item := range items {
				ids = append(ids, item.UID)
			}
			if err != nil || next != "" || total != tc.total || fmt.Sprint(ids) != tc.want {
				t.Fatalf("uids=%v next=%q total=%d err=%v", ids, next, total, err)
			}
		})
	}
}

func TestExternalIMAPRelativeCalendarSearch(t *testing.T) {
	now := time.Date(2024, 3, 1, 1, 0, 0, 0, time.FixedZone("east", 8*3600))
	for value, want := range map[string]string{"TODAY": "2024-02-29", "yesterday": "2024-02-28"} {
		got, ok := externalIMAPFieldSearch("on", value, now)
		if !ok || got.Since.Format(time.DateOnly) != want || got.Before.Sub(got.Since) != 24*time.Hour {
			t.Fatalf("%s: %+v", value, got)
		}
	}
}
