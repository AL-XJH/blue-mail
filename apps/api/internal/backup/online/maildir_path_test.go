package online

import "testing"

func TestValidMaildirPathUsesCollectorFlagGrammar(t *testing.T) {
	for _, name := range []string{"example.test/user/Maildir/cur/message:2,S", "example.test/user/Maildir/.Sent/cur/message:2,RS", "example.test/user/Maildir/cur/message:2,", "example.test/user/Maildir/new/message"} {
		if !ValidMaildirPath(name) {
			t.Fatal("valid Maildir path rejected", name)
		}
	}
	for _, name := range []string{"example.test/user/Maildir/cur/message:stream", "example.test/user/Maildir/cur/message:2,S:stream", "example.test/user/Maildir/cur/message:2,../x", "example.test/user/Maildir/cur/../message:2,S", "example.test/user/Maildir/.Sent:stream/cur/message:2,S", "example.test/user/Maildir/tmp/message:2,S", "example.test/user/Maildir/cur/invalid\xff:2,S", "example.test/user/Maildir/cur/message:2,S\n"} {
		if ValidMaildirPath(name) {
			t.Fatal("unsafe Maildir path accepted", name)
		}
	}
}

func TestMaildirFlagExtensions(t *testing.T) {
	const prefix = "example.test/user/Maildir/cur/message"
	for _, sep := range []string{":2,", "!2,"} {
		for _, info := range []string{"S,extra", ",extra=FS", "DFRSat,extra=FS,tag=42"} {
			name := prefix + sep + info
			entry, err := parseMaildirPath(name)
			if err != nil || entry.Identity != "message" || entry.Path != name || !ValidMaildirPath(name) {
				t.Errorf("extension %q: entry=%+v err=%v", info, entry, err)
			}
		}
		for _, info := range []string{"S0,extra", "S,extra:stream", "S,extra/child", "S,extra\\path", "S,extra\n", "S,extra\xff"} {
			name := prefix + sep + info
			if _, err := parseMaildirPath(name); err == nil || ValidMaildirPath(name) {
				t.Errorf("invalid Maildir suffix accepted: %q", info)
			}
		}
	}
}
