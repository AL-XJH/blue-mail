package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

func newDeliveryIMAPClient(t testing.TB, caps imap.CapSet) *imapclient.Client {
	t.Helper()
	return newDeliveryIMAPClientWithTrace(t, caps, nil)
}

func newDeliveryIMAPClientWithTrace(t testing.TB, caps imap.CapSet, trace *remoteAttachmentTestTrace) *imapclient.Client {
	t.Helper()
	memServer := imapmemserver.New()
	user := imapmemserver.NewUser("tester", "secret")
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatalf("create inbox: %v", err)
	}
	memServer.AddUser(user)

	srv := imapserver.New(&imapserver.Options{Caps: caps,
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return memServer.NewSession(), nil, nil
		},
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if trace != nil {
		conn = &imapCommandTraceConn{conn, trace}
	}
	client := imapclient.New(conn, nil)
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Login("tester", "secret").Wait(); err != nil {
		t.Fatalf("login: %v", err)
	}

	return client
}

func TestExternalIMAPConcurrentSnippetIsolation(t *testing.T) {
	for i := range 12 {
		marker := fmt.Sprintf("message-%02d", i)
		t.Run(marker, func(t *testing.T) {
			t.Parallel()
			raw := []byte("Subject: " + marker + "\r\nContent-Type: multipart/mixed; boundary=parts\r\n\r\n" +
				"--parts\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
				`<style>.` + marker + `{color:blue}</style><p onclick="discard()">` + marker +
				`</p><img src="cid:` + marker + `"><script>discard()</script>` +
				"\r\n--parts\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=" +
				marker + ".txt\r\n\r\n" + marker + "\r\n--parts--\r\n")
			buf := &imapclient.FetchMessageBuffer{UID: imap.UID(i + 1)}
			item := fetchBufferToExternalMessage("INBOX", 1, buf, raw)
			if item.parsed == nil || item.Subject != marker || item.Snippet != marker {
				t.Fatalf("parsed=%t subject=%q snippet=%q", item.parsed != nil, item.Subject, item.Snippet)
			}
			msg, files, err := (&App{}).externalIMAPMessageParts(item, raw, "")
			if err != nil || msg.BodyText != marker || msg.ReceivedAt.IsZero() {
				t.Fatalf("body=%q received=%v err=%v", msg.BodyText, msg.ReceivedAt, err)
			}
			if !strings.Contains(msg.BodyHTML, "."+marker+"{color:blue}") ||
				!strings.Contains(msg.BodyHTML, "cid:"+marker) || strings.Count(msg.BodyHTML, "message-") != 3 ||
				strings.Contains(msg.BodyHTML, "discard") || strings.Contains(msg.BodyHTML, "onclick") {
				t.Fatalf("unexpected sanitized HTML: %s", msg.BodyHTML)
			}
			if len(files) != 1 || files[0].Filename != marker+".txt" {
				t.Fatalf("expected only %s.txt", marker)
			}
			data, err := files[0].contentBytes()
			if err != nil || string(data) != marker {
				t.Fatalf("attachment=%q err=%v", data, err)
			}
		})
	}
}

func TestExternalIMAPSnippetPolicyReuse(t *testing.T) {
	// Compare with the cost of building one policy instead of pinning an
	// allocation count to a particular Go or bluemonday version.
	build := testing.AllocsPerRun(10, func() { NewHTMLPolicy() })
	raw := []byte("Content-Type: text/plain\r\n\r\nDigest")
	parse := testing.AllocsPerRun(10, func() {
		msg, _, err := parseExternalIMAPRawForSnippet(raw)
		if err != nil || msg.Snippet != "Digest" {
			t.Fatalf("snippet=%q err=%v", msg.Snippet, err)
		}
	})
	if parse >= build {
		t.Errorf("small snippet used %.0f allocations, building an HTML policy takes %.0f", parse, build)
	}
}

