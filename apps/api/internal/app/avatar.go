package app

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxAvatarBytes = 2 << 20 // 2 MiB

func (a *App) avatarPath(userID string) string {
	userID = strings.TrimSpace(userID)
	if userID == "" || strings.ContainsAny(userID, `/\`) || userID == "." || userID == ".." {
		return ""
	}
	return filepath.Join(a.config().DataDir, "avatars", userID)
}

func (a *App) userAvatarURL(userID string) string {
	path := a.avatarPath(userID)
	if path == "" {
		return ""
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxAvatarBytes {
		return ""
	}
	return "/api/me/avatar?v=" + info.ModTime().UTC().Format("20060102150405.000000000")
}

func (a *App) handleGetAvatar(w http.ResponseWriter, r *http.Request) {
	path := a.avatarPath(currentUser(r).ID)
	if path == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	data, err := readUploadedImage(path, maxAvatarBytes)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to read avatar")
		return
	}
	kind := http.DetectContentType(data)
	if !validAvatarType(kind) {
		http.NotFound(w, r)
		return
	}
	serveUploadedImage(w, r, "avatar", kind, data)
}

func validAvatarType(contentType string) bool {
	switch contentType {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return true
	}
	return false
}

// Apply the upload limits on reads too, including files restored from disk.
func readUploadedImage(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	return readUploadedImageVersion(path, info, limit)
}

func readUploadedImageVersion(path string, info os.FileInfo, limit int64) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		data, err := readImageFile(path, info, limit)
		if !errors.Is(err, os.ErrNotExist) || attempt == 2 {
			return data, err
		}
		// Uploads publish complete files by rename. Retry a changed version,
		// while stable missing/invalid images keep their existing result.
		current, statErr := os.Lstat(path)
		if statErr != nil {
			return nil, statErr
		}
		if os.SameFile(info, current) && info.Size() == current.Size() && info.ModTime().Equal(current.ModTime()) {
			return nil, err
		}
		info = current
	}
}

// The cache and the reader must refer to the same regular file across a rename.
func readImageFile(path string, info os.FileInfo, limit int64) ([]byte, error) {
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, os.ErrNotExist
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) || opened.Size() != info.Size() || !opened.ModTime().Equal(info.ModTime()) {
		return nil, os.ErrNotExist
	}
	return readSizedImage(file, opened.Size(), limit)
}

// Both the open file and the parsed multipart part have a known, bounded size.
// Probe one extra byte so an in-place change cannot produce a truncated image.
func readSizedImage(r io.Reader, size, limit int64) ([]byte, error) {
	if size <= 0 || size > limit {
		return nil, os.ErrNotExist
	}
	data := make([]byte, size+1)
	n, err := io.ReadFull(r, data)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	if int64(n) != size {
		return nil, os.ErrNotExist
	}
	return data[:n], nil
}

// HTTP dates only distinguish seconds. An upload can replace a previous
// image within that second, so validate the bytes without a date fallback.
func serveUploadedImage(w http.ResponseWriter, r *http.Request, name, contentType string, data []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func (a *App) handleUploadAvatar(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarBytes+1<<20)
	if err := r.ParseMultipartForm(maxAvatarBytes); err != nil {
		badRequest(w, errors.New("invalid or oversized image"))
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		badRequest(w, errors.New("image file is required"))
		return
	}
	defer file.Close()
	data, err := readSizedImage(file, header.Size, maxAvatarBytes)
	if err != nil {
		badRequest(w, errors.New("image must be under 2 MB"))
		return
	}
	if !validAvatarType(http.DetectContentType(data)) {
		badRequest(w, errors.New("avatar must be a JPEG, PNG, GIF or WebP image"))
		return
	}
	path := a.avatarPath(currentUser(r).ID)
	if path == "" {
		respondError(w, http.StatusInternalServerError, "invalid avatar path")
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create avatar directory")
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".avatar-*")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to store avatar")
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		respondError(w, http.StatusInternalServerError, "failed to store avatar")
		return
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		respondError(w, http.StatusInternalServerError, "failed to store avatar")
		return
	}
	if err := tmp.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to store avatar")
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to store avatar")
		return
	}
	cleanup = false
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "avatarUrl": a.userAvatarURL(currentUser(r).ID)})
}

func (a *App) handleDeleteAvatar(w http.ResponseWriter, r *http.Request) {
	path := a.avatarPath(currentUser(r).ID)
	if path == "" {
		respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		respondError(w, http.StatusInternalServerError, "failed to remove avatar")
		return
	}
	respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
