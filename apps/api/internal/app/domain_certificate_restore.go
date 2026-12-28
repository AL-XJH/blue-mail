package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
)

// Online snapshots retain the encrypted settings but do not copy the live
// TLS directory. Recreate missing files without placing another ACME order.
func (a *App) handleRestoreDomainCertificateFiles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ExpectedFingerprintSHA256 string `json:"expectedFingerprintSHA256"`
		Confirm                   bool   `json:"confirm"`
	}
	if err := decodeJSONWithLimit(r, &req, 4096); err != nil {
		badRequest(w, err)
		return
	}
	digest, err := hex.DecodeString(req.ExpectedFingerprintSHA256)
	if err != nil || len(digest) != sha256.Size || !req.Confirm {
		respondError(w, http.StatusBadRequest, "请确认恢复并提供已保存证书的 SHA-256 指纹")
		return
	}
	a.settingsUpdateMu.Lock()
	defer a.settingsUpdateMu.Unlock()
	ctx := r.Context()
	cfg := a.config()
	stored, err := a.readCertificateSettings(ctx)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "读取证书设置失败")
		return
	}
	source := certificateSourceOf(stored)
	if (source != certSourceManual && source != certSourceACMEDNS) || stored[certKeyChainPEM] == "" {
		respondError(w, http.StatusConflict, "没有已保存的证书可恢复")
		return
	}
	sealed, ok := strings.CutPrefix(stored[certKeyPrivateKey], "enc:v1:")
	if !ok || sealed == "" {
		respondError(w, http.StatusConflict, "未找到已加密的证书私钥")
		return
	}
	key, err := a.decryptNotificationSecret(sealed)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "无法解密证书私钥，请检查原实例的 BLUE_MAIL_NOTIFICATION_SECRET_KEY")
		return
	}
	now := a.now().UTC()
	leaf, chain, err := parseCertificateChain(stored[certKeyChainPEM], key, now)
	if err != nil {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	info := describeDomainCertificate(leaf, cfg.PublicHostname, now)
	if !strings.EqualFold(info.FingerprintSHA256, req.ExpectedFingerprintSHA256) {
		respondError(w, http.StatusConflict, "证书指纹已变更，请刷新后再确认")
		return
	}
	if (info.MatchesPublicHostname != nil && !*info.MatchesPublicHostname) || (source == certSourceACMEDNS && leaf.VerifyHostname(stored[certKeyACMEDomain]) != nil) {
		respondError(w, http.StatusConflict, "已保存的证书不适用于当前域名")
		return
	}
	// A removal or a new order may have committed during validation on a
	// different instance. Hold the same publication lock until both files exist.
	var count int
	err = a.withCertificateUpdate(ctx, stored, func(*sql.Tx) error {
		var restoreErr error
		count, restoreErr = restoreManagedTLSFiles(cfg.DataDir, chain, strings.TrimSpace(key))
		return restoreErr
	})
	if errors.Is(err, errCertificateSettingsChanged) {
		respondError(w, http.StatusConflict, err.Error())
		return
	}
	if errors.Is(err, errTLSFileConflict) || errors.Is(err, os.ErrExist) {
		respondError(w, http.StatusConflict, "已有证书文件不一致或路径不安全，请检查后重试")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "恢复证书文件失败，请检查数据目录权限及可用空间")
		return
	}
	// A retry can rerun the bounded helper without replacing either file.
	status := a.applyTLSCertificate(context.WithoutCancel(ctx))
	respondJSON(w, http.StatusOK, map[string]any{"fingerprintSHA256": info.FingerprintSHA256, "filesRestored": count, "applyStatus": status, "servicesVerified": false})
}

var errTLSFileConflict = errors.New("conflicting managed TLS file")

type managedTLSFile struct {
	name     string
	contents []byte
	mode     os.FileMode
	staged   string
}

// Accept only regular, byte-identical files. Never open a symlink, directory
// or named pipe, or read more than the known length plus one byte.
func (f managedTLSFile) present(dir *os.Root) (bool, error) {
	info, err := dir.Lstat(f.name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != int64(len(f.contents)) || info.Mode().Perm()&^f.mode != 0 {
		return false, errTLSFileConflict
	}
	file, err := dir.Open(f.name)
	if err != nil {
		return false, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false, errTLSFileConflict
	}
	data, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	defer clear(data)
	if err != nil || !bytes.Equal(data, f.contents) {
		return false, errTLSFileConflict
	}
	return true, nil
}

// Keep staging, publication and rollback relative to the same directory,
// even if its path is replaced during an update.
func openManagedTLSDir(dataDir string, create bool) (*os.Root, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errTLSFileConflict
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err := root.Mkdir(certFilesDirName, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := root.Lstat(certFilesDirName)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return nil, errTLSFileConflict
	}
	dir, err := root.OpenRoot(certFilesDirName)
	if err != nil {
		return nil, err
	}

	if opened, err := dir.Stat("."); err != nil || !os.SameFile(info, opened) {
		dir.Close()
		return nil, errTLSFileConflict
	}
	return dir, nil
}

func restoreManagedTLSFiles(dataDir, chain, key string) (int, error) {
	dir, err := openManagedTLSDir(dataDir, true)
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	files := []managedTLSFile{
		{name: "fullchain.pem", contents: []byte(chain + "\n"), mode: 0644},
		{name: "privkey.pem", contents: []byte(key + "\n"), mode: 0600},
	}
	defer clear(files[1].contents)
	// Prepare all missing files privately before publishing either one. Hard
	// links prevent replacing a concurrent writer at the final path.
	for i, f := range files {
		exists, err := f.present(dir)
		if err != nil {
			return 0, err
		}
		if exists {
			continue
		}
		name := newID(".tls-restore")
		tmp, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, f.mode)
		if err != nil {
			return 0, err
		}
		defer dir.Remove(name)
		_, writeErr := tmp.Write(f.contents)
		if err := errors.Join(writeErr, tmp.Close()); err != nil {
			return 0, err
		}
		files[i].staged = name
	}
	return publishManagedTLSFiles(dir, files)
}

// A conflict at the second link must not leave a newly published first
// file beside an unrelated key. The staging links pin the original inodes.
func publishManagedTLSFiles(dir *os.Root, files []managedTLSFile) (count int, resultErr error) {
	for _, f := range files {
		if f.staged == "" {
			continue
		}
		if err := dir.Link(f.staged, f.name); err != nil {
			return 0, err
		}
		defer func() {
			if resultErr == nil {
				return
			}
			owned, err := dir.Lstat(f.staged)
			current, statErr := dir.Lstat(f.name)
			if err == nil && statErr == nil && os.SameFile(owned, current) {
				resultErr = errors.Join(resultErr, dir.Remove(f.name))
			}
		}()
		count++
	}
	for _, f := range files {
		if matches, err := f.present(dir); err != nil || !matches {
			return 0, errTLSFileConflict
		}
	}
	return count, nil
}