func BenchmarkExternalIMAPSnippet(b *testing.B) {
	for _, tc := range []struct{ kind, body string }{
		{"plain", "Weekly digest"},
		{"html", mailLayoutSample},
	} {
		b.Run(tc.kind, func(b *testing.B) {
			raw := []byte("Subject: Digest\r\nContent-Type: text/" + tc.kind + "; charset=utf-8\r\n\r\n" + tc.body)
			b.ReportAllocs()
			for b.Loop() {
				msg, _, err := parseExternalIMAPRawForSnippet(raw)
				if err != nil || msg.Snippet == "" {
					b.Fatalf("snippet=%q err=%v", msg.Snippet, err)
				}
			}
		})
	}
}

func BenchmarkExternalIMAPFetchRaw(b *testing.B) {
	benchmarkExternalIMAPRawFetch(b, false)
}

func BenchmarkExternalIMAPRawDownload(b *testing.B) {
	benchmarkExternalIMAPRawFetch(b, true)
}

func benchmarkExternalIMAPRawFetch(b *testing.B, downloadOnly bool) {
	for _, size := range []int{4 << 10, externalIMAPInlineBodyMaxBytes} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			client := newDeliveryIMAPClient(b, nil)
			header := []byte("From: sender@example.test\r\nSubject: fetch benchmark\r\n\r\n")
			raw := append(header, bytes.Repeat([]byte("x"), size-len(header))...)
			cmd := client.Append("INBOX", int64(size), nil)
			if _, err := cmd.Write(raw); err != nil {
				b.Fatal(err)
			}
			if err := cmd.Close(); err != nil {
				b.Fatal(err)
			}
			if _, err := cmd.Wait(); err != nil {
				b.Fatal(err)
			}
			remote := &goExternalIMAPClient{client: client, maxMessageBytes: int64(size)}
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				var got []byte
				var err error
				if downloadOnly {
					got, _, err = fetchExternalIMAPDownload(b.Context(), remote, "INBOX", 1)
				} else {
					got, _, err = remote.FetchRaw(b.Context(), "INBOX", 1)
				}
				if err != nil || len(got) != size {
					b.Fatalf("FetchRaw: bytes=%d err=%v", len(got), err)
				}
			}
		})
	}
}

func TestExternalIMAPFetchRejectsTruncatedLiteral(t *testing.T) {
	for _, size := range []int{1024, externalIMAPInlineBodyMaxBytes + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			conn, peer := net.Pipe()
			client := imapclient.New(conn, nil)
			defer client.Close()
			defer peer.Close()
			_ = peer.SetDeadline(time.Now().Add(5 * time.Second))
			go func() {
				defer peer.Close()
				fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				lines := bufio.NewScanner(peer)
				for lines.Scan() {
					tag, command, _ := strings.Cut(lines.Text(), " ")
					switch {
					case strings.HasPrefix(command, "SELECT "):
						fmt.Fprintf(peer, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] selected\r\n%s OK selected\r\n", tag)
					case strings.HasPrefix(command, "UID FETCH ") && strings.Contains(command, "BODY.PEEK"):
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 BODY[] {%d}\r\npartial", size)
						return
					case strings.HasPrefix(command, "UID FETCH "):
						fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE %d)\r\n%s OK size\r\n", size, tag)
					default:
						fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
					}
				}
			}()
			if err := client.WaitGreeting(); err != nil {
				t.Fatal(err)
			}
			remote := &goExternalIMAPClient{client: client, headerOnly: true, maxMessageBytes: int64(size)}
			raw, _, err := remote.FetchRaw(t.Context(), "INBOX", 1)
			if raw != nil || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("truncated literal: raw=%q err=%v", raw, err)
			}
		})
	}
}

