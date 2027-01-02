package app

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultLogoPackManifestURL = "https://raw.githubusercontent.com/AL-XJH/blue-mail/main/assets/logos/manifest.json"
	maxLogoPackManifestBytes   = 1 << 20
	maxLogoPackDownloadBytes   = 128 << 20
	maxLogoPackUnpackedBytes   = 512 << 20
	logoPackMetaFile           = ".pack.json"
)

// logoPackManifest 描述 GitHub 上的一个品牌图标包。sha256 覆盖压缩包本身，
// 下载后先校验再解包，避免把半截文件或错误内容写进正在服务的目录。
type logoPackManifest struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`
}

type installedLogoPack struct {
	Version   string    `json:"version"`
	SHA256    string    `json:"sha256"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	AppliedAt time.Time `json:"appliedAt"`
}

type logoPackStatus struct {
	Dir       string             `json:"dir"`
	Source    string             `json:"source"`
	Installed *installedLogoPack `json:"installed"`
	Files     int                `json:"files"`
}

var logoPackUpdateMu sync.Mutex

// Readers can continue during download and extraction. Only publication,
// rollback and cache invalidation need exclusive access to the live files.
var logoPackFilesMu sync.RWMutex

func logoPackManifestURL() string {
	return getenv("BLUE_MAIL_LOGO_MANIFEST_URL", defaultLogoPackManifestURL)
}

func allowedLogoPackHost(host string) bool {
	switch strings.ToLower(host) {
	case "raw.githubusercontent.com",
		"github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com",
		"codeload.github.com":
		return true
	}
	return false
}

func logoPackHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" || !allowedLogoPackHost(req.URL.Hostname()) {
				return fmt.Errorf("redirect to disallowed host %q", req.URL.Host)
			}
			return nil
		},
	}
}

func validLogoPackManifest(m logoPackManifest) error {
	if strings.TrimSpace(m.Version) == "" || len(m.Version) > 64 {
		return errors.New("logo pack version is missing or too long")
	}
	if len(m.SHA256) != sha256.Size*2 {
		return errors.New("logo pack sha256 is invalid")
	}
	if _, err := hex.DecodeString(m.SHA256); err != nil {
		return errors.New("logo pack sha256 is invalid")
	}
	if m.Files <= 0 || m.Files > 1_000_000 {
		return errors.New("logo pack file count is invalid")
	}
	if m.Bytes < 0 || m.Bytes > maxLogoPackUnpackedBytes {
		return errors.New("logo pack size is invalid")
	}
	parsed, err := url.Parse(m.URL)
	if err != nil || parsed.Scheme != "https" || !allowedLogoPackHost(parsed.Hostname()) {
		return errors.New("logo pack url is not an allowed GitHub address")
	}
	return nil
}

func (a *App) senderLogoDir() string {
	return strings.TrimSpace(a.config().SenderLogoDir)
}

func (a *App) handleGetSenderLogoPack(w http.ResponseWriter, r *http.Request) {
	dir := a.senderLogoDir()
	status := logoPackStatus{Dir: dir, Source: logoPackManifestURL()}
	err := readLogoPackStatus(&status)
	if err != nil {
		if a.log != nil {
			a.log.Error("failed to read sender logo pack status", "error", err)
		}
		respondError(w, http.StatusInternalServerError, "failed to read sender logo pack status")
		return
	}
	respondJSON(w, http.StatusOK, status)
}

