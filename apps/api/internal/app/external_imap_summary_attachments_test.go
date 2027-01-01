package app

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

func TestExternalIMAPRemoteListAttachmentMetadata(t *testing.T) {
	const plain = `("TEXT" "PLAIN" NIL NIL NIL "7BIT" 12 1)`
	const html = `("TEXT" "HTML" NIL NIL NIL "7BIT" 20 1)`
	fixtures := []struct {
		name, structure string
		hasAttachments  bool
	}{
		{"plain", plain, false},
		{"alternative", "(" + plain + html + ` "ALTERNATIVE")`, false},
		{"pdf", "(" + plain + `("APPLICATION" "PDF" ("NAME" "report.pdf") NIL NIL "BASE64" 16 NIL ("ATTACHMENT" ("FILENAME" "report.pdf"))) "MIXED")`, true},
		{"unnamed text attachment", "(" + plain + `("TEXT" "PLAIN" NIL NIL NIL "7BIT" 12 1 NIL ("ATTACHMENT" NIL)) "MIXED")`, true},
		{"inline image", "(" + html + `("IMAGE" "PNG" NIL "<logo@example.test>" NIL "BASE64" 16) "RELATED")`, true},
		{"empty named attachment", "(" + plain + `("APPLICATION" "OCTET-STREAM" ("NAME" "empty.bin") NIL NIL "7BIT" 0) "MIXED")`, true},
		{"structure omitted", "", false},
	}

	a, _, admin := newExternalReadSyncTestApp(t)
	user, mailbox := defaultAdminUserAndMailbox(t, a)
	account, _, _ := seedExternalReadSyncAccount(t, a, mailbox.ID, user.ID, false, nil)
	if _, err := a.db.Exec("UPDATE external_imap_accounts SET storage_mode='remote' WHERE id=?", account); err != nil {
		t.Fatal(err)
	}
	for _, headerOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("headerOnly=%t", headerOnly), func(t *testing.T) {
			conn, peer := net.Pipe()
			client := imapclient.New(conn, nil)
			defer client.Close()
			defer peer.Close()
			if err := peer.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
				t.Fatal(err)
			}
			commands := make(chan string, 10)
			go func() {
				defer close(commands)
				defer peer.Close()
				fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				lines := bufio.NewScanner(peer)
				for lines.Scan() {
					tag, cmd, _ := strings.Cut(lines.Text(), " ")
					commands <- cmd
					switch {
					case strings.HasPrefix(cmd, "SELECT "):
						fmt.Fprintf(peer, "* %d EXISTS\r\n* OK [UIDVALIDITY 7] selected\r\n* OK [UIDNEXT %d] next\r\n%s OK selected\r\n", len(fixtures), len(fixtures)+1, tag)
					case strings.HasPrefix(cmd, "UID SEARCH "):
						fmt.Fprint(peer, "* SEARCH")
						for i := range fixtures {
							fmt.Fprintf(peer, " %d", i+1)
						}
						fmt.Fprintf(peer, "\r\n%s OK searched\r\n", tag)
					case strings.HasPrefix(cmd, "UID FETCH 1:7 "):
						for i, fixture := range fixtures {
							fmt.Fprintf(peer, "* %d FETCH (UID %d RFC822.SIZE 10485760 FLAGS ()", i+1, i+1)
							if strings.Contains(cmd, "BODYSTRUCTURE") && fixture.structure != "" {
								fmt.Fprintf(peer, " BODYSTRUCTURE %s", fixture.structure)
							}
							if headerOnly {
								header := "From: sender@example.test\r\nTo: reader@example.test\r\nSubject: " + fixture.name + "\r\n\r\n"
								fmt.Fprintf(peer, " BODY[HEADER.FIELDS (FROM TO CC SUBJECT DATE MESSAGE-ID)] {%d}\r\n%s", len(header), header)
							} else {
								fmt.Fprintf(peer, " ENVELOPE (NIL %q NIL NIL NIL NIL NIL NIL NIL NIL)", fixture.name)
							}
							fmt.Fprint(peer, ")\r\n")
						}
						fmt.Fprintf(peer, "%s OK fetched\r\n", tag)
					case cmd == "LOGOUT":
						fmt.Fprintf(peer, "* BYE done\r\n%s OK logout\r\n", tag)
						return
					default:
						fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
					}
				}
			}()
			if err := client.WaitGreeting(); err != nil {
				t.Fatal(err)
			}
			a.externalIMAP = remoteAttachmentTestFactory{&goExternalIMAPClient{client: client, headerOnly: headerOnly}}
			var payload struct {
				Items      []MailMessage `json:"items"`
				NextCursor string        `json:"nextCursor"`
				TotalCount int           `json:"totalCount"`
			}
			path := "/api/mail/external-accounts/" + account + "/messages?folder=INBOX&limit=20"
			if code := admin.do(http.MethodGet, path, nil, &payload); code != http.StatusOK {
				t.Fatalf("list code=%d", code)
			}
			if len(payload.Items) != len(fixtures) || payload.TotalCount != len(fixtures) || payload.NextCursor != "" {
				t.Fatalf("list items=%d total=%d next=%q", len(payload.Items), payload.TotalCount, payload.NextCursor)
			}
			for i, item := range payload.Items {
				uid := len(fixtures) - i
				fixture := fixtures[uid-1]
				if item.IMAPUID != int64(uid) || item.Subject != fixture.name || item.HasAttachments != fixture.hasAttachments {
					t.Errorf("%s: uid=%d hasAttachments=%t, want uid=%d hasAttachments=%t", fixture.name, item.IMAPUID, item.HasAttachments, uid, fixture.hasAttachments)
				}
				if item.BodyText != "" || item.BodyHTML != "" || len(item.Attachments) != 0 {
					t.Errorf("%s: list included body or attachment contents", fixture.name)
				}
			}
			var selects, searches, fetches int
			for cmd := range commands {
				switch {
				case strings.HasPrefix(cmd, "SELECT "):
					selects++
				case strings.HasPrefix(cmd, "UID SEARCH "):
					searches++
				case strings.HasPrefix(cmd, "UID FETCH "):
					fetches++
					if !strings.Contains(cmd, "BODYSTRUCTURE") || strings.Contains(cmd, "BODY.PEEK[]") || strings.Contains(cmd, "BODY[]") {
						t.Errorf("summary fetch must request structure without full body: %s", cmd)
					}
				}
			}
			if selects != 1 || searches != 1 || fetches != 1 {
				t.Errorf("list requests: SELECT=%d SEARCH=%d FETCH=%d, want 1/1/1", selects, searches, fetches)
			}
		})
	}
}

