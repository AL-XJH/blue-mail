// Package backup implements prepared data-snapshot formats, not live-service
// orchestration or in-place disaster recovery. Never point it at running services.
package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"blue-mail-api/internal/backup/nativedb"
	"filippo.io/age"
	_ "modernc.org/sqlite"
)

const (
	manifestName         = "blue-mail-backup.json"
	onlineMarkerName     = "data/" + RestoreOnlineReportName
	maxOnlineMarkerBytes = 64 << 20
)

type Limits struct {
	MaxBytes   int64
	MaxEntries int
}

func DefaultLimits() Limits { return Limits{MaxBytes: 10 << 30, MaxEntries: 100000} }

func (l Limits) valid() bool { return l.MaxBytes > 0 && l.MaxEntries > 0 }

// Manifest is encrypted along with the archive. This format deliberately does
// not claim to include deployment secrets, remote IMAP content, or Postfix queues.
type Manifest struct {
	Version int       `json:"version"`
	Scope   string    `json:"scope"`
	Driver  string    `json:"driver"`
	Created time.Time `json:"created"`
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// Reuse one buffer per archive, never across callers. LimitReader leaves
// the next tar member untouched. CopyBuffer treats EOF as success, so reject
// short input explicitly even when the reader reports no other error.
type archiveBuffer [32 << 10]byte

func (buf *archiveBuffer) copyEntry(ctx context.Context, dst io.Writer, src io.Reader, size int64) error {
	n, err := io.CopyBuffer(dst, io.LimitReader(contextReader{ctx, src}, size), buf[:])
	if err != nil {
		return err
	}
	if n != size {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func allowed(name string) bool {
	if name == "" || len(name) > 4096 || strings.Count(name, "/") > 64 || strings.ContainsAny(name, "\\\x00") || strings.IndexFunc(name, unicode.IsControl) >= 0 || path.Clean(name) != name || !filepath.IsLocal(filepath.FromSlash(name)) {
		return false
	}
	switch strings.SplitN(name, "/", 2)[0] {
	case "data", "mail", "dkim":
		return true
	}
	return false
}

// integrityCheckTimeout scales with the database size because PRAGMA
// quick_check reads every page. A fixed short deadline rejects legitimate
// multi-gigabyte snapshots on ordinary disks, so allow at least one second
// per 4 MiB, far below normal scan throughput, with a 15 second floor.
func integrityCheckTimeout(size int64) time.Duration {
	const (
		minTimeout       = 15 * time.Second
		maxTimeout       = 24 * time.Hour
		checkBytesPerSec = 4 << 20
	)
	seconds := size / checkBytesPerSec
	if seconds <= int64(minTimeout/time.Second) {
		return minTimeout
	}
	if seconds >= int64(maxTimeout/time.Second) {
		return maxTimeout
	}
	return time.Duration(seconds) * time.Second
}

// checkSnapshot returns the SHA-256 of the pinned database bytes so the export
// walk can prove it archives exactly the content that passed quick_check.
func checkSnapshot(ctx context.Context, root *os.Root, maxBytes int64) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	for _, name := range []string{"data", "mail", "dkim"} {
		info, err := root.Lstat(name)
		if err != nil || !info.IsDir() {
			return digest, errors.New("snapshot requires data, mail and dkim directories")
		}
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := root.Lstat("data/blue-mail.db" + suffix); !errors.Is(err, fs.ErrNotExist) {
			return digest, errors.New("snapshot database must be closed and checkpointed without sidecar files")
		}
	}
	info, err := root.Lstat("data/blue-mail.db")
	if err != nil || !info.Mode().IsRegular() {
		return digest, errors.New("snapshot requires a regular SQLite data/blue-mail.db")
	}
	// SQLite treats a zero-length file as a fresh database, so quick_check
	// alone cannot distinguish a truncated snapshot. Bound the scan up front.
	if info.Size() == 0 {
		return digest, errors.New("snapshot database is empty")
	}
	if info.Size() > maxBytes {
		return digest, errors.New("snapshot exceeds size limit")
	}
	// Pin the file inside the snapshot root and bind its identity before the
	// path is handed to the driver, which cannot open through *os.Root.
	databaseFile, err := root.Open("data/blue-mail.db")
	if err != nil {
		return digest, errors.New("cannot open snapshot database")
	}
	defer databaseFile.Close()
	opened, err := databaseFile.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || opened.Size() != info.Size() {
		return digest, errors.New("snapshot database changed during inspection")
	}
	// Read-only immutable mode is appropriate only for a prepared closed copy.
	// Its use here is NOT evidence that the operator stopped the original writers.
	databasePath, err := filepath.Abs(filepath.Join(root.Name(), "data", "blue-mail.db"))
	if err != nil {
		return digest, errors.New("cannot resolve snapshot database")
	}
	uriPath := filepath.ToSlash(databasePath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath // Windows drive letters require file:///C:/..., not file://C:/...
	}
	u := url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return digest, errors.New("cannot inspect snapshot database")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	checkCtx, cancel := context.WithTimeout(ctx, integrityCheckTimeout(opened.Size()))
	defer cancel()
	if _, err := db.ExecContext(checkCtx, "PRAGMA trusted_schema=OFF"); err != nil {
		if ctxErr := checkCtx.Err(); ctxErr != nil {
			return digest, ctxErr
		}
		return digest, errors.New("cannot safely inspect snapshot schema")
	}
	var result string
	if err := db.QueryRowContext(checkCtx, "PRAGMA quick_check").Scan(&result); err != nil {
		if ctxErr := checkCtx.Err(); ctxErr != nil {
			return digest, ctxErr
		}
		return digest, errors.New("snapshot database failed integrity check")
	}
	if result != "ok" {
		return digest, errors.New("snapshot database failed integrity check")
	}
	current, err := root.Lstat("data/blue-mail.db")
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(opened, current) || current.Size() != opened.Size() {
		return digest, errors.New("snapshot database changed during inspection")
	}
	// Hash the pinned descriptor rather than the path so the digest describes
	// the inode that was verified above.
	if _, err := databaseFile.Seek(0, io.SeekStart); err != nil {
		return digest, errors.New("cannot read snapshot database")
	}
	content := sha256.New()
	if _, err := io.Copy(content, contextReader{ctx, databaseFile}); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return digest, ctxErr
		}
		return digest, errors.New("cannot read snapshot database")
	}
	final, err := databaseFile.Stat()
	if err != nil || final.Size() != opened.Size() || !final.ModTime().Equal(opened.ModTime()) {
		return digest, errors.New("snapshot database changed during inspection")
	}
	current, err = root.Lstat("data/blue-mail.db")
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(opened, current) || current.Size() != opened.Size() {
		return digest, errors.New("snapshot database changed during inspection")
	}
	copy(digest[:], content.Sum(nil))
	return digest, nil
}

