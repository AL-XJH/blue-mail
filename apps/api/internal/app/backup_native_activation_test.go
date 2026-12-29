package app

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/install"
)

func TestNativeRestoreActivationMarkerRead(t *testing.T) {
	a, counts := countedAdminApp(t)
	ctx := t.Context()
	// Write the rollback guard through a separate connection to the same database.
	writer, err := sql.Open("sqlite", sqliteDSN(a.config().DBPath))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	root := t.TempDir()
	data, mail := filepath.Join(root, "data"), filepath.Join(root, "mail")
	if !nativeRuntimeRoot(data) || !nativeRuntimeRoot(mail) {
		t.Skip("test needs POSIX runtime roots")
	}
	const driver = databaseDriverPostgres // These bound statements also run on SQLite.
	check := func(t *testing.T, want string) {
		t.Helper()
		*counts = adminSQLCounts{}
		err := checkNativeRestoreActivation(ctx, a.db, driver, data, mail)
		if want == "" && err != nil || want != "" && (err == nil || err.Error() != want) {
			t.Fatalf("activation error = %v, want %q", err, want)
		}
		if counts.reads != 1 || counts.writes != 0 {
			t.Errorf("marker read used %d reads and %d writes, want one read", counts.reads, counts.writes)
		}
	}
	write := func(t *testing.T, key, value string) {
		t.Helper()
		if _, err := writer.ExecContext(ctx,
			"INSERT INTO system_settings(\"key\",value,updated_at) VALUES(?,?,?) ON CONFLICT(\"key\") DO UPDATE SET value=excluded.value",
			key, value, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	journal := filepath.Join(data, "restore-install-plan.json")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	plan := NativeInstallationPlan{Version: 1, Driver: driver, Operation: strings.Repeat("a", 32), DatabaseSHA256: strings.Repeat("b", 64), ReportSHA256: strings.Repeat("c", 64), RuntimeDataRoot: data, RuntimeMailRoot: mail, SendQueue: map[string]int{"pending": 2}}
	check(t, "")
	planBytes, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, planBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	check(t, errNativeDatabaseBackup.Error()) // Installed tree paired with an unrelated DB.
	digest := sha256.Sum256(planBytes)
	active := nativeRestoreMarker{Version: 1, Driver: driver, Operation: plan.Operation, DatabaseSHA256: plan.DatabaseSHA256, CreatedAt: time.Now(), Phase: "active", Plan: &plan, PlanSHA256: hex.EncodeToString(digest[:])}
	activeBytes, err := json.Marshal(active)
	if err != nil {
		t.Fatal(err)
	}
	deploy := func(t *testing.T, op, digest string, wantOK bool) {
		t.Helper()
		*counts = adminSQLCounts{}
		cfg := Config{DBDriver: driver, DataDir: data, MaildirRoot: mail}
		err := verifyNativeDeploymentMarker(ctx, a.db, cfg, op, digest)
		if (err == nil) != wantOK || counts.reads != 1 || counts.writes != 0 {
			t.Fatalf("deployment marker error=%v reads=%d writes=%d wantOK=%t", err, counts.reads, counts.writes, wantOK)
		}
	}
	deploy(t, plan.Operation, active.PlanSHA256, false)
	write(t, nativeRestoreActiveKey, string(activeBytes))
	check(t, "")
	deploy(t, plan.Operation, active.PlanSHA256, true)
	for _, name := range backup.RestoreActivationGuardNames() {
		t.Run(name, func(t *testing.T) {
			guard := filepath.Join(data, name)
			if err := os.WriteFile(guard, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Remove(guard); err != nil {
					t.Error(err)
				}
			})
			if err := checkNativeRestoreActivation(ctx, a.db, driver, data, mail); !errors.Is(err, errRestoreIncomplete) {
				t.Errorf("native startup check with on-disk guard = %v", err)
			}
			deploy(t, plan.Operation, active.PlanSHA256, false)
		})
	}
	deploy(t, plan.Operation, active.PlanSHA256, true)
	write(t, "maildirRoot", mail+"-old")
	check(t, errNativeDatabaseBackup.Error())
	deploy(t, plan.Operation, active.PlanSHA256, false)
	write(t, "maildirRoot", mail)
	check(t, "")
	deploy(t, plan.Operation, active.PlanSHA256, true)
	deploy(t, strings.Repeat("d", 32), active.PlanSHA256, false)
	deploy(t, plan.Operation, strings.Repeat("d", 64), false)
	// The stored digest still identifies the installed file, but the marker's
	// embedded plan must describe that very same installation.
	for _, change := range []struct {
		name string
		edit func(*NativeInstallationPlan)
	}{
		{"report digest", func(p *NativeInstallationPlan) { p.ReportSHA256 = strings.Repeat("d", 64) }},
		{"queue counts", func(p *NativeInstallationPlan) { p.SendQueue["pending"]++ }},
	} {
		t.Run(change.name, func(t *testing.T) {
			different := plan
			different.SendQueue = map[string]int{"pending": plan.SendQueue["pending"]}
			change.edit(&different)
			mismatched := active
			mismatched.Plan = &different
			value, err := json.Marshal(mismatched)
			if err != nil {
				t.Fatal(err)
			}
			write(t, nativeRestoreActiveKey, string(value))
			check(t, errNativeDatabaseBackup.Error())
			deploy(t, plan.Operation, active.PlanSHA256, false)
		})
	}
	write(t, nativeRestoreActiveKey, string(activeBytes))
	check(t, "")
	pending := active
	pending.Phase = "rollback"
	pendingBytes, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	write(t, nativeRestorePendingKey, string(pendingBytes))
	const blocked = "native restored database is not activated; complete verified maintenance installation before starting services"
	deploy(t, plan.Operation, active.PlanSHA256, false)
	check(t, blocked) // Rollback retains the previous active marker until maintenance completes.
	write(t, nativeRestoreActiveKey, "malformed")
	check(t, blocked) // A pending guard takes precedence even over broken active state.
	if _, err := writer.ExecContext(ctx, "DELETE FROM system_settings WHERE \"key\"=?", nativeRestorePendingKey); err != nil {
		t.Fatal(err)
	}
	check(t, errNativeDatabaseBackup.Error())
}

func BenchmarkNativeRestoreActivationCheck(b *testing.B) {
	b.Run("postgres", func(b *testing.B) {
		conn, count := isolatedPostgresSchema(b)
		root := b.TempDir()
		*count = 0
		for b.Loop() {
			if err := checkNativeRestoreActivation(b.Context(), conn, databaseDriverPostgres, root, root); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(*count)/float64(b.N), "statements/op")
	})
	b.Run("mysql", func(b *testing.B) {
		conn := isolatedMySQLSchema(b)
		root := b.TempDir()
		questions := func() int {
			var key string
			var n int
			if err := conn.QueryRowContext(b.Context(), "SHOW SESSION STATUS LIKE 'Questions'").Scan(&key, &n); err != nil {
				b.Fatal(err)
			}
			return n
		}
		before := questions()
		for b.Loop() {
			if err := checkNativeRestoreActivation(b.Context(), conn, databaseDriverMySQL, root, root); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(questions()-before-1)/float64(b.N), "statements/op")
	})
}

func BenchmarkNativeDeploymentMarker(b *testing.B) {
	a, counts := countedAdminApp(b)
	cfg := Config{DBDriver: databaseDriverPostgres, DataDir: b.TempDir(), MaildirRoot: b.TempDir()}
	if !nativeRuntimeRoot(cfg.DataDir) {
		b.Skip("test needs POSIX runtime roots")
	}
	plan := NativeInstallationPlan{Version: 1, Driver: cfg.DBDriver, Operation: strings.Repeat("a", 32), DatabaseSHA256: strings.Repeat("b", 64), ReportSHA256: strings.Repeat("c", 64), RuntimeDataRoot: cfg.DataDir, RuntimeMailRoot: cfg.MaildirRoot, SendQueue: map[string]int{"pending": 2}}
	data, err := json.Marshal(plan)
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.DataDir, "restore-install-plan.json"), data, 0o600); err != nil {
		b.Fatal(err)
	}
	digest := sha256.Sum256(data)
	active := nativeRestoreMarker{Version: 1, Driver: cfg.DBDriver, Operation: plan.Operation, DatabaseSHA256: plan.DatabaseSHA256, CreatedAt: time.Now(), Phase: "active", Plan: &plan, PlanSHA256: hex.EncodeToString(digest[:])}
	raw, err := json.Marshal(active)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := a.db.Exec("INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,'')", nativeRestoreActiveKey, string(raw)); err != nil {
		b.Fatal(err)
	}
	*counts = adminSQLCounts{}
	for b.Loop() {
		if err := verifyNativeDeploymentMarker(b.Context(), a.db, cfg, plan.Operation, active.PlanSHA256); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counts.reads)/float64(b.N), "reads/op")
}