func TestFetchNewInlinesSmallBodiesOnly(t *testing.T) {
	client := newDeliveryIMAPClient(t, nil)
	small := []byte("From: small@example.com\r\nSubject: small\r\n\r\nshort body\r\n")
	bigBody := bytes.Repeat([]byte("x"), int(externalIMAPInlineBodyMaxBytes)+1024)
	big := append([]byte("From: big@example.com\r\nSubject: big\r\n\r\n"), bigBody...)
	for _, raw := range [][]byte{small, big} {
		cmd := client.Append("INBOX", int64(len(raw)), nil)
		if _, err := cmd.Write(raw); err != nil {
			t.Fatalf("append write: %v", err)
		}
		if err := cmd.Close(); err != nil {
			t.Fatalf("append close: %v", err)
		}
		if _, err := cmd.Wait(); err != nil {
			t.Fatalf("append wait: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	wrapper := &goExternalIMAPClient{client: client}
	messages, err := wrapper.FetchNew(ctx, "INBOX", 0, 10)
	if err != nil {
		t.Fatalf("FetchNew: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("got %d messages, want 2", len(messages))
	}
	for _, msg := range messages {
		switch msg.Subject {
		case "small":
			if len(msg.Raw) == 0 {
				t.Fatal("small message should be fetched inline with its body")
			}
		case "big":
			if len(msg.Raw) != 0 {
				t.Fatalf("big message must not be fetched inline, got %d bytes", len(msg.Raw))
			}
		default:
			t.Fatalf("unexpected subject %q", msg.Subject)
		}
	}

	// 兼容模式不请求 ENVELOPE，同一批已下载的正文仍应直接用于导入。
	compat := &goExternalIMAPClient{client: client, headerOnly: true, maxMessageBytes: int64(len(small))}
	batch, err := compat.FetchNew(ctx, "INBOX", 0, 10)
	if err != nil || len(batch) != 2 {
		t.Fatalf("compat batch size=%d err=%v", len(batch), err)
	}
	if !bytes.Equal(batch[0].Raw, small) || batch[0].From != "small@example.com" || batch[0].Subject != "small" || batch[0].parsed == nil {
		t.Errorf("compat small from=%q subject=%q raw=%d parsed=%v", batch[0].From, batch[0].Subject, len(batch[0].Raw), batch[0].parsed != nil)
	}
	if batch[1].SizeBytes != int64(len(big)) || len(batch[1].Raw) != 0 {
		t.Errorf("compat large size=%d raw=%d", batch[1].SizeBytes, len(batch[1].Raw))
	}
	// 大邮件应该能通过 FetchRaw 单独取回，且内容完整。
	var bigUID uint32
	for _, msg := range messages {
		if msg.Subject == "big" {
			bigUID = msg.UID
		}
	}
	raw, _, err := wrapper.FetchRaw(ctx, "INBOX", bigUID)
	if err != nil {
		t.Fatalf("FetchRaw: %v", err)
	}
	if !bytes.Equal(raw, big) {
		t.Fatalf("FetchRaw returned a different body, got %d bytes, want %d", len(raw), len(big))
	}
	// 旧游标已经越过最后一封时，仍须先核对 SELECT 的 UIDVALIDITY。
	stale := withExternalIMAPUIDValidity(ctx, messages[0].UIDValidity+1)
	if _, err := wrapper.FetchNew(stale, "INBOX", bigUID, 10); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Fatalf("stale empty batch: %v", err)
	}
	if _, _, err := wrapper.FetchRaw(stale, "INBOX", bigUID); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Fatalf("stale raw fetch: %v", err)
	}
	if _, err := wrapper.FetchUnseenUIDs(stale, "INBOX"); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Fatalf("stale flag search: %v", err)
	}
	if err := wrapper.SetReadMany(stale, "INBOX", []uint32{bigUID}, true); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Errorf("stale read STORE: %v", err)
	}
	if err := wrapper.SetStarredMany(stale, "INBOX", []uint32{bigUID}, true); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Errorf("stale star STORE: %v", err)
	}
	if _, _, _, err := wrapper.MoveMessage(stale, "INBOX", bigUID, "Trash"); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Fatalf("stale MOVE: %v", err)
	}
	if _, _, err := wrapper.MoveMessages(stale, "INBOX", []uint32{bigUID}, "Trash"); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Fatalf("stale batch MOVE: %v", err)
	}
	if err := wrapper.DeleteMessage(stale, "INBOX", bigUID); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Fatalf("stale delete: %v", err)
	}
	if err := wrapper.DeleteMessages(stale, "INBOX", []uint32{bigUID}); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Fatalf("stale batch delete: %v", err)
	}
	if items, err := wrapper.FetchNew(ctx, "INBOX", 0, 10); err != nil || len(items) != 2 {
		t.Fatalf("inbox after stale commands: count=%d err=%v", len(items), err)
	}
}

