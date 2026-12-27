package app

import (
	"bytes"
	"testing"
)

func TestRuleForwardRemovesBlindFieldsOnly(t *testing.T) {
	const keep = "From: from@example.test\r\nsubject: folded\r\n value\r\n"
	const tail = "X-Trace: abc\n\nBcc: body text\r\n\x00binary"
	raw := []byte(keep + "bCc: blind@example.test,\r\n\tsecond@example.test\r\nResent-Bcc: another@example.test\nBCC : other@example.test\n" + tail)
	wire, suppressed, err := prepareRuleForwardMIME(raw, "me@example.test")
	if err != nil || suppressed || !bytes.HasSuffix(wire, []byte(keep+tail)) {
		t.Fatalf("forward=%q suppressed=%v err=%v", wire, suppressed, err)
	}
}

func TestRuleForwardChecksAllLoopHeaders(t *testing.T) {
	for _, fields := range []string{"Auto-Submitted: no\r\nAuto-Submitted: auto-generated", "X-BlueMail-Auto-Forwarded:\r\nX-BlueMail-Auto-Forwarded: previous@example.test"} {
		wire, suppressed, err := prepareRuleForwardMIME([]byte(fields+"\r\n\r\nbody"), "me@example.test")
		if err != nil || !suppressed || wire != nil {
			t.Fatalf("fields=%q suppressed=%v err=%v", fields, suppressed, err)
		}
	}
}