func readLogoPackStatus(status *logoPackStatus) error {
	logoPackFilesMu.RLock()
	defer logoPackFilesMu.RUnlock()
	if status.Dir == "" {
		return nil
	}
	dir, err := os.Open(status.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read logo directory: %w", err)
	}
	defer dir.Close()
	files := 0
	for {
		entries, err := dir.ReadDir(256)
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read logo directory: %w", err)
		}
		for _, entry := range entries {
			if !entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
				files++
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	status.Files += files
	data, err := os.ReadFile(filepath.Join(status.Dir, logoPackMetaFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read logo pack metadata: %w", err)
	}
	var meta installedLogoPack
	if err := json.Unmarshal(data, &meta); err != nil {
		return fmt.Errorf("decode logo pack metadata: %w", err)
	}
	if strings.TrimSpace(meta.Version) == "" {
		return errors.New("logo pack metadata has no version")
	}
	status.Installed = &meta
	return nil
}

func (a *App) handleUpdateSenderLogoPack(w http.ResponseWriter, r *http.Request) {
	if !logoPackUpdateMu.TryLock() {
		respondError(w, http.StatusConflict, "logo pack update already running")
		return
	}
	defer logoPackUpdateMu.Unlock()

	dir := a.senderLogoDir()
	if dir == "" {
		respondError(w, http.StatusInternalServerError, "sender logo directory is not configured")
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create sender logo directory")
		return
	}
	cleanupLogoPackStaging(dir)

	started := time.Now()
	manifest, err := fetchLogoPackManifest(r.Context())
	if err != nil {
		if a.log != nil {
			a.log.Error("failed to fetch logo pack manifest", "error", err)
		}
		respondError(w, http.StatusBadGateway, "failed to fetch logo pack manifest from GitHub")
		return
	}

	archive, err := downloadLogoPack(r.Context(), manifest)
	if err != nil {
		if a.log != nil {
			a.log.Error("failed to download logo pack", "version", manifest.Version, "error", err)
		}
		respondError(w, http.StatusBadGateway, "failed to download logo pack from GitHub")
		return
	}
	defer os.Remove(archive)

	files, err := applyLogoPack(dir, archive, manifest)
	if err != nil {
		if a.log != nil {
			a.log.Error("failed to apply logo pack", "version", manifest.Version, "error", err)
		}
		respondError(w, http.StatusInternalServerError, "failed to apply logo pack")
		return
	}
	if a.log != nil {
		a.log.Info("sender logo pack updated", "version", manifest.Version, "files", files, "duration", time.Since(started))
	}
	a.auditAdmin(r, "settings.sender_logos.update", "")
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"version":    manifest.Version,
		"files":      files,
		"bytes":      manifest.Bytes,
		"durationMs": time.Since(started).Milliseconds(),
	})
}

func fetchLogoPackManifest(ctx context.Context) (logoPackManifest, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, logoPackManifestURL(), nil)
	if err != nil {
		return logoPackManifest{}, err
	}
	resp, err := logoPackHTTPClient(20 * time.Second).Do(req)
	if err != nil {
		return logoPackManifest{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return logoPackManifest{}, fmt.Errorf("manifest returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxLogoPackManifestBytes+1))
	if err != nil {
		return logoPackManifest{}, err
	}
	if len(data) > maxLogoPackManifestBytes {
		return logoPackManifest{}, errors.New("manifest is too large")
	}
	var manifest logoPackManifest
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	if err := decoder.Decode(&manifest); err != nil {
		return logoPackManifest{}, err
	}
	if err := validLogoPackManifest(manifest); err != nil {
		return logoPackManifest{}, err
	}
	return manifest, nil
}

func downloadLogoPack(ctx context.Context, manifest logoPackManifest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifest.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := logoPackHTTPClient(180 * time.Second).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxLogoPackDownloadBytes {
		return "", errors.New("logo pack is too large")
	}

	tmp, err := os.CreateTemp("", "blue-mail-logo-pack-*.tar.gz")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(resp.Body, maxLogoPackDownloadBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", closeErr
	}
	if written > maxLogoPackDownloadBytes {
		_ = os.Remove(tmpPath)
		return "", errors.New("logo pack is too large")
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != strings.ToLower(manifest.SHA256) {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("logo pack sha256 mismatch: got %s", got)
	}
	return tmpPath, nil
}

func cleanupLogoPackStaging(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".staging-") {
			_ = os.RemoveAll(filepath.Join(dir, entry.Name()))
		}
	}
}

// applyLogoPack 在目标目录内的 .staging-* 完成解包与校验，全部通过后才逐文件
// 覆盖正式目录，最后删掉新包里不存在的旧图标。解包失败不会碰正在服务的文件。
func applyLogoPack(dir, archive string, manifest logoPackManifest) (int, error) {
	file, err := os.Open(archive)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return 0, err
	}
	defer gz.Close()

	staging, err := os.MkdirTemp(dir, ".staging-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(staging)

	names := make(map[string]struct{})
	var total int64
	// Bound the entire stream, including tar headers, padding and the data
	// consumed while checking the gzip footer. Allow for long-name records.
	stream := &io.LimitedReader{R: gz, N: manifest.Bytes + int64(manifest.Files)*2048 + (1 << 20)}
	reader := tar.NewReader(stream)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
		name := strings.TrimPrefix(header.Name, "./")
		name = strings.TrimPrefix(name, "logos/")
		if header.Typeflag == tar.TypeDir {
			if name == "" {
				continue
			}
			return 0, fmt.Errorf("unexpected directory %q in logo pack", header.Name)
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
			return 0, fmt.Errorf("unsupported entry %q in logo pack", header.Name)
		}
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
			return 0, fmt.Errorf("unsafe path %q in logo pack", header.Name)
		}
		if strings.HasPrefix(name, ".") || len(name) > 200 {
			return 0, fmt.Errorf("invalid file name %q in logo pack", header.Name)
		}
		if _, exists := names[name]; exists {
			return 0, fmt.Errorf("duplicate file %q in logo pack", name)
		}
		if len(names) >= manifest.Files {
			return 0, errors.New("logo pack exceeds declared file count")
		}
		if header.Size < 0 || header.Size > maxLogoPackUnpackedBytes-total || header.Size > manifest.Bytes-total {
			return 0, errors.New("logo pack expands beyond the size limit")
		}
		target := filepath.Join(staging, name)
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return 0, err
		}
		written, copyErr := io.CopyN(out, reader, header.Size)
		closeErr := out.Close()
		if copyErr != nil {
			return 0, copyErr
		}
		if closeErr != nil {
			return 0, closeErr
		}
		if written != header.Size {
			return 0, fmt.Errorf("short read for %q", name)
		}
		total += written
		names[name] = struct{}{}
	}
	// tar stops on its own end blocks, before gzip necessarily checks the CRC.
	if _, err := io.Copy(io.Discard, stream); err != nil {
		return 0, err
	}
	if stream.N == 0 {
		return 0, errors.New("logo pack stream exceeds size limit")
	}
	if len(names) != manifest.Files || total != manifest.Bytes {
		return 0, fmt.Errorf("logo pack contains %d files and %d bytes, manifest declares %d and %d", len(names), total, manifest.Files, manifest.Bytes)
	}

	meta := installedLogoPack{
		Version:   manifest.Version,
		SHA256:    strings.ToLower(manifest.SHA256),
		Files:     len(names),
		Bytes:     manifest.Bytes,
		AppliedAt: time.Now().UTC(),
	}
	// Stage metadata and detect blocked destinations before replacing or
	// pruning any live files. Publish the version only after the files succeed.
	if err := writeInstalledLogoPack(staging, meta); err != nil {
		return 0, err
	}
	return publishLogoPack(dir, staging, names)
}