func checkSnapshotForDriver(ctx context.Context, root *os.Root, driver string, limits Limits) ([sha256.Size]byte, error) {
	if driver == "sqlite" {
		return checkSnapshot(ctx, root, limits.MaxBytes)
	}
	var digest [sha256.Size]byte
	invalid := errors.New("native snapshot data is invalid or incomplete")
	if driver != "postgres" && driver != "mysql" {
		return digest, invalid
	}
	for _, name := range []string{"data", "mail", "dkim"} {
		info, err := root.Lstat(name)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return digest, invalid
		}
	}
	if _, err := root.Lstat("data/blue-mail.db"); !errors.Is(err, os.ErrNotExist) {
		return digest, invalid
	}
	info, err := root.Lstat(nativedb.Filename)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > limits.MaxBytes {
		return digest, invalid
	}
	file, err := root.Open(nativedb.Filename)
	if err != nil {
		return digest, invalid
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return digest, invalid
	}
	nativeLimits := nativedb.DefaultLimits()
	nativeLimits.MaxBytes = limits.MaxBytes
	content := sha256.New()
	header, _, err := nativedb.Read(ctx, io.TeeReader(file, content), nativeLimits, nil, nil)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return digest, ctxErr
		}
		return digest, invalid
	}
	if header.Driver != driver {
		return digest, invalid
	}
	final, err := file.Stat()
	if err != nil || final.Size() != info.Size() || !final.ModTime().Equal(info.ModTime()) {
		return digest, invalid
	}
	copy(digest[:], content.Sum(nil))
	return digest, nil
}