func TestExternalIMAPSyncBodyBatchSize(t *testing.T) {
	trace := &remoteAttachmentTestTrace{}
	client := newDeliveryIMAPClientWithTrace(t, nil, trace)
	const folder = "INBOX"
	raw := append([]byte("Subject: large\r\n\r\n"), bytes.Repeat([]byte("x"), externalIMAPInlineBodyMaxBytes)...)
	size := int64(len(raw))
	cmd := client.Append(folder, size, nil)
	if _, err := cmd.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	a := &App{}
	a.setConfig(Config{ExternalIMAPMaxMessageMB: 3})
	remote := &goExternalIMAPClient{client: client, maxMessageBytes: size}
	batch, err := remote.FetchNew(t.Context(), folder, 0, 1)
	if err != nil || len(batch) != 1 {
		t.Fatalf("batch count=%d err=%v", len(batch), err)
	}
	item := batch[0]
	if item.UID == 0 || item.UIDValidity == 0 || item.SizeBytes != size || len(item.Raw) != 0 {
		t.Fatal("expected metadata only for a large message")
	}
	for _, tc := range []struct {
		name     string
		folder   string
		validity uint32
		reported int64
		limit    int64
		wantErr  error
		fetch    string
	}{
		{"at limit", folder, item.UIDValidity, size, size, nil, "BODY.PEEK[]"},
		{"low report", folder, item.UIDValidity, size - 1, size - 1, errExternalIMAPMessageTooLarge, "BODY.PEEK[]"},
		{"over limit", folder, item.UIDValidity, size, size - 1, errExternalIMAPMessageTooLarge, ""},
		{"changed generation", folder, item.UIDValidity + 1, size, size - 1, errExternalIMAPUIDChanged, ""},
		{"unknown generation", folder, 0, size - 1, size - 1, errExternalIMAPMessageTooLarge, "RFC822.SIZE"},
		{"other folder", "Archive", item.UIDValidity, size - 1, size - 1, errExternalIMAPMessageTooLarge, "RFC822.SIZE"},
		{"unknown size", folder, item.UIDValidity, 0, size - 1, errExternalIMAPMessageTooLarge, "RFC822.SIZE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := item
			meta.Folder, meta.UIDValidity, meta.SizeBytes = tc.folder, tc.validity, tc.reported
			remote.maxMessageBytes = tc.limit
			trace.takeCommands()
			got, body, err := a.externalIMAPMessageBody(t.Context(), remote, folder, meta)
			if !errors.Is(err, tc.wantErr) || (err != nil && body != nil) {
				t.Errorf("body bytes=%d err=%v, want %v", len(body), err, tc.wantErr)
			}
			if err == nil && (!bytes.Equal(body, raw) || got.UID != item.UID || got.SizeBytes != size || got.Subject != "large" || got.parsed == nil) {
				t.Error("large message content or metadata changed")
			}
			commands := trace.takeCommands()
			if len(commands) == 0 || commands[0] != "SELECT INBOX" {
				t.Fatalf("expected SELECT first, got %q", commands)
			}
			if tc.fetch == "" {
				if len(commands) != 1 {
					t.Errorf("unexpected FETCH after SELECT: %q", commands)
				}
			} else if len(commands) != 2 || !strings.HasPrefix(commands[1], fmt.Sprintf("UID FETCH %d ", item.UID)) ||
				!strings.Contains(commands[1], tc.fetch) || (tc.fetch == "RFC822.SIZE" && strings.Contains(commands[1], "BODY")) {
				t.Errorf("expected only %s FETCH after SELECT, got %q", tc.fetch, commands)
			}
		})
	}
}

