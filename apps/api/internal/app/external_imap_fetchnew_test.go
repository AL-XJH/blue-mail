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
	return newDeliveryIMAPClientWithOptions(t, caps, nil)
}

func newDeliveryIMAPClientWithOptions(t testing.TB, caps imap.CapSet, options *imapclient.Options) *imapclient.Client {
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

	client, err := imapclient.DialInsecure(ln.Addr().String(), options)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Login("tester", "secret").Wait(); err != nil {
		t.Fatalf("login: %v", err)
	}

	return client
}

func BenchmarkExternalIMAPFetchRaw(b *testing.B) {
	benchmarkExternalIMAPFetch(b, false)
}

func BenchmarkExternalIMAPDownload(b *testing.B) {
	benchmarkExternalIMAPFetch(b, true)
}

func benchmarkExternalIMAPFetch(b *testing.B, download bool) {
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
				if download {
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
	trace := &remoteAttachmentTestTrace{}
	client := newDeliveryIMAPClientWithOptions(t, nil, &imapclient.Options{DebugWriter: trace})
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
	wrapper := &goExternalIMAPClient{client: client, maxMessageBytes: int64(len(big))}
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
	// Large bodies are fetched separately, using the size just obtained by FetchNew.
	a := &App{}
	a.setConfig(Config{ExternalIMAPMaxMessageMB: 3})
	large := messages[1]
	bigUID := large.UID
	trace.takeCommands()
	fetched, raw, err := a.externalIMAPMessageBody(ctx, wrapper, "INBOX", large)
	if err != nil || !bytes.Equal(raw, big) || fetched.Subject != "big" || fetched.SizeBytes != int64(len(big)) || fetched.parsed == nil {
		t.Fatalf("large message bytes=%d subject=%q size=%d err=%v", len(raw), fetched.Subject, fetched.SizeBytes, err)
	}
	commands := trace.takeCommands()
	if len(commands) != 2 || !strings.HasPrefix(commands[0], "SELECT ") || !strings.Contains(commands[1], "BODY.PEEK[]") {
		t.Errorf("expected one SELECT and one body FETCH after batch size check, got %q", commands)
	}
	// Underreported metadata never bypasses the literal limit.
	underreported := large
	underreported.SizeBytes--
	wrapper.maxMessageBytes--
	if _, raw, err := a.externalIMAPMessageBody(ctx, wrapper, "INBOX", underreported); !errors.Is(err, errExternalIMAPMessageTooLarge) || raw != nil {
		t.Fatalf("underreported size bytes=%d err=%v", len(raw), err)
	}
	trace.takeCommands()
	// No known generation means no size reuse. Reject before requesting the literal.
	underreported.UIDValidity = 0
	if _, _, err := a.externalIMAPMessageBody(ctx, wrapper, "INBOX", underreported); !errors.Is(err, errExternalIMAPMessageTooLarge) {
		t.Fatal(err)
	}
	if commands := trace.takeCommands(); len(commands) != 2 || !strings.Contains(commands[1], "RFC822.SIZE") || strings.Contains(commands[1], "BODY") {
		t.Errorf("missing size preflight for unknown UIDVALIDITY: %q", commands)
	}
	wrapper.maxMessageBytes++
	large.UIDValidity++
	if _, _, err := a.externalIMAPMessageBody(ctx, wrapper, "INBOX", large); !errors.Is(err, errExternalIMAPUIDChanged) {
		t.Fatalf("changed generation: %v", err)
	}
	if commands := trace.takeCommands(); len(commands) != 1 || !strings.HasPrefix(commands[0], "SELECT ") {
		t.Errorf("unexpected FETCH after generation change: %q", commands)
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

func TestExternalIMAPConcurrentHTMLParsing(t *testing.T) {
	for i := range 12 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			marker := fmt.Sprintf("mail-%02d", i)
			raw := []byte("Subject: " + marker + "\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
				"<p onclick=\"unsafe()\">" + marker + "</p><img src=\"cid:" + marker + "\"><script>unsafe()</script>")
			msg, _, err := parseExternalIMAPRawForSnippet(raw)
			if err != nil {
				t.Fatal(err)
			}
			if msg.Subject != marker || !strings.Contains(msg.BodyHTML, "cid:"+marker) ||
				strings.Contains(msg.BodyHTML, "unsafe") || strings.Contains(msg.BodyHTML, "onclick") ||
				strings.Contains(msg.BodyHTML, "<script") || strings.TrimSpace(msg.BodyText) != marker {
				t.Fatalf("subject=%q html=%q text=%q", msg.Subject, msg.BodyHTML, msg.BodyText)
			}
		})
	}
}