func onlineScope(scope string) bool { return scope == "online-data" || scope == "online-native-data" }

// Write encrypts a caller-prepared offline SQLite data snapshot. The recipient
// must be an age X25519 public key. Callers must discard incomplete output.
func Write(ctx context.Context, snapshot string, dst io.Writer, recipient string, limits Limits) (Manifest, error) {
	return writeSnapshot(ctx, snapshot, dst, recipient, limits, "offline-data")
}

// WriteOnline encrypts a caller-prepared online SQLite reference-closure copy.
// The completion marker is a collector contract, NOT proof of stopped writers,
// an atomic whole-site snapshot or the sender's identity. Unindexed mail stays
// under data/backup-unindexed; neither this function nor Restore promotes it.
// Older readers that only understand offline-data correctly reject this scope.
func WriteOnline(ctx context.Context, snapshot string, dst io.Writer, recipient string, limits Limits) (Manifest, error) {
	return writeSnapshot(ctx, snapshot, dst, recipient, limits, "online-data")
}

// WriteNative retains the same authenticated age/tar container, with a version-2
// manifest identifying a typed same-engine PostgreSQL/MySQL database payload.
func WriteNative(ctx context.Context, snapshot string, dst io.Writer, recipient, driver string, limits Limits) (Manifest, error) {
	if driver != "postgres" && driver != "mysql" {
		return Manifest{}, errors.New("unsupported native database driver")
	}
	return writeSnapshot(ctx, snapshot, dst, recipient, limits, "online-native-data", driver)
}

const maxBackupPasswordBytes = 1024

// WriteOnlinePassword uses age's standard scrypt recipient. The password is
// never written to the manifest or a public recipient descriptor.
func WriteOnlinePassword(ctx context.Context, snapshot string, dst io.Writer, password string, limits Limits) (Manifest, error) {
	if len(password) > maxBackupPasswordBytes {
		return Manifest{}, errors.New("invalid backup password")
	}
	key, err := age.NewScryptRecipient(password)
	if err != nil {
		return Manifest{}, errors.New("invalid backup password")
	}
	return writeSnapshotRecipient(ctx, snapshot, dst, key, limits, "online-data")
}

func WritePassword(ctx context.Context, snapshot string, dst io.Writer, password string, limits Limits) (Manifest, error) {
	if len(password) > maxBackupPasswordBytes {
		return Manifest{}, errors.New("invalid backup password")
	}
	key, err := age.NewScryptRecipient(password)
	if err != nil {
		return Manifest{}, errors.New("invalid backup password")
	}
	return writeSnapshotRecipient(ctx, snapshot, dst, key, limits, "offline-data")
}

func WriteNativePassword(ctx context.Context, snapshot string, dst io.Writer, password, driver string, limits Limits) (Manifest, error) {
	if driver != "postgres" && driver != "mysql" {
		return Manifest{}, errors.New("unsupported native database driver")
	}
	if len(password) > maxBackupPasswordBytes {
		return Manifest{}, errors.New("invalid backup password")
	}
	key, err := age.NewScryptRecipient(password)
	if err != nil {
		return Manifest{}, errors.New("invalid backup password")
	}
	return writeSnapshotRecipient(ctx, snapshot, dst, key, limits, "online-native-data", driver)
}

func writeSnapshot(ctx context.Context, snapshot string, dst io.Writer, recipient string, limits Limits, scope string, drivers ...string) (Manifest, error) {
	var empty Manifest
	if !limits.valid() {
		return empty, errors.New("backup limits must be positive")
	}
	key, err := age.ParseX25519Recipient(recipient)
	if err != nil {
		return empty, errors.New("invalid X25519 recipient")
	}
	return writeSnapshotRecipient(ctx, snapshot, dst, key, limits, scope, drivers...)
}

