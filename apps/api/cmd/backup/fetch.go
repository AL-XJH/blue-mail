package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"blue-mail-api/internal/backup/storage"
)

type backupDownloader func(context.Context, storage.Destination, string, string, string, storage.Options, storage.Credentials) (storage.DownloadReceipt, error)

func runFetch(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return runFetchWithDownloader(ctx, args, stdout, stderr, storage.Download)
}

// The downloader owns transport, bounded staging, hash verification and atomic
// no-replace publication. This CLI never reads recovery keys or runs services.
func runFetchWithDownloader(ctx context.Context, args []string, stdout, stderr io.Writer, download backupDownloader) error {
	flags := flag.NewFlagSet("fetch", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configFile := flags.String("config", "", "JSON destination config containing credential environment references")
	destinationID := flags.String("destination", "", "one configured destination ID")
	var lookup indexLookup
	lookup.register(flags)
	receipt := registerExpectedSHA256(flags)
	output := flags.String("out", "", "new encrypted output file (parent directory must exist)")
	networkPolicyEnv := flags.String("network-policy-env", "", "explicit environment reference for a deployment host/port/private-IP allowlist; default public-only")
	opts := storage.DefaultOptions()
	registerExpectedBytes(flags, &opts.ExpectedDownloadBytes)
	flags.Int64Var(&opts.MaxBytes, "max-bytes", opts.MaxBytes, "maximum ciphertext bytes (up to 5 GiB)")
	if err := flags.Parse(args); err != nil {
		return errors.New("invalid fetch arguments; use fetch --help for options")
	}
	if !lookup.validAsOf() {
		return errors.New("use --as-of with --original-destination only, without other selectors")
	}
	indexed := lookup.valid() && *receipt == "" && opts.ExpectedDownloadBytes == 0
	manual := lookup.asOf.IsZero() && lookup.object != "" && *receipt != "" && lookup.bundle == "" && lookup.keyEnv == "" && lookup.source == "" && lookup.digest == ""
	if flags.NArg() != 0 || *configFile == "" || *destinationID == "" || *output == "" || (!manual && !indexed) {
		return errors.New("fetch requires --config, --destination, --out and either --object-key with --expected-sha256 [--expected-bytes] or --recovery-index-file and --index-key-env with --object-key, --sha256 or --as-of and --original-destination")
	}
	want, err := hex.DecodeString(*receipt)
	if !indexed && (err != nil || len(want) != sha256.Size) {
		return errors.New("invalid trusted ciphertext SHA-256 receipt")
	}
	if opts.MaxBytes < 1 || opts.MaxBytes > storage.MaxUploadBytes || opts.ExpectedDownloadBytes > opts.MaxBytes {
		return errors.New("invalid fetch size limit")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	networkPolicy, err := backupNetworkPolicyFromEnv(*networkPolicyEnv)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(*output); !errors.Is(err, os.ErrNotExist) {
		return errors.New("fetch output already exists or cannot be inspected")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(*output))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("fetch output parent must exist")
		}
		return errors.New("cannot resolve fetch output parent")
	}
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() {
		return errors.New("fetch output parent must be a directory")
	}
	parent, err = filepath.Abs(parent)
	if err != nil {
		return errors.New("cannot resolve fetch output")
	}
	canonicalOutput := filepath.Join(parent, filepath.Base(*output))
	selected, err := discoveryDestination(*configFile, *destinationID, networkPolicy)
	if err != nil {
		return err
	}
	var completedAt time.Time
	objectKey := lookup.object
	if indexed {
		entry, err := lookup.lookup(ctx, *selected)
		if err != nil {
			return err
		}
		want, err = hex.DecodeString(entry.SHA256)
		if err != nil || len(want) != sha256.Size || entry.Bytes > opts.MaxBytes {
			return errors.New("selected recovery index exceeds fetch limits")
		}
		completedAt = entry.CompletedAt
		objectKey = entry.ObjectKey
		opts.ExpectedDownloadBytes = entry.Bytes
		// Google media metadata belongs to the original destination identity.
		// Authentication bound that identity and folder; a new instance's UI ID
		// must not be substituted for the source binding during recovery.
		selected.ID = entry.DestinationID
	}
	if opts.ExpectedDownloadBytes > 0 {
		opts.MaxBytes = opts.ExpectedDownloadBytes
	}
	credentials, err := fetchCredentials(*selected)
	if err != nil {
		return err
	}
	if download == nil {
		return errors.New("fetch transport unavailable")
	}
	// A selected disabled destination may be read for recovery without enabling
	// automatic backups or changing its persisted state. Only this ID is used.
	verified, err := download(ctx, *selected, objectKey, hex.EncodeToString(want), canonicalOutput, opts, credentials)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Provider responses, credential material and resumable session URLs are
		// not part of CLI diagnostics, even if an adapter ever returns them.
		return errors.New("cannot fetch and verify encrypted backup; no verified download was reported")
	}
	if !strings.EqualFold(verified.SHA256, hex.EncodeToString(want)) || verified.Bytes < 1 || verified.Bytes > opts.MaxBytes || opts.ExpectedDownloadBytes > 0 && verified.Bytes != opts.ExpectedDownloadBytes {
		return errors.New("fetch transport returned an invalid verification receipt")
	}
	var stamp string
	if !lookup.asOf.IsZero() {
		stamp = completedAt.UTC().Format(time.RFC3339Nano)
	}
	if _, err := io.WriteString(stdout, fetchReceipt(verified, stamp, isReportTerminal(stdout))); err != nil {
		return errors.New("verified encrypted file was published, but its receipt could not be written")
	}
	return nil
}

