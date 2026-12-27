package app

import "testing"

func authenticateTestSubmissionSession(tb testing.TB, a *App) *submissionSession {
	tb.Helper()
	s := &submissionSession{app: a, remoteIP: "127.0.0.1"}
	server, err := s.Auth("PLAIN")
	if err != nil {
		tb.Fatal(err)
	}
	if _, done, err := server.Next([]byte("\x00admin@blue-mail.local\x00ChangeMe123!")); err != nil || !done {
		tb.Fatalf("AUTH done=%t err=%v", done, err)
	}
	return s
}

func BenchmarkSubmissionPlainAuth(b *testing.B) {
	a := benchNewApp(b)
	calls := countDeliverySQL(b, a)
	for b.Loop() {
		authenticateTestSubmissionSession(b, a)
	}
	b.ReportMetric(float64(calls.Load())/float64(b.N), "sql/op")
}

func TestSubmissionPlainAuthBindsVerifiedPassword(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	s := authenticateTestSubmissionSession(t, a)
	address := s.mailbox.Address
	if err := s.Mail(address, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE mailboxes SET password_hash='revoked' WHERE id=?", s.mailbox.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Mail(address, nil); err == nil || s.mailbox != nil || s.user != nil || s.authHash != "" || s.mailFrom != "" {
		t.Fatalf("MAIL accepted revoked session or retained state: %v", err)
	}
}