// Exercise the activation transaction independently of mail/draft creation.
func TestNativeActivationPreservesGuardOnPlanMismatch(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires a real directory switch")
	}
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			var conn *sql.Conn
			if driver == databaseDriverPostgres {
				conn, _ = isolatedPostgresSchema(t)
			} else {
				conn = isolatedMySQLSchema(t)
			}
			ctx := t.Context()
			targets := install.Targets{Data: privateBackupTestDir(t), Mail: privateBackupTestDir(t), DKIM: privateBackupTestDir(t)}
			prepared := privateBackupTestDir(t)
			for _, name := range []string{"data", "mail", "dkim"} {
				if err := os.Mkdir(filepath.Join(prepared, name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(name string, content []byte) string {
				t.Helper()
				if err := os.WriteFile(filepath.Join(prepared, "data", name), content, 0o600); err != nil {
					t.Fatal(err)
				}
				digest := sha256.Sum256(content)
				return hex.EncodeToString(digest[:])
			}
			write(backup.RestoreActivationMarkerName, []byte("prepared-online-restore-v1\n"))
			sha := strings.Repeat("b", 64)
			report := `{"version":2,"scope":"` + driver + `-reference-closure","complete":true,"files":[{"kind":"database","destination":"data/blue-mail-native.jsonl","sha256":"` + sha + `"}]}`
			plan := NativeInstallationPlan{Version: 1, Driver: driver, Operation: strings.Repeat("a", 32), DatabaseSHA256: sha,
				ReportSHA256: write("restore-source-report.json", []byte(report)), RuntimeDataRoot: targets.Data, RuntimeMailRoot: targets.Mail, Targets: targets}
			data, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			marker := nativeRestoreMarker{Version: 1, Driver: driver, Operation: plan.Operation, DatabaseSHA256: sha, CreatedAt: time.Now(), Phase: "prepared", Plan: &plan, PlanSHA256: write("restore-install-plan.json", data)}
			owner := install.Owner{UID: os.Getuid(), GID: os.Getgid()}
			info, err := install.Apply(ctx, prepared, targets, install.Owners{Data: owner, Mail: owner, DKIM: owner}, privateBackupTestDir(t), true)
			if err != nil {
				t.Fatal(err)
			}
			column, _ := nativeIdentifier(driver, "key")
			store := func() string {
				t.Helper()
				raw, err := json.Marshal(marker)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := conn.ExecContext(ctx, "INSERT INTO system_settings("+column+",value,updated_at) VALUES(?,?,?)", nativeRestorePendingKey, string(raw), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
					t.Fatal(err)
				}
				return string(raw)
			}
			activate := func() error {
				_, err := activateNativeInstallationOnConn(ctx, conn, Config{DBDriver: driver}, info.Path, targets)
				return err
			}
			plan.SessionsRevoked++
			before := store()
			if err := activate(); err == nil {
				t.Fatal("published active state for a plan that startup rejects")
			}
			if _, raw, err := readNativeRestoreMarker(ctx, conn, driver, nativeRestorePendingKey, false); err != nil || raw != before {
				t.Fatal("pending guard changed", err)
			}
			if _, _, err := readNativeRestoreMarker(ctx, conn, driver, nativeRestoreActiveKey, false); err != sql.ErrNoRows {
				t.Fatal("unexpected active marker", err)
			}
			if _, err := conn.ExecContext(ctx, "DELETE FROM system_settings WHERE "+column+"=?", nativeRestorePendingKey); err != nil {
				t.Fatal(err)
			}
			plan.SessionsRevoked--
			store()
			if _, err := conn.ExecContext(ctx, "INSERT INTO system_settings("+column+",value,updated_at) VALUES('maildirRoot',?,?)", targets.Mail+"-old", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
			if err := activate(); err == nil {
				t.Fatal("activation accepted a stale maildir override")
			}
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := mapNativeReferences(ctx, tx, OnlineBackupReport{}, targets.Data, targets.Mail, backup.DefaultLimits(), false, &plan); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			var saved string
			if err := conn.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE "+column+"='maildirRoot'").Scan(&saved); err != nil || saved != targets.Mail {
				t.Fatal("maildir override not remapped", err)
			}
			// A worker writing between preparation and activation must not
			// silently re-enable scheduled backups in the restored DB.
			if _, err := conn.ExecContext(ctx, "INSERT INTO system_settings("+column+",value,updated_at) VALUES(?,?,?)", backupSchedulesKey, "stale", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
			if err := activate(); err == nil {
				t.Fatal("activation accepted a reintroduced backup schedule")
			}
			if _, err := conn.ExecContext(ctx, "DELETE FROM system_settings WHERE "+column+"=?", backupSchedulesKey); err != nil {
				t.Fatal(err)
			}
			if err := activate(); err != nil {
				t.Fatal("matching plan", err)
			}
			if err := checkNativeRestoreActivation(ctx, conn, driver, targets.Data, targets.Mail); err != nil {
				t.Fatal(err)
			}
		})
	}
}
