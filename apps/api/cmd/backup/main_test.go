package main

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"blue-mail-api/internal/backup/catalog"
	"filippo.io/age"
)

func TestBackupUsageFitsTerminal(t *testing.T) {
	for _, args := range [][]string{nil, {"unrecognized-input"}} {
		var out, diagnostic bytes.Buffer
		err := run(t.Context(), args, &out, &diagnostic)
		if err == nil || out.Len() != 0 || diagnostic.Len() != 0 || strings.Contains(err.Error(), "unrecognized-input") {
			t.Fatal("invalid invocation should return usage without echoing input or writing a receipt")
		}
		lines := strings.Split(err.Error(), "\n")
		for _, line := range lines {
			if len(line) > 80 || strings.ContainsAny(line, "\t\x1b") {
				t.Fatalf("unexpected terminal formatting on line %q", line)
			}
		}
		for _, command := range []string{"create-online", "inspect-index", "rollback-native", "maintenance-host-resolve", "preservation-restore"} {
			if !strings.Contains(err.Error(), command) {
				t.Errorf("usage missing %s", command)
			}
		}
	}
}

func TestKeygenDoesNotPrintPrivateKeyOrOverwrite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "recovery-key.txt")
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"keygen", "--identity-file", file}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := age.ParseX25519Identity(strings.TrimSpace(string(key)))
	if err != nil || strings.TrimSpace(stdout.String()) != identity.Recipient().String() {
		t.Fatal("keygen did not return its public recipient")
	}
	if strings.Contains(stdout.String()+stderr.String(), "AGE-SECRET-KEY") {
		t.Fatal("keygen printed private recovery material")
	}
	if err := run(t.Context(), []string{"keygen", "--identity-file", file}, &stdout, &stderr); err == nil {
		t.Fatal("keygen overwrote a recovery key")
	}
	after, _ := os.ReadFile(file)
	if !bytes.Equal(key, after) {
		t.Fatal("existing recovery key changed")
	}
}