func writeSnapshotRecipient(ctx context.Context, snapshot string, dst io.Writer, key age.Recipient, limits Limits, scope string, drivers ...string) (Manifest, error) {
	var empty Manifest
	if !limits.valid() {
		return empty, errors.New("backup limits must be positive")
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	root, err := os.OpenRoot(snapshot)
	if err != nil {
		return empty, errors.New("cannot open snapshot directory")
	}
	defer root.Close()
	driver := "sqlite"
	version := 1
	if len(drivers) > 0 {
		driver = drivers[0]
		version = 2
	}
	databaseDigest, err := checkSnapshotForDriver(ctx, root, driver, limits)
	if err != nil {
		return empty, err
	}
	var markerDigest [sha256.Size]byte
	if scope == "online-data" || scope == "online-native-data" {
		markerDigest, err = checkOnlineMarker(ctx, root, limits.MaxBytes, driver)
		if err != nil {
			return empty, err
		}
	}
	encrypted, err := age.Encrypt(dst, key)
	if err != nil {
		return empty, errors.New("cannot initialize backup encryption")
	}
	archive := tar.NewWriter(encrypted)
	manifest := Manifest{Version: version, Scope: scope, Driver: driver, Created: time.Now().UTC()}
	metadata, err := json.Marshal(manifest)
	if err != nil {
		return empty, err
	}
	if err := archive.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(metadata)), Typeflag: tar.TypeReg}); err != nil {
		return empty, err
	}
	if _, err := archive.Write(metadata); err != nil {
		return empty, err
	}
	remaining, entries := limits.MaxBytes, 0
	// The tree can change after preflight, even before WalkDir lists the root.
	requiredDirs := map[string]bool{"data": true, "mail": true, "dkim": true}
	databaseName := "data/blue-mail.db"
	if driver != "sqlite" {
		databaseName = nativedb.Filename
	}
	databaseArchived := false
	markerArchived := !onlineScope(scope)
	var buf archiveBuffer
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return errors.New("cannot enumerate snapshot")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		entries++
		if entries > limits.MaxEntries || !allowed(name) {
			return errors.New("snapshot entry is outside supported scope or exceeds entry limit")
		}
		info, err := entry.Info()
		if err != nil || (!info.Mode().IsRegular() && !info.IsDir()) {
			return errors.New("snapshot contains a link or unsupported file type")
		}
		if requiredDirs[name] {
			if !info.IsDir() {
				return errors.New("snapshot directory changed during export")
			}
			delete(requiredDirs, name)
		}
		if driver == "sqlite" {
			switch name {
			case databaseName + "-wal", databaseName + "-shm", databaseName + "-journal":
				return errors.New("snapshot database sidecar appeared during export")
			}
		} else if name == "data/blue-mail.db" {
			return errors.New("unexpected SQLite database in native snapshot")
		}
		if info.Size() < 0 || (!info.IsDir() && info.Size() > remaining) {
			return errors.New("snapshot exceeds size limit")
		}
		if onlineScope(scope) && name == onlineMarkerName && info.Size() > maxOnlineMarkerBytes {
			return errors.New("online completion marker exceeds limit")
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = name
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		file, err := root.Open(name)
		if err != nil {
			return errors.New("cannot open snapshot file")
		}
		defer file.Close()
		opened, err := file.Stat()
		if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
			return errors.New("snapshot changed during export")
		}
		var actualMarker, actualDatabase hash.Hash
		var target io.Writer = archive
		if onlineScope(scope) && name == onlineMarkerName {
			// Bind the preflight check to the marker bytes actually archived,
			// rather than rechecking a potentially different file afterward.
			actualMarker = sha256.New()
			target = io.MultiWriter(target, actualMarker)
		}
		if name == databaseName {
			// Hash the bytes sent to tar, including for typed native exports.
			actualDatabase = sha256.New()
			target = io.MultiWriter(target, actualDatabase)
		}
		if err := buf.copyEntry(ctx, target, file, info.Size()); err != nil {
			return err
		}
		if actualMarker != nil {
			if !bytes.Equal(actualMarker.Sum(nil), markerDigest[:]) {
				return errors.New("online completion marker changed during export")
			}
			markerArchived = true
		}
		if actualDatabase != nil {
			if !bytes.Equal(actualDatabase.Sum(nil), databaseDigest[:]) {
				return errors.New("snapshot database changed during export")
			}
			databaseArchived = true
		}
		final, err := file.Stat()
		if err != nil || final.Size() != info.Size() || !final.ModTime().Equal(info.ModTime()) {
			return errors.New("snapshot changed during export")
		}
		remaining -= info.Size()
		return nil
	})
	if err != nil {
		return empty, err
	}
	if !databaseArchived || len(requiredDirs) != 0 {
		return empty, errors.New("required snapshot entry disappeared during export")
	}
	if !markerArchived {
		return empty, errors.New("online completion marker disappeared during export")
	}
	if err := archive.Close(); err != nil {
		return empty, err
	}
	if err := encrypted.Close(); err != nil {
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return manifest, nil
}

