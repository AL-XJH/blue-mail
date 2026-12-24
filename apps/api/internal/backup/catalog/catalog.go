// Package catalog is a host-published, authenticated inventory of encrypted
// artifacts. Web requests select IDs, never arbitrary filesystem paths or hashes.
package catalog

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"
)

var ErrInvalid = errors.New("invalid or unavailable backup artifact")
var idPattern = regexp.MustCompile(`^bac_[a-f0-9]{32}$`)

// MaxArtifactBytes 是 API 与命令行发布工具共用的加密备份工件大小上限。
const MaxArtifactBytes int64 = 1 << 30

// 进程被强杀时 Publish 的 defer 不会执行，过期临时文件只在后续发布时顺带回收。
// 阈值取 24 小时，避免误删仍在缓慢拷贝的大备份。
const stalePartialAge = 24 * time.Hour

// List 只返回认证有效的工件；数量上限按工件而不是目录项计算，因为每个工件
// 同时占用 .age 与 .json 两个目录项。
const maxCatalogEntries = 1000

type Entry struct {
	Version     int       `json:"version"`
	ID          string    `json:"id"`
	SHA256      string    `json:"sha256"`
	Bytes       int64     `json:"bytes"`
	PublishedAt time.Time `json:"publishedAt"`
}

type signedEntry struct {
	Entry Entry  `json:"entry"`
	MAC   string `json:"mac"`
}

func ValidID(id string) bool { return idPattern.MatchString(id) }

func tag(entry Entry, key []byte) ([]byte, error) {
	return tagWithInfo(entry, key, "blue-mail/backup/artifact-catalog/v1")
}

func tagLegacy(entry Entry, key []byte) ([]byte, error) {
	return tagWithInfo(entry, key, "lanqin/backup/artifact-catalog/v1")
}

func tagWithInfo(entry Entry, key []byte, info string) ([]byte, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	derived := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, key, nil, []byte(info)), derived); err != nil {
		return nil, ErrInvalid
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return nil, ErrInvalid
	}
	mac := hmac.New(sha256.New, derived)
	mac.Write(data)
	return mac.Sum(nil), nil
}

// Publish copies the verified ciphertext, then publishes the authenticated
// descriptor last. It never overwrites objects, follows input symlinks, stores
// private recovery keys or claims to have decrypted the archive.
func Publish(ctx context.Context, directory, source, expected string, key []byte, maxBytes int64) (Entry, error) {
	var empty Entry
	want, err := hex.DecodeString(expected)
	if err != nil || len(want) != sha256.Size || len(key) != 32 || maxBytes < 1 || maxBytes > 5<<30 {
		return empty, ErrInvalid
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return empty, fmt.Errorf("open catalog directory: %w", err)
	}
	defer root.Close()
	removeStalePartials(root)
	info, err := os.Lstat(source)
	if err != nil {
		return empty, fmt.Errorf("stat source artifact: %w", err)
	}
	if !info.Mode().IsRegular() {
		return empty, ErrInvalid
	}
	in, err := os.Open(source)
	if err != nil {
		return empty, fmt.Errorf("open source artifact: %w", err)
	}
	defer in.Close()
	opened, err := in.Stat()
	if err != nil {
		return empty, fmt.Errorf("stat open source artifact: %w", err)
	}
	if !os.SameFile(info, opened) || opened.Size() > maxBytes {
		return empty, ErrInvalid
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return empty, err
	}
	id := "bac_" + hex.EncodeToString(nonce[:])
	partial := ".partial-" + id
	file, err := root.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return empty, fmt.Errorf("create partial artifact: %w", err)
	}
	defer root.Remove(partial)
	defer file.Close()
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, digest), io.LimitReader(cancelReader{ctx, in}, maxBytes+1))
	if err != nil {
		return empty, fmt.Errorf("copy source artifact: %w", err)
	}
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	if n != opened.Size() || n > maxBytes || !hmac.Equal(digest.Sum(nil), want) {
		return empty, ErrInvalid
	}
	magic := make([]byte, len("age-encryption.org/v1\n"))
	if _, err := file.ReadAt(magic, 0); err != nil {
		return empty, fmt.Errorf("read artifact header: %w", err)
	}
	if string(magic) != "age-encryption.org/v1\n" {
		return empty, ErrInvalid
	}
	entry := Entry{Version: 1, ID: id, SHA256: hex.EncodeToString(want), Bytes: n, PublishedAt: time.Now().UTC()}
	mac, err := tag(entry, key)
	if err != nil {
		return empty, err
	}
	if err := file.Sync(); err != nil {
		return empty, fmt.Errorf("sync artifact: %w", err)
	}
	if err := file.Close(); err != nil {
		return empty, fmt.Errorf("close artifact: %w", err)
	}
	if err := root.Link(partial, id+".age"); err != nil {
		return empty, fmt.Errorf("link artifact: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			root.Remove(id + ".age") // Only the object this invocation just created.
		}
	}()
	metadata := partial + ".json"
	manifest, err := root.OpenFile(metadata, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return empty, fmt.Errorf("create artifact descriptor: %w", err)
	}
	defer root.Remove(metadata)
	defer manifest.Close()
	if err := json.NewEncoder(manifest).Encode(signedEntry{Entry: entry, MAC: hex.EncodeToString(mac)}); err != nil {
		return empty, err
	}
	if err := manifest.Sync(); err != nil {
		return empty, fmt.Errorf("sync artifact descriptor: %w", err)
	}
	if err := manifest.Close(); err != nil {
		return empty, fmt.Errorf("close artifact descriptor: %w", err)
	}
	if ctx.Err() != nil {
		return empty, ctx.Err()
	}
	if err := root.Link(metadata, id+".json"); err != nil {
		return empty, fmt.Errorf("link artifact descriptor: %w", err)
	}
	if err := syncDirectory(root); err != nil {
		root.Remove(id + ".json")
		return empty, err
	}
	committed = true
	return entry, nil
}

