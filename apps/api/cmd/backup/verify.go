package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/maintenance"
	"blue-mail-api/internal/backup/storage"
)

// A restore drill has no permanent output. Only the new random child belongs
// to this invocation. Never remove the operator's workspace or existing files.
func runVerify(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	input := flags.String("in", "", "encrypted backup file")
	workspace := flags.String("workspace", "", "existing private directory for temporary plaintext")
	identity := flags.String("identity-file", "", "private recovery key file")
	password := flags.String("password-file", "", "private password file")
	expected := registerExpectedSHA256(flags)
	limits := backup.DefaultLimits()
	flags.Int64Var(&limits.MaxBytes, "max-bytes", limits.MaxBytes, "maximum total payload size")
	flags.IntVar(&limits.MaxEntries, "max-entries", limits.MaxEntries, "maximum entry count")
	var receiptFlags archiveReceiptFlags
	receiptFlags.register(flags)
	if flags.Parse(args) != nil || flags.NArg() != 0 || *input == "" || *workspace == "" || (*identity == "") == (*password == "") {
		return errors.New("verify requires --in, a trusted receipt (--expected-sha256 or signed recovery index), --workspace for temporary plaintext and exactly one of --identity-file or --password-file")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	receipt, err := receiptFlags.resolve(ctx, *input, *expected)
	if err != nil {
		return err
	}
	if limits.MaxBytes < 1 || limits.MaxEntries < 1 {
		return errors.New("invalid verification receipt or limits")
	}
	root, err := filepath.Abs(*workspace)
	if err != nil || maintenance.ValidatePrivateWorkspace(root) != nil {
		return errors.New("verify requires an existing private workspace with trusted parents and no symlinks")
	}
	if *identity != "" {
		name, err := filepath.Abs(*identity)
		if err != nil || maintenance.ValidatePlanFile(name) != nil {
			return errors.New("verify requires a private recovery key file")
		}
		*identity = name
	}
	info, err := os.Lstat(*input)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("verify requires a regular encrypted file")
	}
	manifest, err := verifyInWorkspace(ctx, root, *input, *identity, *password, receipt.DownloadReceipt, limits)
	if err != nil {
		return err
	}
	report := struct {
		Verified          bool            `json:"verified"`
		SHA256            string          `json:"sha256"`
		Manifest          backup.Manifest `json:"manifest"`
		Notice            string          `json:"notice"`
		UploadCompletedAt string          `json:"uploadCompletedAt,omitempty"`
	}{Verified: true, SHA256: receipt.SHA256, Manifest: manifest, UploadCompletedAt: receipt.uploadCompletedAt,
		Notice: "Archive checks passed and temporary files were removed. No native import, installation or service checks were performed."}
	if err := writeReportJSON(stdout, report); err != nil {
		return errors.New("archive verified but cannot write verification report")
	}
	return nil
}

func verifyInWorkspace(ctx context.Context, root, input, identity, password string, receipt storage.DownloadReceipt, limits backup.Limits) (manifest backup.Manifest, resultErr error) {
	dir, err := os.MkdirTemp(root, ".blue-mail-verify-*")
	if err != nil {
		return manifest, errors.New("cannot create private verification directory")
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			resultErr = errors.Join(resultErr, errors.New("cannot clean verification workspace, temporary plaintext may remain"))
		}
	}()
	manifest, err = restoreArchive(ctx, input, filepath.Join(dir, "restore"), identity, password, receipt, limits)
	if ctx.Err() != nil {
		return backup.Manifest{}, ctx.Err()
	}
	if err != nil {
		// Filesystem or archive errors may contain private message names.
		return backup.Manifest{}, errors.New("archive verification failed, check the input, trusted receipt, recovery credential, limits and available space")
	}
	return manifest, nil
}
