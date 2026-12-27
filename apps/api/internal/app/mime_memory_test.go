package app

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestBuildMIMEWritesNestedAlternativeAndAttachment(t *testing.T) {
	const textBody = "synthetic text body"
	const htmlBody = "<p>synthetic html body</p>"
	const attachmentBody = "synthetic attachment bytes"
	raw, err := BuildMIME(MIMEMessage{
		From:    "sender@example.test",
		To:      []string{"recipient@example.test"},
		Subject: "synthetic message",
		Text:    textBody,
		HTML:    htmlBody,
		Date:    time.Unix(0, 0).UTC(),
		Attachments: []AttachmentInput{{
			Filename:      "synthetic.txt",
			ContentType:   "text/plain",
			ContentBase64: base64.StdEncoding.EncodeToString([]byte(attachmentBody)),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" {
		t.Fatalf("outer content type = %q, err=%v", mediaType, err)
	}
	mixed := multipart.NewReader(msg.Body, params["boundary"])
	alternative, err := mixed.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	mediaType, params, err = mime.ParseMediaType(alternative.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		t.Fatalf("alternative content type = %q, err=%v", mediaType, err)
	}
	alt := multipart.NewReader(alternative, params["boundary"])
	for _, want := range []string{textBody, htmlBody} {
		part, err := alt.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("alternative body = %q, want %q", got, want)
		}
	}

	attachment, err := mixed.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	gotAttachment, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, attachment))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotAttachment) != attachmentBody {
		t.Fatalf("attachment body = %q, want %q", gotAttachment, attachmentBody)
	}
}

func TestParseMailPartKeepsDecodedAttachmentBytes(t *testing.T) {
	const payload = "synthetic attachment bytes"
	encoded := base64.StdEncoding.EncodeToString([]byte(payload))
	var parsed parsedMail
	header := textproto.MIMEHeader{
		"Content-Type":              {"application/octet-stream"},
		"Content-Disposition":       {`attachment; filename="synthetic.bin"`},
		"Content-Transfer-Encoding": {"base64"},
	}
	if err := parseMailPart(header, strings.NewReader(encoded), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Attachments) != 1 {
		t.Fatalf("attachments = %d, want 1", len(parsed.Attachments))
	}
	if parsed.Attachments[0].ContentBase64 != "" {
		t.Fatal("decoded MIME attachment was redundantly stored as base64")
	}
	got, err := parsed.Attachments[0].contentBytes()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatalf("attachment bytes = %q, want %q", got, payload)
	}
}

