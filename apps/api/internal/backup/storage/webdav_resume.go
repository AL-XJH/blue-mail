package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Standard WebDAV has no interoperable byte-range append upload. Upload to an
// exclusive object name and verify a potentially lost full PUT acknowledgement.
// A partial/conflicting existing object is NEVER unconditionally overwritten;
// use a fresh checkpoint name instead so an interrupted PUT cannot block resume.
func (w *webdavUploader) resume(ctx context.Context, a *artifact, store CheckpointStore) (string, error) {
	state, err := loadTransfer(ctx, store, w.destination, w.binding, a)
	if err != nil {
		return "", err
	}
	if transport, ok := w.client.Transport.(*restrictedTransport); ok {
		transport.methods = map[string]bool{http.MethodGet: true, http.MethodPut: true, http.MethodDelete: true}
	}
	u := *w.base
	u.Path = strings.TrimSuffix(u.Path, "/") + "/" + state.Name
	if state.Phase != "prepared" {
		found, err := w.verifyTransferObject(ctx, u.String(), a)
		if err != nil {
			var failure *uploadError
			if state.Phase != "uploading" || !errors.As(err, &failure) || failure.code != "remote_verification_failed" {
				return "", err
			}
			if err := w.rotateTransfer(ctx, state, store); err != nil {
				return "", err
			}
			u.Path = strings.TrimSuffix(w.base.Path, "/") + "/" + state.Name
		}
		if err == nil && found {
			return completeTransfer(ctx, store, w.destination.ID, state, state.Name)
		}
		if err == nil && state.Phase == "completed" {
			return "", &uploadError{code: "remote_verification_failed"}
		}
	}
	state.Phase = "uploading"
	if err := saveTransfer(ctx, store, w.destination.ID, *state); err != nil {
		return "", err
	}
	if err := w.put(ctx, state.Name, io.NewSectionReader(a.file, 0, a.size), a); err != nil {
		return "", err
	}
	// Even a reported successful PUT needs a full readback before this durable
	// checkpoint is marked complete. Failure keeps the name so the next resume
	// can verify it, or rotate to a fresh name if only a partial object exists.
	found, err := w.verifyTransferObject(ctx, u.String(), a)
	if err != nil {
		var failure *uploadError
		if !errors.As(err, &failure) || failure.code != "remote_verification_failed" {
			return "", err
		}
		// 服务器可能写入截断/部分对象。旧名字已不可信，持久化轮换后的名字并
		// 返回可重试错误，让下一次尝试使用全新对象而不是把目标永久判失败。
		if err := w.rotateTransfer(ctx, state, store); err != nil {
			return "", err
		}
		return "", &uploadError{code: "upload_completion_uncertain", retry: true}
	}
	if !found {
		return "", &uploadError{code: "upload_completion_uncertain", retry: true}
	}
	return completeTransfer(ctx, store, w.destination.ID, state, state.Name)
}

// rotateTransfer persists a fresh exclusive object name before abandoning the
// previous one. The old object has no receipt, so retention cannot reclaim it;
// remove it on a best-effort basis and never turn cleanup failure into an upload
// failure. The checkpoint lease serializes writers for this destination.
func (w *webdavUploader) rotateTransfer(ctx context.Context, state *Checkpoint, store CheckpointStore) error {
	abandoned := state.Name
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return &uploadError{code: "random_source_failed"}
	}
	state.Name, state.ObjectKey = "blue-mail-"+hex.EncodeToString(nonce[:])+".age", ""
	if err := saveTransfer(ctx, store, w.destination.ID, *state); err != nil {
		return err
	}
	w.deleteAbandoned(ctx, abandoned)
	return nil
}

func (w *webdavUploader) deleteAbandoned(ctx context.Context, name string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	u := *w.base
	u.Path = strings.TrimSuffix(u.Path, "/") + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.String(), nil)
	if err != nil {
		return
	}
	req.SetBasicAuth(w.username, w.password)
	r, err := w.client.Do(req)
	if err != nil {
		return
	}
	r.Body.Close()
}

func (w *webdavUploader) verifyTransferObject(ctx context.Context, endpoint string, a *artifact) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, &uploadError{code: "invalid_request"}
	}
	req.SetBasicAuth(w.username, w.password)
	r, err := w.client.Do(req)
	if err != nil {
		return false, classify(err)
	}
	if r.StatusCode == http.StatusOK {
		if err := verifyTransferredBody(ctx, r.Body, a); err != nil {
			return false, err
		}
		return true, nil
	}
	r.Body.Close()
	if r.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, statusError(r.StatusCode)
}
