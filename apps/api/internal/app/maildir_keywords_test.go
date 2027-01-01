package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func maildirKeywordNamesForTest(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(path)), "dovecot-keywords"))
	if err != nil {
		t.Fatal(err)
	}
	names := make(map[int]string)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			t.Fatalf("invalid keyword line %q", line)
		}
		index, err := strconv.Atoi(fields[0])
		if err != nil {
			t.Fatal(err)
		}
		names[index] = fields[1]
	}
	_, _, flags, _ := splitMaildirName(filepath.Base(path))
	var result []string
	for _, flag := range flags {
		if flag >= 'a' && flag <= 'z' {
			name, ok := names[int(flag-'a')]
			if !ok {
				t.Fatalf("flag %c has no keyword mapping", flag)
			}
			result = append(result, strings.ToLower(name))
		}
	}
	slices.Sort(result)
	return result
}

func TestMaildirMovePreservesKeywordNames(t *testing.T) {
	var full strings.Builder
	for i := 0; i < 25; i++ {
		fmt.Fprintf(&full, "%d $Existing%d\n", i, i)
	}
	full.WriteString("25 $Todo\n")
	for _, tc := range []struct {
		name, source, target, flags, wantFlags string
		wantNames                              []string
	}{
		{"different letters", "0 $Todo\n", "0 $Done\n1 $Todo\n", "a", "DFRb", []string{"$todo"}},
		{"append missing", "0 $Todo\n3 $Later\n", "0 $Done\n", "ad", "DFRbc", []string{"$later", "$todo"}},
		{"new mapping file", "0 $Todo\n", "", "a", "DFRa", []string{"$todo"}},
		{"case insensitive", "0 $Todo\n", "0 $Done\n2 $tOdO\n", "a", "DFRc", []string{"$todo"}},
		{"reuse index gap", "0 $Todo\n", "1 $Done", "a", "DFRa", []string{"$todo"}},
		{"reuse full mapping", "0 $Todo\n", full.String(), "a", "DFRz", []string{"$todo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, box, inbox, base, _ := maildirCrashFixture(t)
			stopTestWorkers(a)
			_, client := testServerClient(t, a)
			id, _ := insertCrashFixtureMessage(t, a, box, inbox, "<keyword-move@example.test>")
			archive, err := a.ensureFolder(t.Context(), box, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			targetBase := maildirFolderPath(base, "Archive")
			if err := a.ensureMaildirFolderDirs(base, targetBase); err != nil {
				t.Fatal(err)
			}
			sourceMapping := filepath.Join(base, "dovecot-keywords")
			if err := os.WriteFile(sourceMapping, []byte(tc.source), 0600); err != nil {
				t.Fatal(err)
			}
			targetMapping := filepath.Join(targetBase, "dovecot-keywords")
			if tc.target != "" {
				if err := os.WriteFile(targetMapping, []byte(tc.target), 0600); err != nil {
					t.Fatal(err)
				}
			}
			original := trackedRawPath(t, a, id)
			name, _, _, _ := splitMaildirName(filepath.Base(original))
			path := filepath.Join(base, "cur", name+maildirFlagSeparator()+"DFRS"+tc.flags+",extra=FS")
			if err := os.Rename(original, path); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET raw_path=?,is_starred=1 WHERE id=?", path, id); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if code := client.do("POST", "/api/mail/messages/"+id+"/move", map[string]string{"folder": "Archive"}, nil); code != 200 {
				t.Fatalf("move status=%d", code)
			}
			state, err := a.maildirMessageState(t.Context(), id)
			if err != nil || state.FolderID != archive || state.IsRead || !state.IsStarred {
				t.Fatalf("unexpected moved state: %+v err=%v", state, err)
			}
			if got := maildirKeywordNamesForTest(t, state.RawPath); !slices.Equal(got, tc.wantNames) {
				t.Errorf("moved keyword names=%v, want %v", got, tc.wantNames)
			}
			_, _, flags, extra := splitMaildirName(filepath.Base(state.RawPath))
			if flags != tc.wantFlags || extra != ",extra=FS" {
				t.Errorf("flags=%q extra=%q, want %q and preserved extra", flags, extra, tc.wantFlags)
			}
			if got, err := os.ReadFile(state.RawPath); err != nil || !bytes.Equal(got, raw) {
				t.Fatalf("moved message bytes changed: %v", err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("source file remains: %v", err)
			}
			if got, err := os.ReadFile(sourceMapping); err != nil || string(got) != tc.source {
				t.Fatalf("source keyword mapping changed: %q err=%v", got, err)
			}
			if got, err := os.ReadFile(targetMapping); err != nil || !strings.HasPrefix(string(got), tc.target) {
				t.Fatalf("existing target mapping changed: %q err=%v", got, err)
			}
			if _, err := a.syncMaildirOnceDetailed(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := messageCountByID(t, a, box, "<keyword-move@example.test>"); got != 1 || trackedRawPath(t, a, id) != state.RawPath {
				t.Fatalf("scan changed moved message: count=%d", got)
			}
			if got := maildirKeywordNamesForTest(t, state.RawPath); !slices.Equal(got, tc.wantNames) {
				t.Fatalf("scan changed keyword names: %v", got)
			}
			if code := client.do("POST", "/api/mail/messages/"+id+"/move", map[string]string{"folder": "Inbox"}, nil); code != 200 {
				t.Fatalf("move back status=%d", code)
			}
			back := trackedRawPath(t, a, id)
			if got := maildirKeywordNamesForTest(t, back); !slices.Equal(got, tc.wantNames) || folderIDOfMessage(t, a, id) != inbox {
				t.Fatalf("move back changed keyword names: %v", got)
			}
		})
	}
}

func TestMaildirMoveKeywordsRollbackAfterRename(t *testing.T) {
	a, box, inbox, base, _ := maildirCrashFixture(t)
	stopTestWorkers(a)
	id, _ := insertCrashFixtureMessage(t, a, box, inbox, "<keyword-rollback@example.test>")
	archive, err := a.ensureFolder(t.Context(), box, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	target := maildirFolderPath(base, "Archive")
	if err := a.ensureMaildirFolderDirs(base, target); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ folder, data string }{{base, "0 $Todo\n"}, {target, "0 $Done\n"}} {
		if err := os.WriteFile(filepath.Join(entry.folder, "dovecot-keywords"), []byte(entry.data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	old := trackedRawPath(t, a, id)
	name, _, _, _ := splitMaildirName(filepath.Base(old))
	path := filepath.Join(base, "cur", name+maildirFlagSeparator()+"a")
	if err := os.Rename(old, path); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id=?", path, id); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	metadata := func() (state [2]MailFolder) {
		t.Helper()
		for i, folderID := range []string{inbox, archive} {
			folder, err := a.folderByID(t.Context(), folderID, box)
			if err != nil {
				t.Fatal(err)
			}
			state[i] = *folder
		}
		return
	}
	before := metadata()
	if _, err := a.db.Exec("CREATE TRIGGER skip_keyword_move BEFORE UPDATE OF folder_id ON messages BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.moveMessageMaildir(t.Context(), id, archive); err == nil {
		t.Fatal("skipped database write reported as a successful move")
	}
	if after := metadata(); after != before {
		t.Fatalf("failed move changed folder metadata: %v -> %v", before, after)
	}
	if trackedRawPath(t, a, id) != path || folderIDOfMessage(t, a, id) != inbox {
		t.Fatal("failed move changed message location")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("rollback changed original message bytes: %v", err)
	}
	if names := maildirKeywordNamesForTest(t, path); !slices.Equal(names, []string{"$todo"}) {
		t.Fatalf("rollback changed source keyword: %v", names)
	}
	if entries, err := os.ReadDir(filepath.Join(target, "cur")); err != nil || len(entries) != 0 {
		t.Fatalf("rollback left a second message: %v err=%v", entries, err)
	}
	if _, err := a.db.Exec("DROP TRIGGER skip_keyword_move"); err != nil {
		t.Fatal(err)
	}
	if err := a.moveMessageMaildir(t.Context(), id, archive); err != nil {
		t.Fatal(err)
	}
	if names := maildirKeywordNamesForTest(t, trackedRawPath(t, a, id)); !slices.Equal(names, []string{"$todo"}) {
		t.Fatalf("retry changed keyword: %v", names)
	}
}

func TestMaildirMoveKeywordFailureKeepsSource(t *testing.T) {
	var full, almostFull strings.Builder
	for i := 0; i < 26; i++ {
		fmt.Fprintf(&full, "%d $Existing%d\n", i, i)
		if i != 25 {
			fmt.Fprintf(&almostFull, "%d $Existing%d\n", i, i)
		}
	}
	for _, tc := range []struct {
		name, source, target, flags string
		directory                   bool
	}{
		{"source mapping missing", "", "0 $Done\n", "a", false},
		{"source flag missing", "1 $Todo\n", "0 $Done\n", "a", false},
		{"source duplicate index", "0 $Todo\n0 $Other\n", "0 $Done\n", "a", false},
		{"invalid target mapping", "0 $Todo\n", "not a mapping\n", "a", false},
		{"target mapping read error", "0 $Todo\n", "", "a", true},
		{"target full", "0 $Todo\n", full.String(), "a", false},
		{"whole move must fit", "0 $Todo\n1 $Later\n", almostFull.String(), "ab", false},
		{"keyword beyond filename flags", "0 $Todo\n", "26 $Todo\n", "a", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, box, inbox, base, _ := maildirCrashFixture(t)
			stopTestWorkers(a)
			id, _ := insertCrashFixtureMessage(t, a, box, inbox, "<keyword-failure@example.test>")
			archive, err := a.ensureFolder(t.Context(), box, "Archive")
			if err != nil {
				t.Fatal(err)
			}
			targetBase := maildirFolderPath(base, "Archive")
			if err := a.ensureMaildirFolderDirs(base, targetBase); err != nil {
				t.Fatal(err)
			}
			if tc.source != "" {
				if err := os.WriteFile(filepath.Join(base, "dovecot-keywords"), []byte(tc.source), 0600); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(targetBase, "dovecot-keywords")
			if tc.directory {
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(target, []byte(tc.target), 0600); err != nil {
				t.Fatal(err)
			}
			original := trackedRawPath(t, a, id)
			name, _, _, _ := splitMaildirName(filepath.Base(original))
			path := filepath.Join(base, "cur", name+maildirFlagSeparator()+tc.flags)
			if err := os.Rename(original, path); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec("UPDATE messages SET raw_path=? WHERE id=?", path, id); err != nil {
				t.Fatal(err)
			}
			before, err := a.maildirMessageState(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.moveMessageMaildir(t.Context(), id, archive); err == nil {
				t.Fatal("reported success without a usable keyword mapping")
			}
			if after, err := a.maildirMessageState(t.Context(), id); err != nil || after != before {
				t.Fatalf("failed move changed state: before=%+v after=%+v err=%v", before, after, err)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, raw) {
				t.Fatalf("failed move changed original: %v", err)
			}
			if !tc.directory {
				if got, err := os.ReadFile(target); err != nil || string(got) != tc.target {
					t.Fatalf("failed move changed target mapping: %q err=%v", got, err)
				}
			}
			if entries, err := os.ReadDir(filepath.Join(targetBase, "cur")); err != nil || len(entries) != 0 {
				t.Fatalf("failed move published a message: %v %v", entries, err)
			}
			if _, err := os.Stat(filepath.Join(targetBase, "dovecot-uidlist.lock")); !os.IsNotExist(err) {
				t.Fatalf("failed move leaked keyword lock: %v", err)
			}
		})
	}
}

func TestMaildirKeywordsConcurrentWriters(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "dovecot-keywords"), []byte("0 $Keep\n"), 0600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		index int
		path  string
		err   error
	}
	const count = 16
	done := make(chan result, count)
	start := make(chan struct{})
	for i := range count {
		source := filepath.Join(root, fmt.Sprintf("source-%d", i))
		if err := os.Mkdir(source, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "dovecot-keywords"), fmt.Appendf(nil, "0 $Todo%d\n", i), 0600); err != nil {
			t.Fatal(err)
		}
		from := filepath.Join(source, "cur", "message"+maildirFlagSeparator()+"a")
		to := filepath.Join(target, "cur", filepath.Base(from))
		go func() {
			<-start
			path, err := a.maildirPathWithMovedKeywords(t.Context(), from, to)
			done <- result{i, path, err}
		}()
	}
	close(start)
	for range count {
		got := <-done
		if got.err != nil {
			t.Errorf("writer %d: %v", got.index, got.err)
			continue
		}
		if names := maildirKeywordNamesForTest(t, got.path); !slices.Equal(names, []string{fmt.Sprintf("$todo%d", got.index)}) {
			t.Errorf("writer %d mapped to %v", got.index, names)
		}
	}
	data, err := os.ReadFile(filepath.Join(target, "dovecot-keywords"))
	if err != nil || len(strings.Split(strings.TrimSpace(string(data)), "\n")) != count+1 || !bytes.HasPrefix(data, []byte("0 $Keep\n")) {
		t.Fatalf("concurrent writes lost a mapping: %q err=%v", data, err)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 1 || entries[0].Name() != "dovecot-keywords" {
		t.Fatalf("unexpected leftover files: %v err=%v", entries, err)
	}
}

func TestMaildirKeywordsWaitForDovecotLock(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	for _, dir := range []string{source, target} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "dovecot-keywords"), []byte("0 $Todo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(target, "dovecot-uidlist.lock")
	if err := os.WriteFile(lock, []byte("other writer\n"), 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			path, err := a.maildirPathWithMovedKeywords(t.Context(), filepath.Join(source, "cur", "msg:2,a"), filepath.Join(target, "cur", "msg:2,a"))
			if err == nil && filepath.Base(path) != "msg:2,b" {
				err = fmt.Errorf("used mapping from before lock acquisition: %s", path)
			}
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("did not wait for existing Dovecot lock: %v", err)
		default:
		}
		if err := os.WriteFile(filepath.Join(target, "dovecot-keywords"), []byte("0 $Done\n1 $Todo\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestMaildirKeywordLockCancellation(t *testing.T) {
	for _, cancelWait := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelWait), func(t *testing.T) {
			root := t.TempDir()
			lock := filepath.Join(root, "dovecot-uidlist.lock")
			if err := os.WriteFile(lock, []byte("other writer\n"), 0600); err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				start := time.Now()
				go func() {
					unlock, err := lockMaildirKeywords(ctx, root)
					if unlock != nil {
						unlock()
					}
					done <- err
				}()
				want := context.DeadlineExceeded
				if cancelWait {
					synctest.Wait()
					cancel()
					want = context.Canceled
				}
				if err := <-done; !errors.Is(err, want) {
					t.Fatalf("lock wait error=%v, want %v", err, want)
				}
				if !cancelWait && time.Since(start) != 5*time.Second {
					t.Fatalf("lock wait took %s, want 5s", time.Since(start))
				}
			})
			if got, err := os.ReadFile(lock); err != nil || string(got) != "other writer\n" {
				t.Fatalf("waiter changed another writer's lock: %q err=%v", got, err)
			}
		})
	}
}

func TestMaildirKeywordLockDovecotFormat(t *testing.T) {
	root := t.TempDir()
	unlock, err := lockMaildirKeywords(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	unlock = sync.OnceFunc(unlock)
	t.Cleanup(unlock)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "dovecot-uidlist.lock")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != fmt.Sprintf("%d:%s", os.Getpid(), host) {
		t.Fatalf("dotlock contents do not match Dovecot's process format: %v", err)
	}
	unlock()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dotlock not removed after releasing it: %v", err)
	}
}