func publishLogoPack(dir, staging string, names map[string]struct{}) (int, error) {
	// Use a separate directory so cleanup of an interrupted extraction can
	// never remove the only surviving copy after a rollback error.
	backup, err := os.MkdirTemp(dir, ".rollback-")
	if err != nil {
		return 0, err
	}
	keepBackup := false
	defer func() {
		if !keepBackup {
			_ = os.RemoveAll(backup)
		}
	}()
	logoPackFilesMu.Lock()
	defer logoPackFilesMu.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var replaced, stale []string
	for _, entry := range entries {
		name := entry.Name()
		if _, keep := names[name]; keep || name == logoPackMetaFile {
			if entry.IsDir() {
				return 0, fmt.Errorf("logo destination %q is a directory", name)
			}
			if keep {
				replaced = append(replaced, name)
			}
			continue
		}
		if entry.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		switch strings.ToLower(filepath.Ext(name)) {
		case ".svg", ".png", ".ico":
			stale = append(stale, name)
		}
	}
	defer clearSenderLogoCache()
	var saved, installed []string
	rollback := func(cause error) (int, error) {
		var restoreErr error
		for _, name := range installed {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				restoreErr = errors.Join(restoreErr, err)
			}
		}
		for _, name := range saved {
			if err := os.Rename(filepath.Join(backup, name), filepath.Join(dir, name)); err != nil {
				restoreErr = errors.Join(restoreErr, err)
			}
		}
		if restoreErr != nil {
			keepBackup = true
			return 0, errors.Join(cause, fmt.Errorf("logo rollback failed, backup retained at %s: %w", backup, restoreErr))
		}
		return 0, cause
	}
	for _, name := range replaced {
		// Hard links keep each old file visible until its atomic replacement.
		// Filesystems without hard links can still rename within the directory.
		from, to := filepath.Join(dir, name), filepath.Join(backup, name)
		if err := os.Link(from, to); err != nil {
			if err := os.Rename(from, to); err != nil {
				return rollback(err)
			}
		}
		saved = append(saved, name)
	}
	for name := range names {
		if err := os.Rename(filepath.Join(staging, name), filepath.Join(dir, name)); err != nil {
			return rollback(err)
		}
		installed = append(installed, name)
	}
	for _, name := range stale {
		if err := os.Rename(filepath.Join(dir, name), filepath.Join(backup, name)); err != nil {
			return rollback(err)
		}
		saved = append(saved, name)
	}
	if err := os.Rename(filepath.Join(staging, logoPackMetaFile), filepath.Join(dir, logoPackMetaFile)); err != nil {
		return rollback(err)
	}
	return len(names), nil
}

func writeInstalledLogoPack(dir string, meta installedLogoPack) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pack.json.tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, logoPackMetaFile)); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
