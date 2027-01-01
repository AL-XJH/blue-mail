package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Lowercase Maildir flags refer to each folder's dovecot-keywords, rather than
// mailbox-wide keyword IDs. Keep names when moving between those mappings.
func (a *App) maildirPathWithMovedKeywords(ctx context.Context, from, to string) (string, error) {
	source, target := filepath.Dir(filepath.Dir(from)), filepath.Dir(filepath.Dir(to))
	base, sep, flags, extra := splitMaildirName(filepath.Base(to))
	if sameMaildirPath(source, target) || !strings.ContainsAny(flags, "abcdefghijklmnopqrstuvwxyz") {
		return to, nil
	}
	_, sourceNames, err := readMaildirKeywords(source)
	if err != nil {
		return "", err
	}
	unlock, err := lockMaildirKeywords(ctx, target)
	if err != nil {
		return "", err
	}
	defer unlock()
	data, targetNames, err := readMaildirKeywords(target)
	if err != nil {
		return "", err
	}
	converted := []rune(flags)
	changed := false
	for i, flag := range converted {
		if flag < 'a' || flag > 'z' {
			continue
		}
		name, ok := sourceNames[int(flag-'a')]
		if !ok {
			return "", fmt.Errorf("Maildir keyword flag %c has no source mapping", flag)
		}
		index, free := -1, -1
		for n := 0; n < 26; n++ {
			other, used := targetNames[n]
			if used && strings.EqualFold(name, other) {
				index = n
				break
			}
			if !used && free < 0 {
				free = n
			}
		}
		if index < 0 {
			// Indices beyond z belong to Dovecot's index files and cannot be
			// represented by renaming a Maildir file. Do not lose the keyword.
			for n, other := range targetNames {
				if n >= 26 && strings.EqualFold(name, other) {
					return "", errors.New("target Maildir keyword requires Dovecot index storage")
				}
			}
			if free < 0 {
				return "", errors.New("target Maildir has no available keyword flag")
			}
			index = free
			targetNames[index] = name
			if len(data) > 0 && data[len(data)-1] != '\n' {
				data = append(data, '\n')
			}
			data = fmt.Appendf(data, "%d %s\n", index, name)
			changed = true
		}
		converted[i] = rune('a' + index)
	}
	if changed {
		if err := a.writeMaildirKeywords(target, data); err != nil {
			return "", err
		}
	}
	slices.Sort(converted)
	return filepath.Join(filepath.Dir(to), base+sep+string(slices.Compact(converted))+extra), nil
}

func readMaildirKeywords(folder string) ([]byte, map[int]string, error) {
	data, err := os.ReadFile(filepath.Join(folder, "dovecot-keywords"))
	names := make(map[int]string)
	if errors.Is(err, os.ErrNotExist) {
		return nil, names, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return nil, nil, errors.New("invalid Maildir keyword mapping")
		}
		index, err := strconv.Atoi(fields[0])
		_, duplicate := names[index]
		if err != nil || index < 0 || duplicate {
			return nil, nil, errors.New("invalid Maildir keyword index")
		}
		names[index] = fields[1]
	}
	return data, names, nil
}

// Dovecot serializes keyword writes with dovecot-uidlist.lock, and readers
// require dovecot-keywords to be published with an atomic rename. See:
// https://doc.dovecot.org/main/core/config/mailbox_formats/maildir.html
func lockMaildirKeywords(ctx context.Context, folder string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	path := filepath.Join(folder, "dovecot-uidlist.lock")
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err == nil {
			unlock := func() {
				_ = file.Close()
				_ = os.Remove(path)
			}
			host, err := os.Hostname()
			if err == nil {
				_, err = fmt.Fprintf(file, "%d:%s", os.Getpid(), host)
			}
			if err != nil {
				unlock()
				return nil, err
			}
			return unlock, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (a *App) writeMaildirKeywords(folder string, data []byte) error {
	file, err := os.CreateTemp(folder, ".dovecot-keywords-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := applyMaildirOwnership(file.Name()); err != nil {
		a.log.Warn("failed to chown Maildir keyword mapping", "error", err)
	}
	return os.Rename(file.Name(), filepath.Join(folder, "dovecot-keywords"))
}