func TestWriteBase64PreservesMIMELineWrapping(t *testing.T) {
	for _, size := range []int{0, 1, 56, 57, 58, 114, 115, 455, 456, 457, 768, 769, 911, 912, 913, 1824, 65537} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			data := bytes.Repeat([]byte("x"), size)
			var got bytes.Buffer
			if err := writeBase64(&got, bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}

			encoded := base64.StdEncoding.EncodeToString(data)
			var want strings.Builder
			for len(encoded) > 76 {
				want.WriteString(encoded[:76])
				want.WriteString("\r\n")
				encoded = encoded[76:]
			}
			want.WriteString(encoded)
			want.WriteString("\r\n")
			if got.String() != want.String() {
				t.Fatalf("encoded MIME body mismatch for %d input bytes", size)
			}
		})
	}
}
func BenchmarkBuildMIMELargeAttachment(b *testing.B) {
	msg := MIMEMessage{From: "from@example.test", To: []string{"to@example.test"}, Text: "body", Attachments: []AttachmentInput{{Filename: "file.bin", ContentType: "application/octet-stream", decodedContent: bytes.Repeat([]byte("x"), 4<<20), contentDecoded: true}}}
	b.SetBytes(4 << 20)
	for b.Loop() {
		if _, err := BuildMIME(msg); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPrivateMIMELargeAttachment(b *testing.B) {
	msg := MIMEMessage{From: "from@example.test", BCC: []string{"private@example.test"}, Text: "body", Attachments: []AttachmentInput{{Filename: "file.bin", ContentType: "application/octet-stream", decodedContent: bytes.Repeat([]byte("x"), 4<<20), contentDecoded: true}}}
	b.SetBytes(4 << 20)
	for b.Loop() {
		if _, err := buildPrivateMIME(msg); err != nil {
			b.Fatal(err)
		}
	}
}

func TestPrivateMIMEKeepsBCCOffWireWithAttachments(t *testing.T) {
	const hidden = "hidden@example.test"
	m := MIMEMessage{From: "sender@example.test", BCC: []string{hidden, hidden}, Text: "private", Attachments: []AttachmentInput{{Filename: "large.bin", ContentType: "application/octet-stream", decodedContent: bytes.Repeat([]byte{0, 1, 2, 3}, 16384), contentDecoded: true}}}
	for _, private := range []bool{true, false} {
		build := BuildMIME
		want := ""
		if private {
			build = buildPrivateMIME
			want = hidden
		}
		raw, err := build(m)
		if err != nil {
			t.Fatal(err)
		}
		msg, err := mail.ReadMessage(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if msg.Header.Get("Bcc") != want || msg.Header.Get("To") != "undisclosed-recipients:;" || (!private && bytes.Contains(raw, []byte(hidden))) {
			t.Fatalf("private=%v unexpected recipients: %v", private, msg.Header)
		}
		var parsed parsedMail
		if err := parseMailPart(textproto.MIMEHeader(msg.Header), msg.Body, &parsed); err != nil || len(parsed.Attachments) != 1 || !bytes.Equal(parsed.Attachments[0].decodedContent, m.Attachments[0].decodedContent) {
			t.Fatalf("private=%v attachments=%d err=%v", private, len(parsed.Attachments), err)
		}
	}
}

func BenchmarkBuildMIMELargeBody(b *testing.B) {
	msg := MIMEMessage{From: "from@example.test", To: []string{"to@example.test"}, Text: strings.Repeat("x", 2<<20), HTML: strings.Repeat("y", 2<<20)}
	b.SetBytes(4 << 20)
	for b.Loop() {
		if _, err := BuildMIME(msg); err != nil {
			b.Fatal(err)
		}
	}
}

type mimeCountingWriter struct {
	bytes.Buffer
	writes int
	short  bool
}

func (w *mimeCountingWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.short {
		return len(p) - 1, nil
	}
	return w.Buffer.Write(p)
}

func TestWriteBase64BatchesFragmentedInput(t *testing.T) {
	data := bytes.Repeat([]byte{0, 1, 2, 3, 0xff}, 1000)
	var out mimeCountingWriter
	if err := writeBase64(&out, iotest.OneByteReader(bytes.NewReader(data))); err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(out.String())
	if err != nil || !bytes.Equal(decoded, data) || out.writes > 12 {
		t.Fatalf("writes=%d err=%v", out.writes, err)
	}
	out.short = true
	if err := writeBase64(&out, strings.NewReader("abc")); err != io.ErrShortWrite {
		t.Fatalf("short write: %v", err)
	}
	if err := writeBase64(io.Discard, io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(io.ErrUnexpectedEOF))); err != io.ErrUnexpectedEOF {
		t.Fatalf("read: %v", err)
	}
}

func manyMIMEParts() MIMEMessage {
	msg := MIMEMessage{From: "sender@example.test", To: []string{"to@example.test"}, Text: "plain text", HTML: "<p>html</p>"}
	for i := range 100 {
		att := AttachmentInput{Filename: fmt.Sprintf("file%d.png", i), ContentType: "image/png", decodedContent: bytes.Repeat([]byte{byte(i)}, i*11), contentDecoded: true}
		if i%2 == 0 {
			att.ContentID = fmt.Sprintf("image%d@example.test", i)
		}
		msg.Attachments = append(msg.Attachments, att)
	}
	return msg
}

func BenchmarkBuildMIMEManyParts(b *testing.B) {
	msg := manyMIMEParts()
	for b.Loop() {
		if _, err := BuildMIME(msg); err != nil {
			b.Fatal(err)
		}
	}
}

func TestBuildMIMEReusesEncodingBufferAcrossParts(t *testing.T) {
	msg := manyMIMEParts()
	msg.Attachments = msg.Attachments[38:46]
	raw, err := BuildMIME(msg)
	if err != nil {
		t.Fatal(err)
	}
	mailMsg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var parsed parsedMail
	if err := parseMailPart(textproto.MIMEHeader(mailMsg.Header), mailMsg.Body, &parsed); err != nil || len(parsed.Attachments) != len(msg.Attachments) {
		t.Fatalf("parts=%d err=%v", len(parsed.Attachments), err)
	}
	// 内嵌图在 related 内先写，其余附件在外层 mixed 中保持原顺序。
	for i, index := range []int{0, 2, 4, 6, 1, 3, 5, 7} {
		got, want := parsed.Attachments[i], msg.Attachments[index]
		if got.Filename != want.Filename || got.ContentID != want.ContentID || !bytes.Equal(got.decodedContent, want.decodedContent) {
			t.Fatalf("part %d: filename=%q cid=%q bytes=%d", i, got.Filename, got.ContentID, len(got.decodedContent))
		}
	}
}

func TestMIMEWireSizeMatchesSerializedMessage(t *testing.T) {
	for _, n := range []int{0, 1, 56, 57, 58, 114, 456, 457} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			data := bytes.Repeat([]byte{0xfc}, n)
			for _, msg := range []MIMEMessage{
				{},
				{From: "sender@example.test", FromName: "发件人", BCC: []string{"hidden@example.test"},
					Subject: strings.Repeat("主题 subject ", 60), References: strings.Repeat("<parent@example.test> ", 30),
					Text: strings.Repeat("x", n), HTML: strings.Repeat("y", n+1),
					Attachments: []AttachmentInput{
						{Filename: strings.Repeat("图片", 40) + ".png", ContentType: "image/png", ContentID: "img@example.test", decodedContent: data, contentDecoded: true},
						{Filename: "text.txt", ContentType: "text/plain", ContentID: "text@example.test", ContentBase64: base64.StdEncoding.EncodeToString(data)},
					},
				},
			} {
				raw, err := BuildMIME(msg)
				if err != nil {
					t.Fatal(err)
				}
				size, err := mimeWireSize(msg)
				if err != nil || size != int64(len(raw)) {
					t.Fatalf("measured=%d serialized=%d err=%v", size, len(raw), err)
				}
				parsed, err := mail.ReadMessage(bytes.NewReader(raw))
				if err != nil || parsed.Header.Get("Bcc") != "" {
					t.Fatalf("wire message has Bcc or failed to parse: %v", err)
				}
			}
		})
	}
}

func TestMIMEWireSizeRejectsInvalidAttachment(t *testing.T) {
	msg := MIMEMessage{Attachments: []AttachmentInput{{ContentBase64: "!"}}}
	if _, err := mimeWireSize(msg); err == nil {
		t.Fatal("invalid base64 accepted")
	}
}

func BenchmarkScheduledMIMEPreflight(b *testing.B) {
	msg := MIMEMessage{
		From: "from@example.test", To: []string{"to@example.test"}, Text: "body",
		Attachments: []AttachmentInput{{Filename: "file.bin", ContentType: "application/octet-stream", decodedContent: bytes.Repeat([]byte("x"), 4<<20), contentDecoded: true}},
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := mimeWireSize(msg); err != nil {
			b.Fatal(err)
		}
	}
}
