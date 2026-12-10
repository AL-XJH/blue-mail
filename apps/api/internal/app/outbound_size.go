package app

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// Keep the existing Postfix limit; this is also enforced by deploy entrypoints.
const postfixMessageSizeLimit int64 = 37748736

var errMessageTooLarge = errors.New("邮件编码后大小超过发送上限")

func outboundMessageSizeLimit(cfg Config) int64 {
	if cfg.SubmissionMaxMessageMB >= 36 {
		return postfixMessageSizeLimit
	}
	limit := int64(cfg.SubmissionMaxMessageMB) * 1024 * 1024
	if cfg.SubmissionMaxMessageMB <= 0 {
		limit = 35 << 20
	}
	if limit > postfixMessageSizeLimit || limit <= 0 {
		return postfixMessageSizeLimit
	}
	return limit
}

func validateOutboundMessageSize(cfg Config, size int64) error {
	limit := outboundMessageSizeLimit(cfg)
	if size > limit {
		return messageTooLargeError(limit)
	}
	return nil
}

func messageTooLargeError(limit int64) error {
	return fmt.Errorf("%w（%d 字节，约 %.2f MiB），请减少附件或正文后重试", errMessageTooLarge, limit, float64(limit)/(1024*1024))
}

// base64WrappedLength returns the encoded length BuildMIME writes for a body
// part: standard base64 wrapped at 76 characters with CRLF line breaks and a
// terminating CRLF. The math matches base64LineWriter exactly, so several parts
// can be summed without encoding megabytes just to measure them.
func base64WrappedLength(raw int64) int64 {
	if raw <= 0 {
		return 0
	}
	encoded := (raw + 2) / 3 * 4
	return encoded + ((encoded-1)/76+1)*2
}

// draftAttachmentHeaderBytes counts the client-controlled fields BuildMIME
// writes into each attachment part. Content-Type has no storage-side length
// cap, so the fixed framing allowance alone cannot bound the wire size.
// Counting the raw values is safe: sanitising them only removes characters or
// parameters, so the value BuildMIME writes is never longer.
func draftAttachmentHeaderBytes(attachments []AttachmentInput) int64 {
	var total int64
	for i := range attachments {
		total += int64(len(attachments[i].ContentType)) + int64(len(attachments[i].ContentID))
	}
	return total
}

func draftMIMESizeEstimateWithAttachmentHeaders(inReplyTo, references, subject string, to, cc, bcc []string, bodyText, bodyHTML string, attachmentBytes int64, attachmentCount int, attachmentHeaderBytes int64) int64 {
	const headerAllowance = 8192
	total := int64(headerAllowance) + rfc2047QEncodedLength(subject)
	for _, group := range [][]string{to, cc, bcc} {
		for _, addr := range group {
			total += int64(len(addr)) + 4
		}
	}
	if inReplyTo != "" {
		total += int64(len("In-Reply-To: ")) + int64(len(inReplyTo))
	}
	if references != "" {
		total += int64(len("References: ")) + int64(len(references))
	}
	total += base64WrappedLength(int64(len(bodyText)))
	total += base64WrappedLength(int64(len(bodyHTML)))
	total += base64WrappedLength(attachmentBytes)
	// Each attachment part also carries its MIME boundary and twice the
	// RFC 2047-encoded filename. A stored filename is capped at 200 bytes, and
	// non-ASCII Q-encoding can take three bytes per input byte, so 1024 was not
	// enough for a long non-ASCII name.
	total += int64(attachmentCount) * 4096
	total += attachmentHeaderBytes
	return total
}

func validateDraftMIMESizeWithAttachmentHeaders(cfg Config, inReplyTo, references, subject string, to, cc, bcc []string, bodyText, bodyHTML string, attachmentBytes int64, attachmentCount int, attachmentHeaderBytes int64) error {
	limit := outboundMessageSizeLimit(cfg)
	if draftMIMESizeEstimateWithAttachmentHeaders(inReplyTo, references, subject, to, cc, bcc, bodyText, bodyHTML, attachmentBytes, attachmentCount, attachmentHeaderBytes) > limit {
		return messageTooLargeError(limit)
	}
	return nil
}

// rfc2047QEncodedLength returns the exact length mime.QEncoding.Encode writes
// for an UTF-8 value. mime.QEncoding leaves plain ASCII alone, otherwise it
// emits =XX for non-printable bytes and splits encoded-words at 75 characters.
// Measuring first avoids allocating the encoded subject on every autosave.
func rfc2047QEncodedLength(value string) int64 {
	needsEncoding := false
	for _, r := range value {
		if (r < ' ' || r > '~') && r != '\t' {
			needsEncoding = true
			break
		}
	}
	if !needsEncoding {
		return int64(len(value))
	}

	const (
		encodedWordPrefixLen = len("=?utf-8?q?")
		encodedWordSuffixLen = len("?=")
		encodedWordMaxLen    = 75
		maxContentLen        = encodedWordMaxLen - encodedWordPrefixLen - encodedWordSuffixLen
	)
	var contentLen, currentLen int64
	words := int64(1)
	for i := 0; i < len(value); {
		b := value[i]
		runeLen, encodedLen := 1, int64(1)
		if b < ' ' || b > '~' || b == '=' || b == '?' || b == '_' {
			_, runeLen = utf8.DecodeRuneInString(value[i:])
			encodedLen = int64(3 * runeLen)
		}
		if currentLen+encodedLen > int64(maxContentLen) {
			words++
			currentLen = 0
		}
		currentLen += encodedLen
		contentLen += encodedLen
		i += runeLen
	}
	// Each encoded-word has a prefix and suffix; adjacent words are joined by
	// one space.
	return contentLen + words*int64(encodedWordPrefixLen+encodedWordSuffixLen) + (words - 1)
}

// attachmentDecodedBytes upper-bounds the decoded size of a base64 payload from
// its encoded length, for size prechecks that run before any decode.
func attachmentDecodedBytes(contentBase64 string) int64 {
	encoded := int64(len(contentBase64))
	if encoded <= 0 {
		return 0
	}
	return encoded/4*3 + 3
}