func TestExternalIMAPRemoteBodyDoesNotImplyAttachment(t *testing.T) {
	const plain = "From: sender@example.test\r\nContent-Type: text/plain\r\n\r\nhello"
	const attached = "From: sender@example.test\r\nContent-Type: multipart/mixed; boundary=summary\r\n\r\n" +
		"--summary\r\nContent-Type: text/plain\r\n\r\nhello\r\n" +
		"--summary\r\nContent-Type: application/pdf; name=report.pdf\r\nContent-Disposition: attachment; filename=report.pdf\r\n\r\nreport\r\n--summary--\r\n"
	for _, tc := range []struct {
		name, raw      string
		hasAttachments bool
	}{
		{"plain", plain, false},
		{"attached", attached, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := fetchBufferToExternalMessage("INBOX", 7, &imapclient.FetchMessageBuffer{UID: 1}, []byte(tc.raw))
			if remote.parsed == nil {
				t.Fatal("raw message was not parsed")
			}
			for _, includeBody := range []bool{false, true} {
				message := externalRemoteMessageToMailMessage(externalIMAPAccountRecord{}, remote, includeBody)
				if message.HasAttachments != tc.hasAttachments {
					t.Errorf("includeBody=%t hasAttachments=%t, want %t", includeBody, message.HasAttachments, tc.hasAttachments)
				}
			}
		})
	}
}