// Restore validates and decrypts to a NEW private container directory. Successful
// data appears under destination/snapshot with a destination/READY marker. It
// never replaces an existing destination or replays archived permissions/owners.
// On failure, a private .partial directory may remain for operator inspection.
// expectedSHA256 must come from a separately trusted receipt, not from an
// untrusted storage provider alongside the archive. age is not a sender signature.
func Restore(ctx context.Context, src io.Reader, destination, identity, expectedSHA256 string, limits Limits) (Manifest, error) {
	key, err := age.ParseX25519Identity(identity)
	if err != nil {
		return Manifest{}, errors.New("invalid X25519 identity")
	}
	return restoreIdentity(ctx, src, destination, key, expectedSHA256, limits)
}

// RestorePassword explicitly selects password-based age decryption; existing
// X25519 archives remain available through Restore. Work is bounded even for
// malicious scrypt headers instead of trusting a provider's resource request.
func RestorePassword(ctx context.Context, src io.Reader, destination, password, expectedSHA256 string, limits Limits) (Manifest, error) {
	if len(password) > maxBackupPasswordBytes {
		return Manifest{}, errors.New("invalid backup password")
	}
	key, err := age.NewScryptIdentity(password)
	if err != nil {
		return Manifest{}, errors.New("invalid backup password")
	}
	key.SetMaxWorkFactor(18)
	return restoreIdentity(ctx, src, destination, key, expectedSHA256, limits)
}

// The restore CLI prints these errors. Preserve useful system errors such as
// a full disk, but never print local paths or names from the encrypted tar.
func restoreStagingError(message string, err error) error {
	var cause syscall.Errno
	if errors.As(err, &cause) {
		return fmt.Errorf("%s: %w", message, cause)
	}
	return errors.New(message)
}