func TestExternalIMAPSelectiveExpunge(t *testing.T) {
	for _, tc := range []struct {
		name       string
		plus, move bool
	}{{"legacy", false, false}, {"copy", true, false}, {"native", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			caps := imap.CapSet{imap.CapIMAP4rev1: {}}
			if tc.plus {
				caps[imap.CapUIDPlus] = struct{}{}
			}
			if tc.move {
				caps[imap.CapMove] = struct{}{}
			}
			client := newDeliveryIMAPClient(t, caps)
			if err := client.Create("Archive", nil).Wait(); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				raw := submissionRaw("alice@example.test", "bob@example.test", "<message@example.test>")
				cmd := client.Append("INBOX", int64(len(raw)), nil)
				if _, err := cmd.Write([]byte(raw)); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Close(); err != nil {
					t.Fatal(err)
				}
				if _, err := cmd.Wait(); err != nil {
					t.Fatal(err)
				}
			}
			c := &goExternalIMAPClient{client: client}
			ctx := t.Context()
			check := func(folder, want string) {
				t.Helper()
				if _, err := client.Select(folder, nil).Wait(); err != nil {
					t.Fatal(err)
				}
				data, err := client.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
				if err != nil {
					t.Fatal(err)
				}
				set, err := staticSearchUIDSet(data, "test")
				if err != nil || set.String() != want {
					t.Errorf("%s UIDs=%s want=%s err=%v", folder, set, want, err)
				}
			}
			check("INBOX", "1:3")
			invalid := []uint32{1, 0}
			if err := c.SetReadMany(ctx, "INBOX", invalid, true); !errors.Is(err, errExternalIMAPUIDChanged) {
				t.Fatalf("invalid read: %v", err)
			}
			if err := c.SetStarredMany(ctx, "INBOX", invalid, true); !errors.Is(err, errExternalIMAPUIDChanged) {
				t.Fatalf("invalid star: %v", err)
			}
			if _, _, err := c.MoveMessages(ctx, "INBOX", invalid, "Archive"); !errors.Is(err, errExternalIMAPUIDChanged) {
				t.Fatalf("invalid move: %v", err)
			}
			if err := c.DeleteMessages(ctx, "INBOX", invalid); !errors.Is(err, errExternalIMAPUIDChanged) {
				t.Fatalf("invalid delete: %v", err)
			}
			if err := client.Store(imap.UIDSetNum(3), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: []imap.Flag{imap.FlagDeleted}, Silent: true}, nil).Close(); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := c.MoveMessage(ctx, "INBOX", 1, "Missing"); err == nil {
				t.Fatal("move to missing folder succeeded")
			}
			check("INBOX", "1:3")
			if !tc.plus {
				if _, _, err := c.MoveMessages(ctx, "INBOX", []uint32{1}, "Archive"); err == nil {
					t.Error("unsafe MOVE accepted")
				}
				if err := c.DeleteMessage(ctx, "INBOX", 2); err == nil {
					t.Error("unsafe EXPUNGE accepted")
				}
				check("INBOX", "1:3")
				check("Archive", "")
				return
			}
			ids, validity, err := c.MoveMessages(ctx, "INBOX", []uint32{1}, "Archive")
			if err != nil || len(ids) != 1 || ids[0] != 1 || validity == 0 {
				t.Fatalf("move ids=%v validity=%d err=%v", ids, validity, err)
			}
			check("Archive", "1")
			check("INBOX", "2:3")
			if err := c.DeleteMessage(ctx, "INBOX", 2); err != nil {
				t.Fatal(err)
			}
			check("INBOX", "3")
		})
	}
}