func TestPublishFailureAndConcurrentDestination(t *testing.T) {
	directory := t.TempDir()
	output := filepath.Join(directory, "backup.age")
	if err := publish(output, func(file *os.File) error {
		file.WriteString("partial ciphertext")
		return errors.New("synthetic write failure")
	}); err == nil {
		t.Fatal("failed output was published")
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("failed output is visible")
	}
	if err := publish(output, func(file *os.File) error {
		if err := os.WriteFile(output, []byte("concurrent owner"), 0o600); err != nil {
			return err
		}
		_, err := file.WriteString("new ciphertext")
		return err
	}); err == nil {
		t.Fatal("concurrent output was overwritten")
	}
	content, err := os.ReadFile(output)
	if err != nil || string(content) != "concurrent owner" {
		t.Fatal("concurrent output changed")
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 1 {
		t.Fatal("partial temporary output was not cleaned up")
	}
}

func TestCreateRequiresOfflineAcknowledgement(t *testing.T) {
	if err := run(t.Context(), []string{"create", "--snapshot", "unused", "--recipient", "unused", "--out", "unused"}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("create allowed an unacknowledged live directory")
	}
}

func TestCLIEncryptedSnapshotRoundTrip(t *testing.T) {
	directory := t.TempDir()
	source := filepath.Join(directory, "offline")
	for _, name := range []string{"data", "mail", "dkim"} {
		if err := os.MkdirAll(filepath.Join(source, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(source, "data", "blue-mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE sample(body TEXT); INSERT INTO sample VALUES('synthetic CLI fixture')`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(directory, "recovery.txt")
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{"keygen", "--identity-file", keyFile}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	recipient := strings.TrimSpace(stdout.String())
	stdout.Reset()
	archive := filepath.Join(directory, "snapshot.age")
	if err := run(t.Context(), []string{"create", "--confirm-offline-snapshot", "--snapshot", source, "--recipient", recipient, "--out", archive}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	_, receipt, ok := strings.Cut(strings.TrimSpace(stdout.String()), "sha256=")
	if !ok || len(receipt) != 64 {
		t.Fatal("create did not return a ciphertext receipt")
	}
	catalogDir := t.TempDir()
	key := bytes.Repeat([]byte{42}, 32) // Synthetic catalog key, not recovery material.
	t.Setenv("BLUE_MAIL_BACKUP_SECRET_KEY", base64.StdEncoding.EncodeToString(key))
	var published bytes.Buffer
	if err := run(t.Context(), []string{"publish", "--catalog", catalogDir, "--in", archive, "--expected-sha256", receipt}, &published, &stderr); err != nil {
		t.Fatal(err)
	}
	var entry catalog.Entry
	if err := json.Unmarshal(published.Bytes(), &entry); err != nil || entry.SHA256 != receipt {
		t.Fatal("publish did not return authenticated artifact receipt", err)
	}
	file, metadata, err := catalog.Open(catalogDir, entry.ID, key, 1<<30)
	if err != nil || metadata.SHA256 != receipt {
		t.Fatal("API catalog cannot open CLI-published real encrypted snapshot", err)
	}
	file.Close()
	if strings.Contains(published.String()+stderr.String(), base64.StdEncoding.EncodeToString(key)) {
		t.Fatal("publish exposed catalog key")
	}
	output := filepath.Join(directory, "recovered")
	if err := run(t.Context(), []string{"restore", "--in", archive, "--identity-file", keyFile, "--expected-sha256", receipt, "--out", output}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	restored, err := sql.Open("sqlite", filepath.Join(output, "snapshot", "data", "blue-mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var body string
	if err := restored.QueryRow(`SELECT body FROM sample`).Scan(&body); err != nil || body != "synthetic CLI fixture" {
		t.Fatalf("restored database cannot be read: %v", err)
	}
	badOutput := filepath.Join(directory, "wrong-receipt")
	if err := run(t.Context(), []string{"restore", "--in", archive, "--identity-file", keyFile, "--expected-sha256", strings.Repeat("0", 64), "--out", badOutput}, &stdout, &stderr); err == nil {
		t.Fatal("untrusted receipt accepted")
	}
	if _, err := os.Stat(filepath.Join(badOutput, "READY")); !os.IsNotExist(err) {
		t.Fatal("wrong-receipt data was marked ready")
	}
	if err := run(t.Context(), []string{"create", "--confirm-offline-snapshot", "--snapshot", source, "--recipient", recipient, "--out", filepath.Join(source, "backup.age")}, &stdout, &stderr); err == nil {
		t.Fatal("backup was created inside its own source")
	}
}

func TestRecoveryHelpWithoutCredentials(t *testing.T) {
	for command, option := range map[string]string{"discover": "--out", "inspect-index": "--newest-first", "fetch": "--expected-bytes", "verify": "--workspace", "restore": "--password-file"} {
		var longHelp string
		for _, flag := range []string{"--help", "-h"} {
			var stdout, stderr bytes.Buffer
			if err := run(t.Context(), []string{command, flag}, &stdout, &stderr); err != nil || stderr.Len() != 0 || !strings.HasPrefix(stdout.String(), "backup "+command+" ") || !strings.Contains(stdout.String(), option) || !strings.Contains(stdout.String(), "--index-key-env") {
				t.Fatal("missing recovery help", command, err)
			}
			if flag == "--help" {
				longHelp = stdout.String()
			} else if longHelp != stdout.String() {
				t.Errorf("%s help differs between --help and -h", command)
			}
			// Leave space for the prompt on a 24-line recovery console.
			if strings.Count(stdout.String(), "\n") > 23 {
				t.Errorf("%s help scrolls past the command synopsis", command)
			}
			for line := range strings.SplitSeq(stdout.String(), "\n") {
				if len(line) > 72 || strings.ContainsAny(line, "\t\x1b\r") || strings.HasSuffix(line, " ") {
					t.Fatal("help line wraps or contains terminal formatting", line)
				}
			}
			if (command == "verify" || command == "restore") != strings.Contains(stdout.String(), "--match-input") {
				t.Errorf("%s help does not reflect local receipt selection", command)
			}
			if command == "fetch" || command == "verify" || command == "restore" {
				direct, indexed, ok := strings.Cut(stdout.String(), "B. Signed index")
				if !ok || !strings.Contains(direct, "--expected-sha256") || strings.Contains(direct, "--recovery-index-file") || strings.Contains(direct, "--as-of") ||
					!strings.Contains(indexed, "--recovery-index-file") || !strings.Contains(indexed, "--as-of TIME --original-destination ID") {
					t.Errorf("%s help should separate direct receipts from index selection", command)
				}
			}
			if command == "inspect-index" {
				filters, cutoff, ok := strings.Cut(stdout.String(), "Select one signed upload by time")
				if !ok || !strings.Contains(filters, "--match-file") || strings.Contains(filters, "--as-of") || !strings.Contains(cutoff, "--as-of TIME --original-destination ID") {
					t.Error("inspect-index help should group the cutoff separately from search filters")
				}
				if !strings.Contains(cutoff, "--summary") || !strings.Contains(cutoff, "--newest-first") || !strings.Contains(cutoff, "--compare-with FILE") || !strings.Contains(cutoff, "--latest-per-source") {
					t.Error("inspect-index help is missing report options")
				}
			}
		}
	}
}