func fetchReceipt(receipt storage.DownloadReceipt, uploadCompletedAt string, terminal bool) string {
	digest := strings.ToLower(receipt.SHA256)
	if terminal {
		return "Encrypted file verified\n" +
			fmt.Sprintf("  Ciphertext bytes          %d\n", receipt.Bytes) +
			recoveryUploadTimeRow(uploadCompletedAt) +
			"\nVerified ciphertext digest\nsha256=" + digest + "\n\n" +
			"Next step\n" +
			"  Use backup restore with a separately held key or password file.\n" +
			"  Choose a new staging directory to leave production unchanged.\n"
	}
	return recoveryUploadTimePrefix(uploadCompletedAt) +
		fmt.Sprintf("Encrypted file verified: bytes=%d sha256=%s\nUse restore with an independently held recovery key to a NEW staging directory; this is NOT a production overwrite.\n", receipt.Bytes, digest)
}

func fetchCredentials(d storage.Destination) (storage.Credentials, error) {
	var result storage.Credentials
	get := func(reference string) (string, error) {
		value, ok := os.LookupEnv(reference)
		if !ok || value == "" || len(value) > 65536 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return "", errors.New("selected destination credentials are unavailable or invalid")
		}
		return value, nil
	}
	var err error
	switch d.Type {
	case "s3":
		result.AccessKeyID, err = get(d.S3.AccessKeyIDEnv)
		if err == nil {
			result.SecretAccessKey, err = get(d.S3.SecretAccessKeyEnv)
		}
		if err == nil && d.S3.SessionTokenEnv != "" {
			result.SessionToken, err = get(d.S3.SessionTokenEnv)
		}
	case "webdav":
		result.Username, err = get(d.WebDAV.UsernameEnv)
		if err == nil && strings.Contains(result.Username, ":") {
			err = errors.New("selected destination credentials are unavailable or invalid")
		}
		if err == nil {
			result.Password, err = get(d.WebDAV.PasswordEnv)
		}
	case "drive":
		result.DriveAccessToken, err = get(d.Drive.AccessTokenEnv)
	default:
		err = errors.New("unsupported fetch destination")
	}
	return result, err
}