// removeStalePartials 是尽力而为的清理：删除明确过期的普通临时文件，以及没有
// 描述符的 .age 孤儿。正在发布中的文件不受影响，清理失败也不能阻断新的备份。
func removeStalePartials(root *os.Root) {
	dir, err := root.Open(".")
	if err != nil {
		return
	}
	defer dir.Close()
	orphanAges := []string{}
	for {
		entries, readErr := dir.ReadDir(256)
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".partial-") {
				info, err := entry.Info()
				if err != nil || !info.Mode().IsRegular() || time.Since(info.ModTime()) < stalePartialAge {
					continue
				}
				root.Remove(name)
				continue
			}
			if !strings.HasSuffix(name, ".age") || !ValidID(strings.TrimSuffix(name, ".age")) {
				continue
			}
			orphanAges = append(orphanAges, name)
		}
		if readErr != nil {
			break
		}
	}
	for _, name := range orphanAges {
		// 只有完全缺少描述符时才回收。存在坏描述符的工件保留给人工判断，
		// 避免把仍可恢复的密文提前删掉。发布过程中的 .partial 仍可能存在，
		// 必须在两个 link 之间保留新密文。
		id := strings.TrimSuffix(name, ".age")
		if _, err := root.Lstat(id + ".json"); err == nil || !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if _, err := root.Lstat(".partial-" + id); err == nil || !errors.Is(err, os.ErrNotExist) {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		root.Remove(name)
	}
}