func restoreIdentity(ctx context.Context, src io.Reader, destination string, key age.Identity, expectedSHA256 string, limits Limits) (Manifest, error) {
	var manifest Manifest
	if err := ctx.Err(); err != nil {
		return manifest, err
	}
	if !limits.valid() {
		return manifest, errors.New("backup limits must be positive")
	}
	want, err := hex.DecodeString(expectedSHA256)
	if err != nil || len(want) != sha256.Size {
		return manifest, errors.New("a valid separately trusted SHA-256 receipt is required")
	}
	digest := sha256.New()
	src = io.TeeReader(src, digest)
	decrypted, err := age.Decrypt(contextReader{ctx, src}, key)
	if err != nil {
		return manifest, errors.New("cannot decrypt backup with supplied identity")
	}
	archive := tar.NewReader(contextReader{ctx, decrypted})
	header, err := archive.Next()
	if err != nil || header.Name != manifestName || header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > 65536 {
		return manifest, errors.New("invalid backup manifest")
	}
	decoder := json.NewDecoder(archive)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil || !validManifest(manifest) {
		return manifest, errors.New("unsupported backup manifest")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return manifest, errors.New("invalid backup manifest trailing content")
	}
	if err := os.Mkdir(destination, 0o700); err != nil {
		return manifest, errors.New("restore destination must not exist and its parent must exist")
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return manifest, restoreStagingError("cannot open restore destination", err)
	}
	defer root.Close()
	if err := root.Mkdir(".partial", 0o700); err != nil {
		return manifest, restoreStagingError("cannot create staging directory", err)
	}
	stage, err := root.OpenRoot(".partial")
	if err != nil {
		return manifest, restoreStagingError("cannot open staging directory", err)
	}
	defer stage.Close()
	var buf archiveBuffer
	seen := map[string]bool{}
	remaining := limits.MaxBytes
	for entries := 0; ; entries++ {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return manifest, errors.New("invalid or incomplete backup archive")
		}
		name := strings.TrimSuffix(header.Name, "/")
		if entries >= limits.MaxEntries || !allowed(name) || seen[name] || header.Size < 0 || header.Size > remaining {
			return manifest, errors.New("invalid backup path, duplicate entry, or resource limit exceeded")
		}
		if onlineScope(manifest.Scope) && name == onlineMarkerName && header.Size > maxOnlineMarkerBytes {
			return manifest, errors.New("online completion marker exceeds limit")
		}
		seen[name] = true
		switch header.Typeflag {
		case tar.TypeDir:
			if header.Size != 0 {
				return manifest, errors.New("invalid directory entry")
			}
			if err := stage.MkdirAll(filepath.FromSlash(name), 0o700); err != nil {
				return manifest, restoreStagingError("cannot stage backup directory", err)
			}
		case tar.TypeReg:
			if strings.HasSuffix(header.Name, "/") {
				return manifest, errors.New("invalid regular-file path")
			}
			if err := stage.MkdirAll(filepath.FromSlash(path.Dir(name)), 0o700); err != nil {
				return manifest, restoreStagingError("cannot stage backup parent directory", err)
			}
			file, err := stage.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return manifest, restoreStagingError("cannot create staged backup file", err)
			}
			// Hide File.ReadFrom so CopyBuffer uses our storage for every file.
			copyErr := buf.copyEntry(ctx, struct{ io.Writer }{file}, archive, header.Size)
			closeErr := file.Close()
			if copyErr != nil || closeErr != nil {
				return manifest, errors.New("cannot stage complete backup file")
			}
			remaining -= header.Size
		default:
			return manifest, errors.New("backup links and special file types are forbidden")
		}
	}
	// tar EOF alone is not authentication of the entire age stream: it can occur
	// before the final encrypted frame. Explicitly require the authenticated EOF.
	if n, err := io.CopyN(io.Discard, contextReader{ctx, decrypted}, 1); n != 0 || err != io.EOF {
		return manifest, errors.New("backup has trailing content or failed final authentication")
	}
	// Bind the receipt to the bytes actually decrypted, not to an earlier pass
	// over a file which could change between hashing and restoration.
	if hex.EncodeToString(digest.Sum(nil)) != strings.ToLower(expectedSHA256) {
		return manifest, errors.New("backup does not match trusted receipt")
	}
	if _, err := checkSnapshotForDriver(ctx, stage, manifest.Driver, limits); err != nil {
		return manifest, err
	}
	if onlineScope(manifest.Scope) {
		if _, err := checkOnlineMarker(ctx, stage, limits.MaxBytes, manifest.Driver); err != nil {
			return manifest, err
		}
	}
	if err := ctx.Err(); err != nil {
		return manifest, err
	}
	if err := stage.Close(); err != nil {
		return manifest, restoreStagingError("cannot close staging directory", err)
	}
	ready := "Verified offline data snapshot; NOT an in-place service restore.\n"
	if manifest.Scope == "online-data" {
		ready = "Verified online-data archive staged; collector completion marker validated, NOT an in-place service restore. Unindexed mail remains quarantined; no automatic promotion.\n"
	}
	if manifest.Scope == "online-native-data" {
		ready = "Verified typed native database archive staged; NOT activated. Native database import and maintenance-window installation are still required.\n"
	}
	if err := publishRestoredSnapshot(ctx, root, ready); err != nil {
		return manifest, err
	}
	return manifest, nil
}

// Installers accept a nonempty READY file. Write it privately first so a
// short write or failed close can never make a failed restore look complete.
func publishRestoredSnapshot(ctx context.Context, root *os.Root, ready string) error {
	const pending = ".ready.partial"
	file, err := root.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot create private restore marker")
	}
	defer root.Remove(pending)
	_, err = file.WriteString(ready)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		return errors.New("cannot write restore marker")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Refuse an occupied marker before exposing snapshot. Link also prevents
	// overwrites if another writer claims READY after this check.
	if _, err := root.Lstat("READY"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("restore marker already exists or cannot be inspected")
	}
	if err := root.Rename(".partial", "snapshot"); err != nil {
		return errors.New("cannot publish restored snapshot")
	}
	if err := root.Link(pending, "READY"); err != nil {
		return errors.New("snapshot staged but cannot publish READY without replacement")
	}
	return nil
}