func TestExternalIMAPInlineSizeMismatchDoesNotBlockLaterUIDs(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	a.updateConfig(func(c *Config) { c.ExternalIMAPMaxMessageMB = 1 })
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "ximap_inline_size", mb.UserID, mb.ID)
	conn, peer := net.Pipe()
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()
	_ = peer.SetDeadline(time.Now().Add(10 * time.Second))
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		lines := bufio.NewScanner(peer)
		for lines.Scan() {
			tag, cmd, _ := strings.Cut(lines.Text(), " ")
			switch {
			case strings.HasPrefix(cmd, "SELECT "):
				fmt.Fprintf(peer, "* 2 EXISTS\r\n* OK [UIDVALIDITY 7] selected\r\n* OK [UIDNEXT 3] next\r\n%s OK selected\r\n", tag)
			case strings.HasPrefix(cmd, "UID SEARCH "):
				fmt.Fprintf(peer, "* SEARCH 1 2\r\n%s OK searched\r\n", tag)
			case strings.HasPrefix(cmd, "UID FETCH 1:2 ") && strings.Contains(cmd, "BODY.PEEK"):
				for i, raw := range []string{strings.Repeat("x", (1<<20)+1), "From: sender@example.test\r\nSubject: good\r\nMessage-ID: <good@example.test>\r\n\r\nbody"} {
					fmt.Fprintf(peer, "* %d FETCH (UID %d BODY[] {%d}\r\n%s)\r\n", i+1, i+1, len(raw), raw)
				}
				fmt.Fprintf(peer, "%s OK fetched\r\n", tag)
			case strings.HasPrefix(cmd, "UID FETCH 1:2 "):
				fmt.Fprintf(peer, "* 1 FETCH (UID 1 RFC822.SIZE 5 FLAGS ())\r\n* 2 FETCH (UID 2 RFC822.SIZE 5 FLAGS ())\r\n%s OK fetched\r\n", tag)
			default:
				fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
			}
		}
	}()
	if err := client.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	remote := &goExternalIMAPClient{client: client, headerOnly: true, maxMessageBytes: a.externalIMAPMaxMessageBytes()}
	imported, skipped, failed, err := a.syncExternalIMAPFolder(t.Context(), account, remote, externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: 7})
	if err != nil || imported != 1 || skipped != 1 || failed != 0 {
		t.Fatalf("imported=%d skipped=%d failed=%d err=%v", imported, skipped, failed, err)
	}
	state, err := a.loadExternalIMAPFolderState(t.Context(), account.ID, "INBOX")
	if err != nil || state.LastUID != 2 || !a.externalIMAPRemoteMessageExists(t.Context(), account.ID, "INBOX", 7, 2) || a.externalIMAPRemoteMessageExists(t.Context(), account.ID, "INBOX", 7, 1) {
		t.Fatalf("cursor=%d err=%v", state.LastUID, err)
	}
}

func TestExternalIMAPEmptyListCannotDetachMirrors(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, account := seedExternalIMAPUIDBatch(t, a, 0)
	id := reconcileTestFolder(t, a, account.MailboxID, "Mirror Archive", "")
	reconcileTestState(t, a, account.ID, "Archive", id, 37)
	reconcileTestMessage(t, a, account.MailboxID, id, "archive@example.test")
	reconcileTestMapping(t, a, account.ID, "Archive", 37, 52, "archive@example.test")
	conn, peer := net.Pipe()
	defer peer.Close()
	client := imapclient.New(conn, nil)
	defer client.Close()
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		lines := bufio.NewScanner(peer)
		for lines.Scan() {
			tag, cmd, _ := strings.Cut(lines.Text(), " ")
			switch {
			case strings.HasPrefix(cmd, "LIST "):
				fmt.Fprintf(peer, "* LIST (\\Noselect) \"/\" [Gmail]\r\n%s OK listed\r\n", tag)
			case cmd == "LOGOUT":
				fmt.Fprintf(peer, "* BYE bye\r\n%s OK logout\r\n", tag)
				return
			default:
				fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
			}
		}
	}()
	if err := client.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	a.externalIMAP = &externalIMAPWorkerTestFactory{client: &goExternalIMAPClient{client: client}}
	run, err := a.syncExternalIMAPAccount(t.Context(), account.ID)
	if err == nil || run.Status != "failed" {
		t.Errorf("empty LIST run=%+v err=%v", run, err)
	}
	state, err := a.loadExternalIMAPFolderState(t.Context(), account.ID, "Archive")
	if err != nil || state.LocalFolderID != id || !a.externalIMAPRemoteMessageExists(t.Context(), account.ID, "Archive", 37, 52) {
		t.Fatalf("archive state=%+v err=%v", state, err)
	}
}