// PruneExcept is Prune but always retains the given artifact IDs. Callers use
// this to protect artifacts still referenced by queued jobs, which may be older
// than the newest keep entries.
func PruneExcept(ctx context.Context, directory string, keep int, protected map[string]struct{}, key []byte, maxBytes int64) (int, error) {
	if keep < 1 || keep > 100 || len(key) != 32 {
		return 0, ErrInvalid
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return 0, ErrInvalid
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return 0, err
	}
	type published struct {
		id string
		at time.Time
	}
	items := []published{}
	broken := []published{}
	descriptors := map[string]struct{}{}
	orphanAges := []string{}
	for _, file := range entries {
		name := file.Name()
		if !file.Type().IsRegular() {
			continue
		}
		if strings.HasSuffix(name, ".json") && ValidID(strings.TrimSuffix(name, ".json")) {
			id := strings.TrimSuffix(name, ".json")
			descriptors[id] = struct{}{}
			handle, entry, err := openArtifact(root, id, key, maxBytes)
			if err != nil {
				// 坏描述符记下修改时间，等下面和正常条目一起按时间回收。
				if info, statErr := file.Info(); statErr == nil {
					broken = append(broken, published{id: id, at: info.ModTime()})
				}
				continue
			}
			handle.Close()
			items = append(items, published{id: id, at: entry.PublishedAt})
		} else if strings.HasSuffix(name, ".age") && ValidID(strings.TrimSuffix(name, ".age")) {
			orphanAges = append(orphanAges, name)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].at.Equal(items[j].at) {
			return items[i].id > items[j].id
		}
		return items[i].at.After(items[j].at)
	})
	removed := 0
	// 打不开的描述符不参与保留计数，但过了保留窗口也要连同对应密文一起清掉：
	// 否则一次崩溃留下的半截 .json 会永久占位，既不能列举也不能回收，只能登机器
	// 手工删。
	if len(items) > keep {
		oldestKept := items[keep].at
		for _, item := range broken {
			if !item.at.Before(oldestKept) {
				continue
			}
			if _, ok := protected[item.id]; ok {
				continue
			}
			if err := ctx.Err(); err != nil {
				return removed, err
			}
			if err := root.Remove(item.id + ".json"); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, err
			}
			if err := root.Remove(item.id + ".age"); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, err
			}
			removed++
		}
	}
	for i, item := range items {
		if i < keep {
			continue
		}
		if _, ok := protected[item.id]; ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		// Remove the descriptor first: an interrupted prune leaves an orphan
		// ciphertext, never a descriptor pointing at a deleted object.
		if err := root.Remove(item.id + ".json"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		if err := root.Remove(item.id + ".age"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed++
	}
	for _, name := range orphanAges {
		id := strings.TrimSuffix(name, ".age")
		if _, ok := descriptors[id]; ok {
			continue
		}
		if _, ok := protected[id]; ok {
			continue
		}
		// 目录扫描后可能有并发发布补上描述符或仍在写 .partial，删除前再确认一次。
		if _, err := root.Lstat(id + ".json"); err == nil || !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if _, err := root.Lstat(".partial-" + id); err == nil || !errors.Is(err, os.ErrNotExist) {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// Open validates the authenticated descriptor and pins a regular file handle.
// The consumer must still hash the actual bytes before any network upload.
func Open(directory, id string, key []byte, maxBytes int64) (*os.File, Entry, error) {
	var empty Entry
	if !ValidID(id) || maxBytes < 1 {
		return nil, empty, ErrInvalid
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, empty, ErrInvalid
	}
	defer root.Close()
	return openArtifact(root, id, key, maxBytes)
}

// openArtifact 在已打开的目录上完成校验，避免调用方再次按路径解析。
func openArtifact(root *os.Root, id string, key []byte, maxBytes int64) (*os.File, Entry, error) {
	var empty Entry
	info, err := root.Lstat(id + ".json")
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return nil, empty, ErrInvalid
	}
	manifest, err := root.Open(id + ".json")
	if err != nil {
		return nil, empty, ErrInvalid
	}
	defer manifest.Close()
	opened, err := manifest.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, empty, ErrInvalid
	}
	var signed signedEntry
	decoder := json.NewDecoder(io.LimitReader(manifest, 8193))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&signed) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, empty, ErrInvalid
	}
	e := signed.Entry
	want, err := tag(e, key)
	wantLegacy, legacyErr := tagLegacy(e, key)
	got, decodeErr := hex.DecodeString(signed.MAC)
	digest, digestErr := hex.DecodeString(e.SHA256)
	macOK := (err == nil && hmac.Equal(want, got)) || (legacyErr == nil && hmac.Equal(wantLegacy, got))
	if !macOK || decodeErr != nil || e.Version != 1 || e.ID != id || e.Bytes < 1 || e.Bytes > maxBytes || e.PublishedAt.IsZero() || digestErr != nil || len(digest) != sha256.Size {
		return nil, empty, ErrInvalid
	}
	info, err = root.Lstat(id + ".age")
	if err != nil || !info.Mode().IsRegular() || info.Size() != e.Bytes {
		return nil, empty, ErrInvalid
	}
	file, err := root.Open(id + ".age")
	if err != nil {
		return nil, empty, ErrInvalid
	}
	opened, err = file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Size() != e.Bytes {
		file.Close()
		return nil, empty, ErrInvalid
	}
	return file, e, nil
}

// ListWithSkipped is List plus the number of descriptors skipped because they
// failed authentication or were unreadable. Callers can surface that count so
// corruption is observable without breaking the valid part of the listing.
func ListWithSkipped(ctx context.Context, directory string, key []byte, maxBytes int64) ([]Entry, int, error) {
	root, err := os.OpenRoot(directory)
	if err != nil || len(key) != 32 || maxBytes < 1 {
		return nil, 0, ErrInvalid
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil, 0, ErrInvalid
	}
	defer dir.Close()
	entries := []Entry{}
	skipped := 0
	for {
		files, readErr := dir.ReadDir(256)
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return nil, skipped, err
			}
			name := file.Name()
			if filepath.Ext(name) != ".json" || !ValidID(strings.TrimSuffix(name, ".json")) {
				continue
			}
			handle, entry, err := openArtifact(root, strings.TrimSuffix(name, ".json"), key, maxBytes)
			if err != nil {
				// 单个坏描述符不能拖垮整页：计数后跳过，并在 Prune 里按时间回收。
				skipped++
				continue
			}
			handle.Close()
			entries = append(entries, entry)
			if len(entries) > maxCatalogEntries {
				return nil, skipped, ErrInvalid
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, skipped, ErrInvalid
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].PublishedAt.After(entries[j].PublishedAt) })
	return entries, skipped, nil
}

type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