// checkOnlineMarker only validates the versioned collector completion contract.
// Its private source/summary fields are neither interpreted as trusted authority
// nor returned in Manifest or errors. A separately trusted ciphertext receipt is
// still required, and READY still means staging, never production activation.
func checkOnlineMarker(ctx context.Context, root *os.Root, maxBytes int64, drivers ...string) ([sha256.Size]byte, error) {
	var empty [sha256.Size]byte
	invalid := errors.New("online completion marker is missing or invalid")
	parent, err := root.Lstat("data")
	if err != nil || !parent.IsDir() || parent.Mode()&os.ModeSymlink != 0 {
		return empty, invalid
	}
	info, err := root.Lstat(onlineMarkerName)
	limit := min(maxBytes, int64(maxOnlineMarkerBytes))
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > limit {
		return empty, invalid
	}
	file, err := root.Open(onlineMarkerName)
	if err != nil {
		return empty, invalid
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || opened.Size() != info.Size() {
		return empty, invalid
	}
	data, err := io.ReadAll(io.LimitReader(contextReader{ctx, file}, limit+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return empty, ctxErr
		}
		return empty, invalid
	}
	if int64(len(data)) != info.Size() {
		return empty, invalid
	}
	var marker struct {
		Version  int             `json:"version"`
		Scope    string          `json:"scope"`
		Complete bool            `json:"complete"`
		Summary  json.RawMessage `json:"summary"`
		Sources  json.RawMessage `json:"sources"`
		Files    json.RawMessage `json:"files"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	driver := "sqlite"
	version := 1
	if len(drivers) > 0 {
		driver = drivers[0]
	}
	if driver != "sqlite" {
		version = 2
	}
	if decoder.Decode(&marker) != nil || marker.Version != version || marker.Scope != driver+"-reference-closure" || !marker.Complete {
		return empty, invalid
	}
	object := func(raw json.RawMessage, start byte) bool {
		raw = bytes.TrimSpace(raw)
		return len(raw) > 0 && raw[0] == start
	}
	if !object(marker.Summary, '{') || !object(marker.Sources, '{') || !object(marker.Files, '[') {
		return empty, invalid
	}
	if decoder.Decode(new(any)) != io.EOF {
		return empty, invalid
	}
	final, err := file.Stat()
	if err != nil || final.Size() != info.Size() || !final.ModTime().Equal(info.ModTime()) {
		return empty, invalid
	}
	return sha256.Sum256(data), nil
}

// StagedOnlineReportSHA256 is the small trust anchor for a Web-to-maintenance
// handoff. Full file/digest/schema validation remains the installer's job.
func StagedOnlineReportSHA256(ctx context.Context, container string, drivers ...string) (string, error) {
	root, err := os.OpenRoot(filepath.Join(container, "snapshot"))
	if err != nil {
		return "", errors.New("cannot inspect staged online report")
	}
	defer root.Close()
	digest, err := checkOnlineMarker(ctx, root, maxOnlineMarkerBytes, drivers...)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(digest[:]), nil
}

func VerifyStagedOnlineReport(ctx context.Context, container, expected string, drivers ...string) error {
	want, err := hex.DecodeString(expected)
	if err != nil || len(want) != sha256.Size {
		return errors.New("staged online report receipt required")
	}
	actual, err := StagedOnlineReportSHA256(ctx, container, drivers...)
	if err != nil || actual != strings.ToLower(expected) {
		return errors.New("staged online report does not match authenticated recovery")
	}
	return nil
}

func validManifest(manifest Manifest) bool {
	if manifest.Created.IsZero() {
		return false
	}
	if manifest.Version == 1 {
		return manifest.Driver == "sqlite" && (manifest.Scope == "offline-data" || manifest.Scope == "online-data")
	}
	return manifest.Version == 2 && manifest.Scope == "online-native-data" && (manifest.Driver == "postgres" || manifest.Driver == "mysql")
}