func TestExternalIMAPDownloadSizeAndSubject(t *testing.T) {
	trace := &remoteAttachmentTestTrace{}
	client := newDeliveryIMAPClientWithOptions(t, nil, &imapclient.Options{DebugWriter: trace})
	const raw = "Subject: =?UTF-8?B?5rWL6K+V6YKu5Lu2?=\r\nContent-Type: text/html\r\n\r\n<b>original</b>\r\n"
	cmd := client.Append("INBOX", int64(len(raw)), nil)
	if _, err := io.WriteString(cmd, raw); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	remote := &goExternalIMAPClient{client: client, headerOnly: true, maxMessageBytes: int64(len(raw) - 1)}
	got, _, err := fetchExternalIMAPDownload(t.Context(), remote, "INBOX", 1)
	commands := trace.takeCommands()
	if got != nil || !errors.Is(err, errExternalIMAPMessageTooLarge) || len(commands) != 2 ||
		!strings.Contains(commands[1], "RFC822.SIZE") || strings.Contains(commands[1], "BODY") {
		t.Fatalf("oversize bytes=%d err=%v commands=%q", len(got), err, commands)
	}
	remote.maxMessageBytes++
	got, subject, err := fetchExternalIMAPDownload(t.Context(), remote, "INBOX", 1)
	commands = trace.takeCommands()
	if err != nil || string(got) != raw || subject != "测试邮件" || len(commands) != 3 || strings.Contains(commands[2], "ENVELOPE") {
		t.Fatalf("download bytes=%d subject=%q err=%v commands=%q", len(got), subject, err, commands)
	}
}

func TestExternalIMAPPendingFetchTargetsOnlyRequestedUID(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	account := insertExternalIMAPPendingTestAccount(t, a, "pending-exact", mb.UserID, mb.ID)
	trace := &remoteAttachmentTestTrace{}
	client := newDeliveryIMAPClientWithOptions(t, imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapUIDPlus: {}}, &imapclient.Options{DebugWriter: trace})
	for i := range 3 {
		raw := submissionRaw("sender@example.test", "receiver@example.test", fmt.Sprintf("<retry-%d@example.test>", i))
		cmd := client.Append("INBOX", int64(len(raw)), nil)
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
	selected, err := client.Select("INBOX", nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	remote := &goExternalIMAPClient{client: client, maxMessageBytes: 1 << 20}
	if err := remote.DeleteMessage(t.Context(), "INBOX", 1); err != nil {
		t.Fatal(err)
	}
	local, err := a.ensureFolder(t.Context(), mb.ID, "Retry")
	if err != nil {
		t.Fatal(err)
	}
	folder := externalIMAPRemoteFolder{Name: "INBOX", UIDValidity: selected.UIDValidity}
	retry := func(uid uint32, wantImported, wantSkipped int) []string {
		t.Helper()
		seedExternalIMAPPendingRow(t, a, account.ID, folder.UIDValidity, uid, a.now().Add(-time.Minute))
		trace.takeCommands()
		imported, skipped, failed, stop, err := a.retryExternalIMAPPendingFetches(t.Context(), account, remote, folder, local, false)
		if err != nil || stop || failed != 0 || imported != wantImported || skipped != wantSkipped {
			t.Fatalf("uid=%d imported=%d skipped=%d failed=%d stop=%t err=%v", uid, imported, skipped, failed, stop, err)
		}
		var left int
		if err := a.db.QueryRow("SELECT COUNT(*) FROM external_imap_pending_fetches WHERE account_id=?", account.ID).Scan(&left); err != nil || left != 0 {
			t.Fatalf("pending=%d err=%v", left, err)
		}
		return trace.takeCommands()
	}
	if commands := retry(1, 0, 1); len(commands) != 2 || !strings.HasPrefix(commands[0], "SELECT ") || !strings.HasPrefix(commands[1], "UID FETCH 1 ") || strings.Contains(commands[1], "BODY") {
		t.Errorf("deleted UID must not fetch its successor: %q", commands)
	}
	if commands := retry(2, 1, 0); len(commands) != 3 || !strings.HasPrefix(commands[0], "SELECT ") || !strings.HasPrefix(commands[1], "UID FETCH 2 ") || !strings.Contains(commands[1], "RFC822.SIZE") || !strings.HasPrefix(commands[2], "UID FETCH 2 ") || !strings.Contains(commands[2], "BODY.PEEK[]") {
		t.Errorf("retry should fetch size and body directly: %q", commands)
	}
	if !a.externalIMAPRemoteMessageExists(t.Context(), account.ID, folder.Name, folder.UIDValidity, 2) || a.externalIMAPRemoteMessageExists(t.Context(), account.ID, folder.Name, folder.UIDValidity, 3) {
		t.Fatal("retry imported the wrong UID")
	}
}
